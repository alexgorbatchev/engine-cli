package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/browsergrant"
)

const companionTestOrigin = "https://engine.example"

func companionTestListener(t *testing.T, dispatch func(http.ResponseWriter, *http.Request, browsergrant.Session)) *CompanionAccess {
	t.Helper()
	addr := netip.MustParseAddrPort("127.0.0.1:8788")
	app, err := NewCompanionAccess(addr, companionTestOrigin, dispatch)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	return app
}

func companionTestRequest(method, path, body string) *http.Request {
	r := httptest.NewRequest(method, "http://127.0.0.1:8788"+path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:40000"
	r.Header.Set("Origin", companionTestOrigin)
	r.Header.Set("Content-Type", "application/json")
	return r
}

func TestCompanionRequiresExactLoopbackHostOriginAndGrant(t *testing.T) {
	dispatch := func(w http.ResponseWriter, r *http.Request, access browsergrant.Session) {
		t.Error("unpaired request reached the library dispatcher")
	}
	if _, err := NewCompanionAccess(netip.MustParseAddrPort("0.0.0.0:8788"), companionTestOrigin, dispatch); err == nil {
		t.Fatal("accepted a non-loopback listener")
	}
	if _, err := NewCompanionAccess(netip.MustParseAddrPort("127.0.0.1:8788"), "http://engine.example", dispatch); err == nil {
		t.Fatal("accepted non-HTTPS origin")
	}
	app := companionTestListener(t, dispatch)
	for _, test := range []struct {
		name   string
		change func(*http.Request)
	}{
		{"host", func(r *http.Request) { r.Host = "foreign.example:8788" }},
		{"peer", func(r *http.Request) { r.RemoteAddr = "192.0.2.1:8788" }},
		{"foreign origin", func(r *http.Request) { r.Header.Set("Origin", "https://foreign.example") }},
		{"missing origin", func(r *http.Request) { r.Header.Del("Origin") }},
		{"duplicate origin", func(r *http.Request) { r.Header.Add("Origin", companionTestOrigin) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := companionTestRequest(http.MethodOptions, "/v1/tracks", "")
			test.change(r)
			w := httptest.NewRecorder()
			app.ServeHTTP(w, r)
			if w.Code != http.StatusForbidden || w.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Fatalf("foreign preflight received %d with headers %v", w.Code, w.Header())
			}
		})
	}
	w := httptest.NewRecorder()
	app.ServeHTTP(w, companionTestRequest(http.MethodOptions, "/v1/tracks", ""))
	if w.Code != http.StatusNoContent || w.Header().Get("Access-Control-Allow-Origin") != companionTestOrigin ||
		!strings.Contains(w.Header().Get("Access-Control-Allow-Headers"), "Authorization") {
		t.Fatalf("approved preflight received %d with headers %v", w.Code, w.Header())
	}
	for _, path := range []string{"/v1/libraries", "/v1/tracks/1/audio", "/v1/jobs/secret", "/v1/pcm/secret/windows"} {
		r := companionTestRequest(http.MethodGet, path+"?token=unpaired", "")
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("unpaired %s received %d", path, w.Code)
		}
	}
}

