package api

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/approvedbrowse"
	"github.com/alexgorbatchev/engine-cli/internal/browsergrant"
	"github.com/alexgorbatchev/engine-cli/internal/testtemp"
)

func TestStandaloneBrowseVerifiesLocalRequests(t *testing.T) {
	s, music := browseFixture(t)
	s.config.browseLocations = approvedbrowse.Configure(t.Context(), []string{music}, nil)
	s.config.AllowedOrigins = []string{"https://engine.example"}
	for _, sample := range []struct {
		name    string
		path    string
		peer    string
		headers map[string]string
		status  int
		code    string
	}{
		{"direct", "?kind=import", "127.0.0.1:40000", nil, 200, "roots"},
		{"local proxy", "?kind=export", "127.0.0.1:40000", map[string]string{"X-Forwarded-Host": "engine-ui.localhost", "X-Forwarded-For": "::1"}, 200, "roots"},
		{"remote peer", "?kind=import", "192.0.2.1:40000", nil, 403, "browse_grant_required"},
		{"allowed remote browser origin", "?kind=import", "127.0.0.1:40000", map[string]string{"Origin": "https://engine.example"}, 403, "browse_grant_required"},
		{"remote proxy rewrites origin", "?kind=import", "127.0.0.1:40000", map[string]string{"X-Forwarded-Host": "engine.example", "X-Forwarded-For": "127.0.0.1"}, 403, "browse_grant_required"},
		{"remote proxy peer", "?kind=import", "127.0.0.1:40000", map[string]string{"X-Forwarded-Host": "engine-ui.localhost", "X-Forwarded-For": "192.0.2.1"}, 403, "browse_grant_required"},
		{"unknown proxy", "?kind=import", "127.0.0.1:40000", map[string]string{"X-Forwarded-Proto": "https"}, 403, "browse_grant_required"},
		{"forwarded", "?kind=import", "127.0.0.1:40000", map[string]string{"Forwarded": "for=192.0.2.1"}, 403, "browse_grant_required"},
		{"duplicate", "?kind=import&kind=export", "127.0.0.1:40000", nil, 400, "invalid_request"},
		{"malformed", "?kind=%ZZ", "127.0.0.1:40000", nil, 400, "invalid_request"},
		{"unknown kind", "?kind=other", "127.0.0.1:40000", nil, 400, "invalid_request"},
		{"unapproved root", "?kind=import&root=/&path=/", "127.0.0.1:40000", nil, 403, "browse_outside_roots"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/v1/system/browse"+sample.path, nil)
			req.RemoteAddr = sample.peer
			for key, value := range sample.headers {
				req.Header.Set(key, value)
			}
			w := httptest.NewRecorder()
			s.ServeHTTP(w, req)
			if w.Code != sample.status || !strings.Contains(w.Body.String(), `"`+sample.code+`"`) ||
				w.Header().Get("Cache-Control") != "no-store" ||
				(w.Code != 200 && strings.Contains(w.Body.String(), filepath.Base(music))) {
				t.Fatalf("got %d %s, want %d %s", w.Code, w.Body, sample.status, sample.code)
			}
		})
	}
}

func TestCompanionBrowseRequiresExplicitVerifiedScope(t *testing.T) {
	harness, library := browseFixture(t)
	harness.Close()
	s, err := NewCompanionServer(Config{LibraryDir: library, BrowseMusicFolders: []string{library}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	app, err := s.CompanionHandler(netip.MustParseAddrPort("127.0.0.1:8788"), companionTestOrigin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	key := s.CompanionLibraries()[0].Key
	path := "/v1/libraries/" + key + "/system/browse?kind=import"
	if w := requestWithCompanionGrant(app, "unverified", http.MethodGet, path, ""); w.Code != 401 {
		t.Fatalf("unverified grant returned %d", w.Code)
	}
	if w := requestWithCompanionGrant(app, "", http.MethodGet, path, ""); w.Code != 401 {
		t.Fatalf("missing grant returned %d", w.Code)
	}
	_, editOnly := approveCompanionLibrary(t, app, key, true)
	if w := requestWithCompanionGrant(app, editOnly, http.MethodGet, path, ""); w.Code != 403 || !strings.Contains(w.Body.String(), "browse_grant_required") {
		t.Fatalf("edit grant returned %d %s", w.Code, w.Body)
	}
	code, err := app.Approve(browsergrant.Access{LibraryKey: key, AllowBrowse: true})
	if err != nil {
		t.Fatal(err)
	}
	session, browse, err := app.Exchange(companionTestOrigin, code, "Safari")
	if err != nil {
		t.Fatal(err)
	}
	if w := requestWithCompanionGrant(app, browse, http.MethodGet, path, ""); w.Code != 200 ||
		!strings.Contains(w.Body.String(), `"roots":[{`) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("browse grant returned %d %s", w.Code, w.Body)
	}
	if w := requestWithCompanionGrant(app, browse, http.MethodGet, "/v1/libraries/another/system/browse?kind=import", ""); w.Code != 404 ||
		!strings.Contains(w.Body.String(), "unknown_resource") {
		t.Fatalf("unapproved library returned %d %s", w.Code, w.Body)
	}
	if !app.Revoke(session.ID) {
		t.Fatal("could not revoke browse grant")
	}
	if w := requestWithCompanionGrant(app, browse, http.MethodGet, path, ""); w.Code != 401 {
		t.Fatalf("revoked grant returned %d", w.Code)
	}

	code, err = app.Approve(browsergrant.Access{LibraryKey: key, AllowEdits: true, AllowBrowse: true})
	if err != nil {
		t.Fatal(err)
	}
	_, browse, err = app.Exchange(companionTestOrigin, code, "Safari")
	if err != nil {
		t.Fatal(err)
	}
	replacement, err := s.CompanionHandler(netip.MustParseAddrPort("127.0.0.1:8788"), companionTestOrigin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(replacement.Close)
	if err := replacement.Resume(app.StopForUpdate()); err != nil {
		t.Fatal(err)
	}
	if w := requestWithCompanionGrant(replacement, browse, http.MethodGet, path, ""); w.Code != 403 ||
		!strings.Contains(w.Body.String(), "browse_grant_required") {
		t.Fatalf("resumed session returned %d %s", w.Code, w.Body)
	}
}

func browseFixture(t *testing.T) (*Server, string) {
	t.Helper()
	testtemp.UseDisk(t) // Browsing refuses system locations such as /dev/shm.
	s, library := testAPI(t)
	physical, err := filepath.EvalSymlinks(library)
	if err != nil {
		t.Fatal(err)
	}
	return s, physical
}
