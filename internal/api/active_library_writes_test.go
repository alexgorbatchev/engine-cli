package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/browsergrant"
)

func TestActiveLibraryWritesObservation(t *testing.T) {
	s, _ := testAPI(t)
	library := s.CompanionLibraries()[0]
	entered := make(chan struct{})
	s.operations["test.active-write"] = define("test.active-write", true, nil, func(ctx context.Context, _ emptyParams) (any, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	running := submitAPIJob(t, s, "test.active-write", `{}`)
	waitSignal(t, entered)
	queued := submitAPIJob(t, s, "playlist.create", `{"name":"Private crate draft"}`)
	read := submitAPIJob(t, s, "playlist.list", `{}`)
	expectList := func(w *httptest.ResponseRecorder, states ...string) {
		t.Helper()
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("activity request: %d %s", w.Code, w.Body)
		}
		body := w.Body.String()
		for _, private := range []string{running, queued, read, "Private crate draft", "parameters", "result", "playlist.list"} {
			if strings.Contains(body, private) {
				t.Fatalf("activity returned private or irrelevant data: %s", body)
			}
		}
		var writes []activeLibraryWrite
		if err := json.Unmarshal(w.Body.Bytes(), &writes); err != nil || writes == nil || len(writes) != len(states) {
			t.Fatalf("unexpected activity: %s (%v)", body, err)
		}
		for index, state := range states {
			want := observedJob(t, s, []string{running, queued}[index])
			row := writes[index]
			if row.State != state || row.Operation != want.Operation || row.ActivityID == "" ||
				row.ActivityID != want.ActivityID || !row.CreatedAt.Equal(want.CreatedAt) || (row.StartedAt != nil) != (state == "running") {
				t.Fatalf("activity entry: %+v, full job: %+v", row, want)
			}
			status := requestAPI(t, s, http.MethodGet, "/v1/jobs/"+row.ActivityID, "")
			if status.Code != http.StatusNotFound {
				t.Fatalf("activity ID gave access to the full job: %d", status.Code)
			}
		}
	}
	path := "/v1/libraries/" + library.Key + "/jobs/active-writes"
	expectList(requestAPI(t, s, http.MethodGet, path, ""), "running", "queued")
	for _, edits := range []bool{false, true} {
		w := httptest.NewRecorder()
		r := companionTestRequest(http.MethodGet, path, "")
		s.companionLibraryRequest(w, r, browsergrant.Session{Access: browsergrant.Access{LibraryKey: library.Key, AllowEdits: edits}})
		if edits {
			expectList(w, "running", "queued")
		} else if w.Code != http.StatusNotFound {
			t.Fatalf("view-only grant received activity: %d", w.Code)
		}
	}
	requestAPI(t, s, http.MethodPost, "/v1/jobs/"+queued+"/cancel", "")
	awaitAPIJob(t, s, queued)
	requestAPI(t, s, http.MethodPost, "/v1/jobs/"+running+"/cancel", "")
	awaitAPIJob(t, s, running)
	awaitAPIJob(t, s, read)
	expectList(requestAPI(t, s, http.MethodGet, path, ""))
}