func TestCompanionExchangeAndRevocationCancelAnAuthorizedRequest(t *testing.T) {
	sessions := make(chan browsergrant.Session, 1)
	app := companionTestListener(t, func(w http.ResponseWriter, r *http.Request, session browsergrant.Session) {
		sessions <- session
		<-r.Context().Done()
		w.WriteHeader(http.StatusNoContent)
	})
	code, err := app.Approve(browsergrant.Access{LibraryKey: "studio", AllowEdits: true})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]string{"code": code})
	if err != nil {
		t.Fatal(err)
	}
	for _, request := range []struct {
		r    *http.Request
		want int
	}{
		{companionTestRequest(http.MethodGet, companionPairPath, ""), http.StatusMethodNotAllowed},
		{companionTestRequest(http.MethodPost, companionPairPath, `{"code":"fake"}`), http.StatusUnauthorized},
		{companionTestRequest(http.MethodPost, companionPairPath, `{"code":"fake","extra":true}`), http.StatusBadRequest},
		{companionTestRequest(http.MethodPost, companionPairPath, string(body)+`{}`), http.StatusBadRequest},
		{companionTestRequest(http.MethodPost, companionPairPath+"?code="+url.QueryEscape(code), string(body)), http.StatusBadRequest},
	} {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, request.r)
		if w.Code != request.want {
			t.Fatalf("bad exchange received %d, want %d", w.Code, request.want)
		}
	}
	unsupported := companionTestRequest(http.MethodPost, companionPairPath, string(body))
	unsupported.Header.Set("Content-Type", "text/plain")
	w := httptest.NewRecorder()
	app.ServeHTTP(w, unsupported)
	if w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("text/plain exchange received %d", w.Code)
	}
	w = httptest.NewRecorder()
	app.ServeHTTP(w, companionTestRequest(http.MethodPost, companionPairPath, string(body)))
	var paired companionPairResponse
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &paired) != nil ||
		paired.Token == "" || paired.LibraryKey != "studio" || !paired.AllowEdits || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("pairing did not return the approved scope and protected credential")
	}
	for _, values := range [][]string{{"Basic " + paired.Token}, {"Bearer " + paired.Token, "Bearer invalid"}} {
		disallowed := companionTestRequest(http.MethodGet, "/v1/tracks/1/audio", "")
		disallowed.Header["Authorization"] = values
		w := httptest.NewRecorder()
		app.ServeHTTP(w, disallowed)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("invalid Authorization received %d", w.Code)
		}
	}
	r := companionTestRequest(http.MethodGet, "/v1/tracks/1/audio", "")
	r.Header.Set("Authorization", "Bearer "+paired.Token)
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	done := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r.WithContext(ctx))
		done <- w.Code
	}()
	select {
	case session := <-sessions:
		if session.Access.LibraryKey != "studio" || !app.Revoke(session.ID) {
			t.Fatal("authorized request did not carry a revocable library grant")
		}
	case <-ctx.Done():
		t.Fatal("authorized request did not reach the dispatcher")
	}
	select {
	case status := <-done:
		if status != http.StatusNoContent {
			t.Fatalf("revoked request finished with %d", status)
		}
	case <-ctx.Done():
		t.Fatal("revocation did not cancel the request")
	}
	w = httptest.NewRecorder()
	app.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("revoked credential received %d", w.Code)
	}
}

func TestCompanionResponseDisablesMediaCachingAndStopsRevokedWrites(t *testing.T) {
	for _, method := range []string{"header", "write", "flush"} {
		t.Run(method, func(t *testing.T) {
			response := httptest.NewRecorder()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			w := companionResponse{ResponseWriter: response, ctx: ctx}
			w.Header().Set("Cache-Control", "private, max-age=3600")
			switch method {
			case "header":
				w.WriteHeader(http.StatusPartialContent)
			case "write":
				if _, err := w.Write([]byte("approved")); err != nil {
					t.Fatal(err)
				}
			case "flush":
				if err := http.NewResponseController(w).Flush(); err != nil || !response.Flushed {
					t.Fatal("authorized event stream failed to flush", err)
				}
			}
			if response.Result().Header.Get("Cache-Control") != "no-store" {
				t.Fatal("protected media may be reused without authorization")
			}
			cancel()
			if n, err := w.Write([]byte("revoked")); n != 0 || !errors.Is(err, context.Canceled) {
				t.Fatal("revoked stream sent more data", err)
			}
			if err := http.NewResponseController(w).Flush(); !errors.Is(err, context.Canceled) {
				t.Fatal("revoked stream flushed again", err)
			}
		})
	}
}

func TestBrowserNameDistinguishesDerivedBrowsers(t *testing.T) {
	const chromium = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36"
	for userAgent, want := range map[string]string{
		chromium:                    "Chrome",
		chromium + " Edg/143.0.0.0": "Edge",
		chromium + " OPR/127.0.0.0": "Opera",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.6 Safari/605.1.15": "Safari",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:145.0) Gecko/20100101 Firefox/145.0":                                  "Firefox",
		"curl/8.7.1": "",
		"":           "",
	} {
		if got := browserName(userAgent); got != want {
			t.Errorf("%q was named %q, want %q", userAgent, got, want)
		}
	}
}
