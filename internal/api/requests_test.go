package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/state"
)

func requestServer(t *testing.T, config Config) *Server {
	t.Helper()
	s, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func decodeRequestResponse[T any](t *testing.T, w *httptest.ResponseRecorder, status int) T {
	t.Helper()
	var response T
	if w.Code != status {
		t.Fatalf("status=%d want=%d body=%s", w.Code, status, w.Body)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("body=%s: %v", w.Body, err)
	}
	return response
}

type requestReply struct {
	Error struct {
		Code string `json:"code"`
	} `json:"error"`
	Record requestRecord `json:"record"`
	Epoch  string        `json:"epoch"`
}

func requestEpochAt(t *testing.T, s *Server, prefix string) string {
	t.Helper()
	capability := decodeRequestResponse[struct {
		Version int    `json:"version"`
		Epoch   string `json:"epoch"`
	}](t, requestAPI(t, s, http.MethodGet, prefix+"/requests", ""), http.StatusOK)
	if capability.Version != 1 || len(capability.Epoch) != 16 {
		t.Fatalf("capability: %+v", capability)
	}
	return capability.Epoch
}

func checkRequestRecord(t *testing.T, s *Server, prefix string, want requestRecord) {
	t.Helper()
	got := decodeRequestResponse[requestRecord](t, requestAPI(t, s, http.MethodPost, prefix+"/requests/"+want.ID+"/close", ""), http.StatusOK)
	if got != want {
		t.Fatalf("record=%+v want=%+v", got, want)
	}
}

func requestOverHTTP(client *http.Client, method, url, body string) (*http.Response, error) {
	request, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	return client.Do(request)
}

func readRequestOverHTTP[T any](t *testing.T, client *http.Client, method, url, body string, status int) T {
	t.Helper()
	response, err := requestOverHTTP(client, method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var value T
	if err := json.NewDecoder(response.Body).Decode(&value); err != nil || response.StatusCode != status {
		t.Fatalf("%s %s: status=%d want=%d, body=%+v, err=%v", method, url, response.StatusCode, status, value, err)
	}
	return value
}

func TestRequestFenceLostHTTPWrite(t *testing.T) {
	for _, scoped := range []bool{false, true} {
		t.Run(fmt.Sprintf("scoped_%t", scoped), func(t *testing.T) {
			_, library := testAPI(t)
			_, sibling := testAPI(t)
			s := requestServer(t, Config{LibraryDir: library, LibraryPaths: []string{sibling}, StatePath: filepath.Join(t.TempDir(), "state.db"), NoBackup: true, RequestFence: true})
			prefix, engine := "/v1", s
			if scoped {
				for _, opened := range s.libraries {
					if opened.server != s {
						prefix, engine = opened.URL, opened.server
						break
					}
				}
				if engine == s {
					t.Fatal("no scoped library opened")
				}
			}
			epoch := requestEpochAt(t, s, prefix)
			admittedID := epoch + strings.Repeat("7", 32)
			missingID := epoch + strings.Repeat("8", 32)
			paths := prefix + "/requests/"
			admittedPath := paths + admittedID + "/operations/playlist.create"
			missingPath := paths + missingID + "/operations/playlist.create"
			var loseAnswer, loseRequest sync.Once
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case admittedPath:
					loseAnswer.Do(func() {
						s.ServeHTTP(httptest.NewRecorder(), r)
						panic(http.ErrAbortHandler)
					})
				case missingPath:
					loseRequest.Do(func() { panic(http.ErrAbortHandler) })
				}
				s.ServeHTTP(w, r)
			}))
			defer server.Close()
			client := server.Client()
			client.Timeout = 10 * time.Second
			engine.gate <- struct{}{}
			held := true
			defer func() {
				if held {
					<-engine.gate
				}
			}()
			for _, path := range []string{admittedPath, missingPath} {
				response, err := requestOverHTTP(client, http.MethodPost, server.URL+path, `{"name":"From lost HTTP write"}`)
				if err == nil {
					response.Body.Close()
					t.Fatalf("%s unexpectedly received HTTP %d", path, response.StatusCode)
				}
			}
			closeRequest := func(id string) requestRecord {
				return readRequestOverHTTP[requestRecord](t, client, http.MethodPost, server.URL+paths+id+"/close", "", http.StatusOK)
			}
			active := closeRequest(admittedID)
			if active.Status != "active" || active.ID != admittedID || active.JobID == "" {
				t.Fatalf("lost answer did not recover the admitted job: %+v", active)
			}
			closed := closeRequest(missingID)
			if closed != (requestRecord{ID: missingID, Status: "closed"}) {
				t.Fatalf("request that never reached Engine was not closed: %+v", closed)
			}
			for path, code := range map[string]string{admittedPath: "request_already_admitted", missingPath: "request_closed"} {
				retry := readRequestOverHTTP[requestReply](t, client, http.MethodPost, server.URL+path, `{"name":"Must not run"}`, http.StatusConflict)
				if retry.Error.Code != code {
					t.Fatalf("retry got %+v, want %s", retry, code)
				}
			}
			<-engine.gate
			held = false
			engine.workers.Wait()
			finished := closeRequest(admittedID)
			if finished.Status != "succeeded" || finished.JobID != active.JobID || finished.HistoryID == "" {
				t.Fatalf("admitted job did not record its completed write: %+v", finished)
			}
			if jobs := len(engine.jobs); jobs != 1 {
				t.Fatalf("expected exactly one job, got %d", jobs)
			}
			listing, err := json.Marshal(runAPIJob(t, engine, "playlist.list", "{}")["result"])
			if err != nil || strings.Count(string(listing), "From lost HTTP write") != 1 || strings.Contains(string(listing), "Must not run") {
				t.Fatalf("playlist state: %s, %v", listing, err)
			}
		})
	}
}

