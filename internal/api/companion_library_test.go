package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/browsergrant"
	"github.com/alexgorbatchev/engine-cli/internal/intake"
	"github.com/alexgorbatchev/engine-cli/internal/systemcheck"
)

func TestCompanionStartupPreservesStandaloneIntakeAndDiscovery(t *testing.T) {
	harness, library := testAPI(t)
	harness.Close()
	otherHarness, other := testAPI(t)
	otherHarness.Close()
	for _, path := range []string{library, other} {
		store, err := intake.Open(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}
	config := Config{LibraryDir: library, LibraryPaths: []string{other}}
	companion, err := NewCompanionServer(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(companion.Close)
	if len(companion.CompanionLibraries()) != 2 || len(companion.intake.entries) != 0 {
		t.Fatal("companion must open both selections without resuming intake")
	}
	known, err := companion.state.List(t.Context())
	if err != nil || len(known) != 0 {
		t.Fatalf("companion recorded standalone library preferences: %v, %v", known, err)
	}

	standalone, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(standalone.Close)
	if len(standalone.intake.entries) != 2 {
		t.Fatal("standalone API did not resume both enrolled libraries")
	}
	known, err = standalone.state.List(t.Context())
	if err != nil || len(known) != 2 {
		t.Fatalf("standalone API did not remember both libraries: %v, %v", known, err)
	}
}

func approveCompanionLibrary(t *testing.T, app *CompanionAccess, key string, edit bool) (browsergrant.Session, string) {
	t.Helper()
	code, err := app.Approve(browsergrant.Access{LibraryKey: key, AllowEdits: edit})
	if err != nil {
		t.Fatal(err)
	}
	session, token, err := app.Exchange(companionTestOrigin, code, "Safari")
	if err != nil {
		t.Fatal(err)
	}
	return session, token
}

func requestWithCompanionGrant(app *CompanionAccess, token, method, path, body string) *httptest.ResponseRecorder {
	r := companionTestRequest(method, path, body)
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	return w
}

func TestCompanionLibraryGrantScopesReadsPlaybackAndJobs(t *testing.T) {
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
	app, err := s.CompanionHandler(netip.MustParseAddrPort("127.0.0.1:8788"), companionTestOrigin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	session, token := approveCompanionLibrary(t, app, opened[0].Key, false)
	_, anotherBrowser := approveCompanionLibrary(t, app, opened[0].Key, false)
	if _, err := app.Approve(browsergrant.Access{LibraryKey: "missing-library"}); !errors.Is(err, browsergrant.ErrPairingDenied) {
		t.Fatal("unknown approval selected a fallback library", err)
	}
	library := opened[0].URL
	for _, request := range []struct {
		method, url, body string
	}{
		{http.MethodGet, opened[1].URL + "/tracks/1", ""},
		{http.MethodGet, opened[1].URL + "/tracks/1/audio", ""},
		{http.MethodGet, opened[1].URL + "/tracks/1/artwork", ""},
		{http.MethodPost, opened[1].URL + "/tracks/1/pcm", `{"sample_rate":48000}`},
		{http.MethodGet, "/v1/tracks/1", ""},
		{http.MethodPost, "/v1/libraries", `{"paths":["/tmp"]}`},
		{http.MethodGet, "/v1/library-preferences", ""},
		{http.MethodGet, library + "/staging", ""},
		{http.MethodGet, library + "/system/check?checks=engine_desktop", ""},
		{http.MethodGet, library + "/tracks/../staging", ""},
		{http.MethodGet, library + "/tracks%2f1", ""},
		{http.MethodPost, library + "/operations/tools.install", `{}`},
		{http.MethodPost, library + "/operations/track.update", `{"identifier":"1","title":"Unauthorised"}`},
	} {
		w := requestWithCompanionGrant(app, token, request.method, request.url, request.body)
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s %s returned %d for an out-of-scope request", request.method, request.url, w.Code)
		}
	}
	w := requestWithCompanionGrant(app, token, http.MethodGet, "/v1/libraries", "")
	var libraries []openedLibrary
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &libraries) != nil || len(libraries) != 1 || libraries[0].URL != library {
		t.Fatal("browser saw libraries outside the grant", w.Code, w.Body)
	}
	w = requestWithCompanionGrant(app, token, http.MethodGet, "/v1/operations", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "track.list") || strings.Contains(w.Body.String(), "tools.install") {
		t.Fatal("operation catalog differs from the granted read operations", w.Code)
	}
	w = requestWithCompanionGrant(app, token, http.MethodGet, library+"/tracks/1", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Curated title") {
		t.Fatal("grant could not read the selected track", w.Code)
	}
	r := companionTestRequest(http.MethodGet, library+"/tracks/1/audio", "")
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Range", "bytes=2-5")
	w = httptest.NewRecorder()
	app.ServeHTTP(w, r)
	if w.Code != http.StatusPartialContent || w.Body.String() != "2345" || w.Result().Header.Get("Cache-Control") != "no-store" {
		t.Fatal("granted range request did not stream the requested media uncached", w.Code)
	}
	w = requestWithCompanionGrant(app, token, http.MethodPost, library+"/operations/track.list", `{}`)
	location := w.Header().Get("Location")
	if w.Code != http.StatusAccepted || !strings.HasPrefix(location, library+"/jobs/") {
		t.Fatal("allowed collection job did not return a scoped location", w.Code)
	}
	for _, attempt := range []struct{ method, url string }{
		{http.MethodGet, location}, {http.MethodGet, location + "/events"}, {http.MethodPost, location + "/cancel"},
	} {
		if w := requestWithCompanionGrant(app, anotherBrowser, attempt.method, attempt.url, ""); w.Code != http.StatusNotFound {
			t.Fatal("another grant accessed the selected browser's job", w.Code)
		}
		if w := requestAPI(t, s, attempt.method, attempt.url, ""); w.Code != http.StatusNotFound {
			t.Fatal("standalone request accessed the selected browser's job", w.Code)
		}
	}
	if result := awaitCompanionJob(t, app, token, library, location); result["state"] != "succeeded" {
		t.Fatal("owner could not observe a successful job", result)
	}
	if !app.Revoke(session.ID) {
		t.Fatal("could not revoke selected grant")
	}
	for _, resource := range []string{library + "/tracks/1/audio", location, library + "/pcm/retained"} {
		if w := requestWithCompanionGrant(app, token, http.MethodGet, resource, ""); w.Code != http.StatusUnauthorized {
			t.Fatal("revoked browser retained access", w.Code)
		}
	}
	if w := requestAPI(t, s, http.MethodPost, "/v1/operations/track.list", `{}`); w.Code != http.StatusAccepted {
		t.Fatal("standalone collection operation no longer works", w.Code)
	}
}

func awaitCompanionJob(t *testing.T, app *CompanionAccess, token, library, location string) map[string]any {
	t.Helper()
	trustedJobs := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request := companionTestRequest(r.Method, library+strings.TrimPrefix(r.URL.Path, "/v1"), "")
		request.Header.Set("Authorization", "Bearer "+token)
		app.ServeHTTP(w, request.WithContext(r.Context()))
	})
	return awaitAPIJob(t, trustedJobs, strings.TrimPrefix(location, library+"/jobs/"))
}

