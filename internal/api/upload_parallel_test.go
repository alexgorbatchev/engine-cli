package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Each upload looks up its track while earlier uploads write the library.
func TestParallelArtworkUploads(t *testing.T) {
	s, _ := testAPI(t)
	s.config.ArtworkRunner = testUploadArtwork
	body, contentType := testArtworkUpload(t)
	payload := body.Bytes()

	for round := range 5 {
		var wait sync.WaitGroup
		responses := make([]*httptest.ResponseRecorder, 8)
		for i := range responses {
			wait.Go(func() {
				responses[i] = putArtworkUpload(t, s, "/v1/tracks/1", contentType, bytes.NewReader(payload))
			})
		}
		wait.Wait()
		for i, response := range responses {
			if response.Code != http.StatusAccepted {
				t.Fatalf("round %d upload %d: %d %s", round, i, response.Code, response.Body)
			}
			var job Job
			if err := json.Unmarshal(response.Body.Bytes(), &job); err != nil {
				t.Fatal(err)
			}
			if done := awaitAPIJob(t, s, job.ID); done["state"] != "succeeded" {
				t.Errorf("round %d upload %d: %+v", round, i, done["error"])
			}
		}
		if t.Failed() {
			return
		}
	}
}

// A lookup made while a write holds the library waits for it, on both routes.
func TestArtworkUploadWaitsForWriter(t *testing.T) {
	_, lib := testAPI(t)
	s := requestServer(t, Config{
		LibraryDir: lib, StatePath: filepath.Join(t.TempDir(), "state.db"),
		NoBackup: true, RequestFence: true, ArtworkRunner: testUploadArtwork,
	})
	epoch := decodeRequestResponse[struct {
		Epoch string `json:"epoch"`
	}](t, requestAPI(t, s, http.MethodGet, "/v1/requests", ""), http.StatusOK).Epoch
	body, contentType := testArtworkUpload(t)
	payload := body.Bytes()

	for _, path := range []string{"/v1/tracks/1", "/v1/requests/" + epoch + strings.Repeat("1", 32) + "/tracks/1"} {
		if err := s.collection.Acquire(t.Context(), collectionCapacity); err != nil {
			t.Fatal(err)
		}
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answered <- putArtworkUpload(t, s, path, contentType, bytes.NewReader(payload))
		}()
		select {
		case response := <-answered:
			t.Errorf("%s read the library during a write: %d %s", path, response.Code, response.Body)
			s.collection.Release(collectionCapacity)
			continue
		case <-time.After(200 * time.Millisecond):
		}
		s.collection.Release(collectionCapacity)
		job := decodeRequestResponse[Job](t, <-answered, http.StatusAccepted)
		if done := awaitAPIJob(t, s, job.ID); done["state"] != "succeeded" {
			t.Errorf("%s: %+v", path, done)
		}
	}
}