func TestRequestFenceValidatesBeforeRecordingOrStartingAWrite(t *testing.T) {
	legacy, lib := testAPI(t)
	for _, path := range []string{"/v1/requests", "/v1/requests/" + strings.Repeat("a", 48) + "/operations/playlist.create"} {
		method := http.MethodGet
		if strings.Contains(path, "/operations/") {
			method = http.MethodPost
		}
		w := requestAPI(t, legacy, method, path, `{"name":"Unadmitted"}`)
		if w.Code != http.StatusNotFound || w.Body.String() != "404 page not found\n" {
			t.Fatalf("legacy response: %d %s", w.Code, w.Body)
		}
	}

	s := requestServer(t, Config{LibraryDir: lib, StatePath: filepath.Join(t.TempDir(), "state.db"), NoBackup: true, RequestFence: true})
	epoch := requestEpochAt(t, s, "/v1")
	id := epoch + strings.Repeat("1", 32)
	for _, tc := range []struct {
		id, operation, body, code string
		status                    int
	}{
		{"INVALID", "not.an.operation", "{", "invalid_request_id", 400},
		{strings.Repeat("a", 48), "not.an.operation", "{", "request_epoch_mismatch", 409},
		{id, "not.an.operation", "{", "unknown_operation", 404},
		{id, "playlist.create", "{", "invalid_request", 400},
		{id, "playlist.create", "{}", "invalid_parameters", 400},
		{id, "playlist.list", "{}", "request_not_a_write", 400},
		{id, "library.undo", `{"dry_run":true}`, "request_not_a_write", 400},
	} {
		reply := decodeRequestResponse[requestReply](t, requestAPI(t, s, http.MethodPost, "/v1/requests/"+tc.id+"/operations/"+tc.operation, tc.body), tc.status)
		if reply.Error.Code != tc.code || (tc.status == 409 && reply.Epoch != epoch) {
			t.Fatalf("%s returned %+v, want %s", tc.operation, reply, tc.code)
		}
	}
	closed := requestRecord{ID: id, Status: "closed"}
	checkRequestRecord(t, s, "/v1", closed)
	reply := decodeRequestResponse[requestReply](t, requestAPI(t, s, http.MethodPost, "/v1/requests/"+id+"/operations/playlist.create", `{"name":"Unadmitted"}`), http.StatusConflict)
	if reply.Error.Code != "request_closed" || reply.Record != closed {
		t.Fatalf("closed submit: %+v", reply)
	}
	if len(s.jobs) != 0 {
		t.Fatal("a refused request started a job")
	}
}