func TestCompanionEditRequiresScopeDesktopProtectionAndReviewedUndo(t *testing.T) {
	s, selected := testAPI(t)
	opened, err := s.openLibraryPaths([]string{selected})
	if err != nil || len(opened) != 1 {
		t.Fatal("open the fixture library", err)
	}
	app, err := s.CompanionHandler(netip.MustParseAddrPort("127.0.0.1:8788"), companionTestOrigin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	_, token := approveCompanionLibrary(t, app, opened[0].Key, true)
	_, other := approveCompanionLibrary(t, app, opened[0].Key, true)
	library := opened[0].URL
	run := func(op, body string) map[string]any {
		t.Helper()
		w := requestWithCompanionGrant(app, token, http.MethodPost, library+"/operations/"+op, body)
		if w.Code != http.StatusAccepted {
			t.Fatal("submit approved operation", w.Code, w.Body)
		}
		return awaitCompanionJob(t, app, token, library, w.Header().Get("Location"))
	}
	for _, body := range []string{
		`{"identifier":"1","rating_stars":4,"ARTWORK_PATH":"/tmp/file"}`,
		`{"identifier":"song.mp3","rating_stars":4}`,
	} {
		if w := requestWithCompanionGrant(app, token, http.MethodPost, library+"/operations/track.update", body); w.Code != http.StatusBadRequest {
			t.Fatal("edit attempted an unapproved input", w.Code)
		}
	}
	child := opened[0].server
	check := child.config.CheckSystem
	child.config.CheckSystem = func(context.Context, []string) (*systemcheck.Report, error) {
		return &systemcheck.Report{Checks: map[string]systemcheck.Result{
			systemcheck.EngineDesktop: {Status: "ok", Running: new(true), PIDs: []int{123}},
		}}, nil
	}
	desktopURL := library + "/system/check?checks=engine_desktop"
	w := requestWithCompanionGrant(app, token, http.MethodGet, desktopURL, "")
	var status systemcheck.Report
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &status) != nil {
		t.Fatal("edit grant could not observe Desktop status", w.Code, w.Body)
	}
	if desktop := status.Checks[systemcheck.EngineDesktop]; desktop.Running == nil || !*desktop.Running || desktop.PIDs == nil || len(desktop.PIDs) != 0 {
		t.Fatal("Desktop status did not report running with process identifiers removed", status.Checks)
	}
	for _, resource := range []string{
		"/v1/system/check?checks=engine_desktop",
		library + "/system/check",
		desktopURL + "&checks=other",
	} {
		if w := requestWithCompanionGrant(app, token, http.MethodGet, resource, ""); w.Code != http.StatusNotFound {
			t.Fatal("edit grant exposed a system check outside its scope", resource, w.Code)
		}
	}
	revisionResponse := requestWithCompanionGrant(app, token, http.MethodGet, library+"/tracks/1", "")
	var shown struct {
		Revision string `json:"metadataRevision"`
	}
	if revisionResponse.Code != http.StatusOK || json.Unmarshal(revisionResponse.Body.Bytes(), &shown) != nil || shown.Revision == "" {
		t.Fatal("the edit grant did not read a track revision", revisionResponse.Code, revisionResponse.Body)
	}
	rating := reviewRequest(t, map[string]any{"identifier": "1", "rating_stars": 4, "expected_revision": shown.Revision})
	if job := run("track.update", rating); job["state"] != "failed" {
		t.Fatal("companion edit bypassed Desktop protection", job)
	}
	child.config.CheckSystem = func(context.Context, []string) (*systemcheck.Report, error) {
		return nil, errors.New("test process query failed")
	}
	if w := requestWithCompanionGrant(app, token, http.MethodGet, desktopURL, ""); w.Code != http.StatusServiceUnavailable {
		t.Fatal("an unavailable Desktop check did not fail closed", w.Code)
	}
	child.config.CheckSystem = check
	edit := run("track.update", rating)
	id := historyIdentity(t, edit)
	if w := requestWithCompanionGrant(app, token, http.MethodGet, library+"/tracks/1", ""); !strings.Contains(w.Body.String(), `"ratingStars":4`) {
		t.Fatal("approved edit did not update the rating", w.Body)
	}
	undoURL := library + "/operations/library.undo"
	previewBody := reviewRequest(t, map[string]any{"id": id, "dry_run": true})
	if w := requestWithCompanionGrant(app, other, http.MethodPost, undoURL, previewBody); w.Code != http.StatusNotFound {
		t.Fatal("another session reviewed an edit it did not own", w.Code)
	}
	for _, fields := range []map[string]any{
		{"id": id},
		{"id": id, "LIBRARY": "/tmp", "dry_run": true},
		{"id": id, "force": true, "dry_run": true},
	} {
		if w := requestWithCompanionGrant(app, token, http.MethodPost, undoURL, reviewRequest(t, fields)); w.Code != http.StatusBadRequest {
			t.Fatal("unsafe undo input was accepted", w.Code)
		}
	}
	review := undoReview(t, run("library.undo", previewBody))
	if review.PlanToken == "" {
		t.Fatal("undo did not produce a plan", review)
	}
	if job := run("library.undo", reviewRequest(t, map[string]any{"id": id, "plan_token": review.PlanToken})); job["state"] != "succeeded" {
		t.Fatal("applying the reviewed undo failed", job)
	}
	if w := requestWithCompanionGrant(app, token, http.MethodGet, library+"/tracks/1", ""); !strings.Contains(w.Body.String(), `"ratingStars":0`) {
		t.Fatal("reviewed undo did not restore the rating", w.Body)
	}
}
