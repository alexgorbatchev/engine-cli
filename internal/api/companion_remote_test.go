package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/browsergrant"
)

func remoteRequest(ctx context.Context, s *Server, browser string, access browsergrant.Access, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	s.ServeRemoteRequest(w, r, browser, access)
	return w
}

func TestRemoteRequestsKeepLibrariesBrowsersAndEditsApart(t *testing.T) {
	ctx := t.Context()
	s, selected := testAPI(t)
	other, otherPath := testAPI(t)
	other.Close()
	opened, err := s.openLibraryPaths([]string{selected, otherPath})
	if err != nil || len(opened) != 2 {
		t.Fatal("could not open two fixture libraries", err)
	}
	if err := os.WriteFile(filepath.Join(selected, "song.mp3"), []byte("0123456789"), 0600); err != nil {
		t.Fatal(err)
	}
	library, second := opened[0].URL, opened[1].URL
	access := browsergrant.Access{LibraryKey: opened[0].Key}
	for _, path := range []string{second + "/tracks", second + "/tracks/1/audio", "/v1/tracks", library + "/staging", library + "/system/browse?kind=import", "/v1/library-preferences"} {
		if w := remoteRequest(ctx, s, "browser-1", access, http.MethodGet, path, ""); w.Code != http.StatusNotFound && w.Code != http.StatusForbidden {
			t.Fatal("reached beyond the approval", path, w.Code)
		}
	}
	if w := remoteRequest(ctx, s, "browser-1", browsergrant.Access{LibraryKey: "unknown"}, http.MethodGet, "/v1/libraries", ""); w.Code != http.StatusNotFound {
		t.Fatal(w.Code)
	}
	rating := `{"identifier":"1","rating_stars":4}`
	if w := remoteRequest(ctx, s, "browser-1", access, http.MethodPost, library+"/operations/track.update", rating); w.Code != http.StatusNotFound {
		t.Fatal("a read-only approval accepted an edit", w.Code)
	}
	if w := remoteRequest(ctx, s, "browser-1", access, http.MethodGet, library+"/tracks/1/audio", ""); w.Body.String() != "0123456789" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("approved media", w.Code, w.Header())
	}
	// The browser that started a job reads it with a later request, as it would after its laptop reconnected.
	asked, cancel := context.WithCancel(ctx)
	w := remoteRequest(asked, s, "browser-1", access, http.MethodPost, library+"/operations/track.list", `{}`)
	cancel()
	job := w.Header().Get("Location")
	if w.Code != http.StatusAccepted || job == "" {
		t.Fatal(w.Code, w.Body)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		var view Job
		w := remoteRequest(ctx, s, "browser-1", access, http.MethodGet, job, "")
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &view) != nil {
			t.Fatal("the browser lost its job", w.Code)
		}
		if view.State == "succeeded" {
			break
		}
		if terminal(view.State) || time.Now().After(deadline) {
			t.Fatal("ending the request ended its job", view.State)
		}
	}
	if w := remoteRequest(ctx, s, "browser-2", access, http.MethodGet, job, ""); w.Code != http.StatusNotFound {
		t.Fatal("another browser read the job", w.Code)
	}
	if w := remoteRequest(ctx, s, "browser-1", browsergrant.Access{LibraryKey: opened[1].Key}, http.MethodGet, strings.Replace(job, library, second, 1), ""); w.Code != http.StatusNotFound {
		t.Fatal("the job is visible through another library", w.Code)
	}
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if w := remoteRequest(ended, s, "browser-1", access, http.MethodGet, library+"/tracks/1/audio", ""); w.Body.Len() != 0 {
		t.Fatal("media was sent after access ended")
	}
}