func TestRequestFenceSharesEpochAndPersistsOneWrite(t *testing.T) {
	legacy, lib := testAPI(t)
	other, second := testAPI(t)
	legacy.Close()
	other.Close()
	config := Config{LibraryDir: lib, LibraryPaths: []string{second}, StatePath: filepath.Join(t.TempDir(), "state.db"), RequestFence: true}
	s := requestServer(t, config)
	epoch := requestEpochAt(t, s, "/v1")
	prefix := ""
	for _, library := range s.libraries {
		if library.server != s {
			prefix = library.URL
		}
	}
	if prefix == "" || requestEpochAt(t, s, prefix) != epoch {
		t.Fatal("configured second library did not share its daemon's epoch")
	}
	id := epoch + strings.Repeat("2", 32)
	op := "/requests/" + id + "/operations/playlist.create"
	s.gate <- struct{}{}
	held := true
	defer func() {
		if held {
			<-s.gate
		}
	}()
	// A disconnected sender cannot interrupt the admission transaction.
	r := httptest.NewRequest(http.MethodPost, "/v1"+op, strings.NewReader(`{"name":"Only once"}`))
	r.Host = "localhost"
	r.Header.Set("Content-Type", "application/json")
	ctx, cancel := context.WithCancel(r.Context())
	cancel()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r.WithContext(ctx))
	accepted := decodeRequestResponse[Job](t, w, http.StatusAccepted)
	if accepted.ID == "" || accepted.RequestID != id || w.Header().Get("Location") != "/v1/jobs/"+accepted.ID {
		t.Fatalf("accepted: %+v location=%s", accepted, w.Header().Get("Location"))
	}
	checkRequestRecord(t, s, "/v1", requestRecord{ID: id, Status: "active", JobID: accepted.ID})
	checkRequestRecord(t, s, prefix, requestRecord{ID: id, Status: "unknown", JobID: accepted.ID})
	duplicate := decodeRequestResponse[requestReply](t, requestAPI(t, s, http.MethodPost, prefix+op, `{"name":"Must not run"}`), http.StatusConflict)
	if duplicate.Error.Code != "request_already_admitted" || duplicate.Record != (requestRecord{ID: id, Status: "unknown", JobID: accepted.ID}) {
		t.Fatalf("duplicate from sibling library: %+v", duplicate)
	}
	if w := requestAPI(t, s, http.MethodGet, prefix+"/jobs/"+accepted.ID, ""); w.Code != http.StatusNotFound {
		t.Fatalf("foreign job is visible: %d %s", w.Code, w.Body)
	}
	<-s.gate
	held = false
	job := awaitAPIJob(t, s, accepted.ID)
	historyID := historyIdentity(t, job)
	if job["state"] != "succeeded" || job["request_id"] != id {
		t.Fatalf("job: %+v", job)
	}
	s.Close()
	reopened := requestServer(t, config)
	if requestEpochAt(t, reopened, "/v1") == epoch {
		t.Fatal("restart reused the epoch")
	}
	checkRequestRecord(t, reopened, "/v1", requestRecord{ID: id, Status: "succeeded", JobID: accepted.ID, HistoryID: historyID})
	checkRequestRecord(t, reopened, "/v1", requestRecord{ID: epoch + strings.Repeat("3", 32), Status: "closed"})
	retry := decodeRequestResponse[requestReply](t, requestAPI(t, reopened, http.MethodPost, "/v1"+op, `{"name":"Must not run"}`), http.StatusConflict)
	if retry.Error.Code != "request_epoch_mismatch" || retry.Epoch == epoch {
		t.Fatalf("replay after restart: %+v", retry)
	}
	entries, err := json.Marshal(runAPIJob(t, reopened, "playlist.list", "{}")["result"])
	if err != nil || strings.Count(string(entries), "Only once") != 1 || strings.Contains(string(entries), "Must not run") {
		t.Fatalf("playlist state: %s, %v", entries, err)
	}
}

