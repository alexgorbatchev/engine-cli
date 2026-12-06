package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/state"
)

func TestClearArtworkAndUndo(t *testing.T) {
	s, lib := testAPI(t)
	d, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Exec("UPDATE Track SET albumArtId=12,albumArt='image://planck/12',albumArtSourceHash='source' WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	job := runAPIJob(t, s, "track.update", `{"identifier":"1","clear_artwork":true}`)
	var id any
	if err := d.QueryRow("SELECT albumArtId FROM Track WHERE id=1").Scan(&id); err != nil {
		t.Fatal(err)
	}
	if id != nil {
		t.Fatal("artwork remains linked", id)
	}
	runAPIJob(t, s, "library.undo", `{"id":"`+job["history_id"].(string)+`"}`)
	if err := d.QueryRow("SELECT albumArtId FROM Track WHERE id=1").Scan(&id); err != nil {
		t.Fatal(err)
	}
	if id != int64(12) {
		t.Fatal("artwork undo lost identity", id)
	}
}

func TestArtworkUploadValidation(t *testing.T) {
	for _, tt := range []struct{ name, metadata, field, body string }{
		{"trailing JSON", `{"title":"Cover"} {}`, "artwork", "image"},
		{"unknown metadata", `{"unknown":true}`, "artwork", "image"},
		{"missing image", `{}`, "metadata", "{}"},
		{"unexpected field", `{}`, "other", "image"},
		{"oversized image", `{}`, "artwork", strings.Repeat("x", 8<<20+1)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var body bytes.Buffer
			writer := multipart.NewWriter(&body)
			if err := writer.WriteField("metadata", tt.metadata); err != nil {
				t.Fatal(err)
			}
			if err := writer.WriteField(tt.field, tt.body); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPut, "/v1/tracks/1", &body)
			request.Header.Set("Content-Type", writer.FormDataContentType())
			if _, err := readArtworkUpload(request); err == nil {
				t.Fatal("invalid upload accepted")
			}
		})
	}
}

func testUploadArtwork(_ context.Context, _ string, args ...string) ([]byte, error) {
	size := 256
	if slices.Contains(args, "crop=min(iw\\,ih):min(iw\\,ih),scale=1400:1400") {
		size = 1400
	}
	var out bytes.Buffer
	err := jpeg.Encode(&out, image.NewRGBA(image.Rect(0, 0, size, size)), nil)
	return out.Bytes(), err
}