func TestRequestFenceReplacesPrunedEpoch(t *testing.T) {
	for _, closeFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("close_first_%t", closeFirst), func(t *testing.T) {
			_, lib := testAPI(t)
			s := requestServer(t, Config{LibraryDir: lib, StatePath: filepath.Join(t.TempDir(), "state.db"), RequestFence: true})
			old := requestEpochAt(t, s, "/v1")
			if _, err := s.state.StartEpoch(context.Background(), time.Now().UTC().AddDate(0, 0, 31)); err != nil {
				t.Fatal(err)
			}
			if requestEpochAt(t, s, "/v1") != old {
				t.Fatal("capability should keep the old epoch until a transaction observes it missing")
			}
			path := "/v1/requests/" + old + strings.Repeat("4", 32)
			op := path + "/operations/playlist.create"
			if closeFirst {
				reply := decodeRequestResponse[requestReply](t, requestAPI(t, s, http.MethodPost, path+"/close", ""), http.StatusConflict)
				if reply.Error.Code != "request_unverifiable" {
					t.Fatalf("close from pruned epoch: %+v", reply)
				}
			}
			reply := decodeRequestResponse[requestReply](t, requestAPI(t, s, http.MethodPost, op, `{"name":"Must not run"}`), http.StatusConflict)
			if reply.Error.Code != "request_epoch_mismatch" || reply.Epoch == old || reply.Epoch != requestEpochAt(t, s, "/v1") {
				t.Fatalf("submit from pruned epoch: %+v", reply)
			}
			if len(s.jobs) != 0 {
				t.Fatal("a pruned request started a job")
			}
		})
	}
}

func TestRequestFenceStoresFailuresAndShutdownCancellation(t *testing.T) {
	_, lib := testAPI(t)
	config := Config{LibraryDir: lib, StatePath: filepath.Join(t.TempDir(), "state.db"), RequestFence: true}
	s := requestServer(t, config)
	epoch := requestEpochAt(t, s, "/v1")
	failedID := epoch + strings.Repeat("5", 32)
	cancelledID := epoch + strings.Repeat("6", 32)
	failed := decodeRequestResponse[Job](t, requestAPI(t, s, http.MethodPost, "/v1/requests/"+failedID+"/operations/track.update", `{"identifier":"missing track","genre":"House"}`), http.StatusAccepted)
	failedJob := awaitAPIJob(t, s, failed.ID)
	if failedJob["state"] != "failed" {
		t.Fatalf("failed job: %+v", failedJob)
	}
	failure, _ := failedJob["error"].(map[string]any)
	failedCode, _ := failure["code"].(string)
	if failedCode == "" {
		t.Fatalf("missing failure code: %+v", failedJob)
	}
	s.gate <- struct{}{}
	defer func() { <-s.gate }()
	cancelled := decodeRequestResponse[Job](t, requestAPI(t, s, http.MethodPost, "/v1/requests/"+cancelledID+"/operations/playlist.create", `{"name":"Must not run"}`), http.StatusAccepted)
	checkRequestRecord(t, s, "/v1", requestRecord{ID: cancelledID, Status: "active", JobID: cancelled.ID})
	s.Close()

	reopened := requestServer(t, config)
	checkRequestRecord(t, reopened, "/v1", requestRecord{ID: failedID, Status: "failed", JobID: failed.ID, ErrorCode: failedCode})
	checkRequestRecord(t, reopened, "/v1", requestRecord{ID: cancelledID, Status: "cancelled", JobID: cancelled.ID, ErrorCode: "cancelled"})
}

func TestRequestFenceStoreFailureNeverDispatches(t *testing.T) {
	_, lib := testAPI(t)
	s := requestServer(t, Config{LibraryDir: lib, StatePath: filepath.Join(t.TempDir(), "state.db"), RequestFence: true})
	epoch := requestEpochAt(t, s, "/v1")
	if err := s.state.Close(); err != nil {
		t.Fatal(err)
	}
	id := epoch + strings.Repeat("7", 32)
	path := "/v1/requests/" + id
	for _, request := range []struct{ route, body string }{
		{"/operations/playlist.create", `{"name":"Must not run"}`},
		{"/close", ""},
	} {
		reply := decodeRequestResponse[requestReply](t, requestAPI(t, s, http.MethodPost, path+request.route, request.body), http.StatusServiceUnavailable)
		if reply.Error.Code != "request_store_unavailable" || reply.Record != (requestRecord{}) {
			t.Fatalf("unexpected store failure: %+v", reply)
		}
	}
	if len(s.jobs) != 0 {
		t.Fatal("a failed admission dispatched a job")
	}
}

func TestRequestFenceAdmissionFaultsBeforeAndAfterCommit(t *testing.T) {
	_, lib := testAPI(t)
	for i, phase := range []state.FaultPhase{state.FaultBeforeCommit, state.FaultAfterCommit} {
		t.Run(string(phase), func(t *testing.T) {
			s := requestServer(t, Config{LibraryDir: lib, StatePath: filepath.Join(t.TempDir(), "state.db"), NoBackup: true, RequestFence: true})
			epoch := requestEpochAt(t, s, "/v1")
			id := fmt.Sprintf("%s%032x", epoch, i)
			path := "/v1/requests/" + id
			fault := state.RequestFault{Step: state.StepAdmit, Phase: phase}
			s.state.InjectRequestFault(func(point state.RequestFault) error {
				if point == fault {
					return errors.New("injected loss of admission acknowledgement")
				}
				return nil
			})
			reply := decodeRequestResponse[requestReply](t, requestAPI(t, s, http.MethodPost, path+"/operations/playlist.create", `{"name":"Must not run"}`), http.StatusServiceUnavailable)
			if reply.Error.Code != "request_store_unavailable" || len(s.jobs) != 0 {
				t.Fatalf("uncertain admission dispatched work: %+v", reply)
			}
			s.state.InjectRequestFault(nil)
			record := decodeRequestResponse[requestRecord](t, requestAPI(t, s, http.MethodPost, path+"/close", ""), http.StatusOK)
			if phase == state.FaultBeforeCommit {
				if record != (requestRecord{ID: id, Status: "closed"}) {
					t.Fatalf("rolled-back admission: %+v", record)
				}
			} else if record.ID != id || record.Status != "unknown" || record.JobID == "" {
				t.Fatalf("committed admission: %+v", record)
			}
		})
	}
}

func TestRequestFenceCapPreservesExistingRecords(t *testing.T) {
	_, lib := testAPI(t)
	s := requestServer(t, Config{LibraryDir: lib, StatePath: filepath.Join(t.TempDir(), "state.db"), NoBackup: true, RequestFence: true})
	s.state.LimitRequests(1)
	epoch := requestEpochAt(t, s, "/v1")
	first, second := epoch+strings.Repeat("b", 32), epoch+strings.Repeat("c", 32)
	closed := requestRecord{ID: first, Status: "closed"}
	checkRequestRecord(t, s, "/v1", closed)
	for _, request := range []struct{ route, body string }{
		{"/operations/playlist.create", `{"name":"Must not run"}`},
		{"/close", ""},
	} {
		reply := decodeRequestResponse[requestReply](t, requestAPI(t, s, http.MethodPost, "/v1/requests/"+second+request.route, request.body), http.StatusServiceUnavailable)
		if reply.Error.Code != "request_store_full" {
			t.Fatalf("capacity response: %+v", reply)
		}
	}
	checkRequestRecord(t, s, "/v1", closed)
	replay := decodeRequestResponse[requestReply](t, requestAPI(t, s, http.MethodPost, "/v1/requests/"+first+"/operations/playlist.create", `{"name":"Must not run"}`), http.StatusConflict)
	if replay.Error.Code != "request_closed" || replay.Record != closed {
		t.Fatalf("existing closure lost at capacity: %+v", replay)
	}
}