func testArtworkUpload(t *testing.T) (*bytes.Buffer, string) {
	t.Helper()
	var body, cover bytes.Buffer
	if err := png.Encode(&cover, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("metadata", `{"title":"Uploaded cover"}`); err != nil {
		t.Fatal(err)
	}
	file, err := writer.CreateFormFile("artwork", "cover.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(cover.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return &body, writer.FormDataContentType()
}

func putArtworkUpload(t *testing.T, s *Server, path, contentType string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPut, path, body)
	r.Host = "localhost"
	r.Header.Set("Content-Type", contentType)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestMultipartMetadataEdit(t *testing.T) {
	s, _ := testAPI(t)
	s.config.ArtworkRunner = testUploadArtwork
	body, contentType := testArtworkUpload(t)
	w := putArtworkUpload(t, s, "/v1/tracks/1", contentType, body)
	if w.Code != http.StatusAccepted {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var job Job
	if err := json.Unmarshal(w.Body.Bytes(), &job); err != nil {
		t.Fatal(err)
	}
	// The accepted upload follows the ordinary job/undo contract.
	completed := awaitAPIJob(t, s, job.ID)
	if completed["state"] != "succeeded" {
		t.Fatalf("%+v", completed)
	}
	if !reflect.DeepEqual(completed["result"], map[string]any{"track_id": float64(1)}) {
		t.Fatalf("upload result must report the edited track ID: %+v", completed["result"])
	}
	metadata := requestAPI(t, s, http.MethodGet, "/v1/tracks/1", "")
	if !bytes.Contains(metadata.Body.Bytes(), []byte(`"title":"Uploaded cover"`)) {
		t.Fatal(metadata.Body)
	}
	w = requestAPI(t, s, http.MethodGet, "/v1/tracks/1/artwork?size=full", "")
	config, _, err := image.DecodeConfig(bytes.NewReader(w.Body.Bytes()))
	if err != nil || config.Width != 1400 || config.Height != 1400 {
		t.Fatalf("image=%+v error=%v response=%d", config, err, w.Code)
	}
	w = requestAPI(t, s, http.MethodGet, "/v1/tracks/1/artwork", "")
	config, _, err = image.DecodeConfig(bytes.NewReader(w.Body.Bytes()))
	if err != nil || config.Width != 256 || config.Height != 256 {
		t.Fatalf("thumbnail=%+v error=%v", config, err)
	}
	runAPIJob(t, s, "library.undo", `{"id":"`+completed["history_id"].(string)+`"}`)
	metadata = requestAPI(t, s, http.MethodGet, "/v1/tracks/1", "")
	if bytes.Contains(metadata.Body.Bytes(), []byte(`"title":"Uploaded cover"`)) {
		t.Fatal("undo did not restore metadata")
	}
	w = requestAPI(t, s, http.MethodGet, "/v1/tracks/1/artwork", "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("undo retained uploaded artwork: %d", w.Code)
	}
}

type uploadReaderFunc func([]byte) (int, error)

func (read uploadReaderFunc) Read(p []byte) (int, error) { return read(p) }

func TestKeyedArtworkUpload(t *testing.T) {
	_, lib := testAPI(t)
	s := requestServer(t, Config{
		LibraryDir: lib, StatePath: filepath.Join(t.TempDir(), "state.db"),
		NoBackup: true, RequestFence: true, ArtworkRunner: testUploadArtwork,
	})
	capability := decodeRequestResponse[struct {
		Epoch  string `json:"epoch"`
		Upload bool   `json:"track_upload"`
	}](t, requestAPI(t, s, http.MethodGet, "/v1/requests", ""), http.StatusOK)
	if !capability.Upload || len(capability.Epoch) != 16 {
		t.Fatalf("upload capability: %+v", capability)
	}
	requestID := func(digit string) string { return capability.Epoch + strings.Repeat(digit, 32) }
	uploadPath := func(id, track string) string { return "/v1/requests/" + id + "/tracks/" + track }
	doNotRead := uploadReaderFunc(func([]byte) (int, error) {
		t.Fatal("read the body for an upload that could not be admitted")
		return 0, io.EOF
	})

	id := requestID("1")
	body, contentType := testArtworkUpload(t)
	accepted := putArtworkUpload(t, s, uploadPath(id, "1"), contentType, body)
	job := decodeRequestResponse[Job](t, accepted, http.StatusAccepted)
	if job.RequestID != id || accepted.Header().Get("Location") != "/v1/jobs/"+job.ID {
		t.Fatalf("accepted job did not identify the request: %+v", job)
	}
	completed := awaitAPIJob(t, s, job.ID)
	historyID, _ := completed["history_id"].(string)
	if completed["state"] != "succeeded" || historyID == "" {
		t.Fatalf("artwork edit did not finish with undo: %+v", completed)
	}
	want := requestRecord{ID: id, Status: "succeeded", JobID: job.ID, HistoryID: historyID}
	duplicate := decodeRequestResponse[requestReply](t,
		putArtworkUpload(t, s, uploadPath(id, "99999"), contentType, doNotRead), http.StatusConflict)
	if duplicate.Error.Code != "request_already_admitted" || duplicate.Record != want {
		t.Fatalf("repeated upload did not return the original job: %+v", duplicate)
	}
	checkRequestRecord(t, s, "/v1", want)

	closed := requestRecord{ID: requestID("2"), Status: "closed"}
	checkRequestRecord(t, s, "/v1", closed)
	refused := decodeRequestResponse[requestReply](t,
		putArtworkUpload(t, s, uploadPath(closed.ID, "1"), contentType, doNotRead), http.StatusConflict)
	if refused.Error.Code != "request_closed" || refused.Record != closed {
		t.Fatalf("late upload did not return the closed request: %+v", refused)
	}

	// A close won after the preflight checked for an existing record, while
	// the upload was still streaming. Durable admission must recheck the ID.
	racing := requestRecord{ID: requestID("3"), Status: "closed"}
	body, contentType = testArtworkUpload(t)
	firstRead := true
	stream := uploadReaderFunc(func(p []byte) (int, error) {
		if firstRead {
			firstRead = false
			checkRequestRecord(t, s, "/v1", racing)
		}
		return body.Read(p)
	})
	refused = decodeRequestResponse[requestReply](t,
		putArtworkUpload(t, s, uploadPath(racing.ID, "1"), contentType, stream), http.StatusConflict)
	if refused.Error.Code != "request_closed" || refused.Record != racing {
		t.Fatalf("a close during upload did not fence it: %+v", refused)
	}

	unadmitted := requestRecord{ID: requestID("4"), Status: "closed"}
	s.state.InjectRequestFault(func(point state.RequestFault) error {
		if point.Step == state.StepAdmit && point.Phase == state.FaultBeforeCommit {
			return errors.New("test admission failure")
		}
		return nil
	})
	body, contentType = testArtworkUpload(t)
	failed := decodeRequestResponse[requestReply](t,
		putArtworkUpload(t, s, uploadPath(unadmitted.ID, "1"), contentType, body), http.StatusServiceUnavailable)
	s.state.InjectRequestFault(nil)
	if failed.Error.Code != "request_store_unavailable" {
		t.Fatalf("admission failure: %+v", failed)
	}
	checkRequestRecord(t, s, "/v1", unadmitted)
	s.mu.Lock()
	jobs := len(s.jobs)
	s.mu.Unlock()
	if jobs != 1 {
		t.Fatalf("dispatched %d jobs for one admitted upload", jobs)
	}
	runAPIJob(t, s, "library.undo", `{"id":"`+historyID+`"}`)
	if w := requestAPI(t, s, http.MethodGet, "/v1/tracks/1/artwork", ""); w.Code != http.StatusNotFound {
		t.Fatalf("undo retained the keyed upload: %d", w.Code)
	}
}