func TestRequestFenceConcurrentCopiesStartOneJob(t *testing.T) {
	_, lib := testAPI(t)
	s := requestServer(t, Config{LibraryDir: lib, StatePath: filepath.Join(t.TempDir(), "state.db"), NoBackup: true, RequestFence: true})
	epoch := requestEpochAt(t, s, "/v1")
	id := epoch + strings.Repeat("d", 32)
	path := "/v1/requests/" + id + "/operations/playlist.create"
	s.gate <- struct{}{}
	defer func() { <-s.gate }()
	const copies = 100
	responses := make(chan *httptest.ResponseRecorder, copies)
	start := make(chan struct{})
	var sends sync.WaitGroup
	for range copies {
		sends.Go(func() {
			<-start
			responses <- requestAPI(t, s, http.MethodPost, path, `{"name":"One winner"}`)
		})
	}
	close(start)
	sends.Wait()
	close(responses)
	accepted := 0
	var jobID string
	for w := range responses {
		var id string
		switch w.Code {
		case http.StatusAccepted:
			accepted++
			id = decodeRequestResponse[Job](t, w, http.StatusAccepted).ID
		case http.StatusConflict:
			reply := decodeRequestResponse[requestReply](t, w, http.StatusConflict)
			if reply.Error.Code != "request_already_admitted" {
				t.Fatalf("duplicate: %+v", reply)
			}
			id = reply.Record.JobID
		default:
			t.Fatalf("copy answered %d: %s", w.Code, w.Body)
		}
		if id == "" || (jobID != "" && id != jobID) {
			t.Fatalf("distinct admission identities %q and %q", id, jobID)
		}
		jobID = id
	}
	if accepted != 1 {
		t.Fatalf("accepted %d copies", accepted)
	}
	checkRequestRecord(t, s, "/v1", requestRecord{ID: id, Status: "active", JobID: jobID})
}

func TestRequestFenceCloseRacesAdmission(t *testing.T) {
	_, lib := testAPI(t)
	s := requestServer(t, Config{LibraryDir: lib, StatePath: filepath.Join(t.TempDir(), "state.db"), NoBackup: true, RequestFence: true})
	epoch := requestEpochAt(t, s, "/v1")
	// The write need not touch the library to prove the HTTP admission contract.
	s.operations["test.write"] = define("test.write", true, nil, func(context.Context, emptyParams) (any, error) { return nil, nil })
	for i := range 1000 {
		path := fmt.Sprintf("/v1/requests/%s%032x", epoch, i)
		var submitted, closed *httptest.ResponseRecorder
		var pair sync.WaitGroup
		pair.Go(func() { submitted = requestAPI(t, s, http.MethodPost, path+"/operations/test.write", "{}") })
		pair.Go(func() { closed = requestAPI(t, s, http.MethodPost, path+"/close", "") })
		pair.Wait()
		record := decodeRequestResponse[requestRecord](t, closed, http.StatusOK)
		switch submitted.Code {
		case http.StatusAccepted:
			job := decodeRequestResponse[Job](t, submitted, http.StatusAccepted)
			if record.Status == "closed" || record.JobID != job.ID {
				t.Fatalf("admitted request %s raced with %+v", job.ID, record)
			}
		case http.StatusConflict:
			reply := decodeRequestResponse[requestReply](t, submitted, http.StatusConflict)
			if reply.Error.Code != "request_closed" || record.Status != "closed" || reply.Record != record {
				t.Fatalf("refused request does not match close: %+v %+v", reply, record)
			}
		default:
			t.Fatalf("submit answered %d: %s", submitted.Code, submitted.Body)
		}
	}
}
