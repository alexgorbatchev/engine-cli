package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/browsergrant"
)

const companionPairPath = "/v1/companion/pair"

// CompanionProtocol changes when the companion protocol breaks compatibility.
const CompanionProtocol = 1

// CompanionAccess is the browser-facing boundary of a companion listener.
// Only the local controller calls its pairing approval and revocation methods.
type CompanionAccess struct {
	*browsergrant.Pairing
	DesktopVersion string
	addr           netip.AddrPort
	origin         string
	libraryOpen    func(string) bool
	dispatch       func(http.ResponseWriter, *http.Request, browsergrant.Session)
}

func NewCompanionAccess(addr netip.AddrPort, origin string, dispatch func(http.ResponseWriter, *http.Request, browsergrant.Session)) (*CompanionAccess, error) {
	if !addr.Addr().IsLoopback() || addr.Port() == 0 || dispatch == nil {
		return nil, fmt.Errorf("companion access requires a loopback listener and a scoped handler")
	}
	pairing, err := browsergrant.NewPairing(origin)
	if err != nil {
		return nil, err
	}
	return &CompanionAccess{Pairing: pairing, addr: addr, origin: origin, dispatch: dispatch}, nil
}

func (c *CompanionAccess) Approve(access browsergrant.Access) (string, error) {
	if c.libraryOpen != nil && !c.libraryOpen(access.LibraryKey) {
		return "", browsergrant.ErrPairingDenied
	}
	return c.Pairing.Approve(access)
}

func (c *CompanionAccess) Resume(saved browsergrant.Restart) error {
	// The new listener may have a different set of approved locations.
	// A fresh local approval is required before browsing that set.
	for i := range saved.Grants {
		saved.Grants[i].Access.AllowBrowse = false
	}
	return c.ResumeAfterUpdate(saved, c.libraryOpen)
}

func (c *CompanionAccess) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || !peer.Addr().Unmap().IsLoopback() || r.Host != c.addr.String() {
		writeError(w, http.StatusForbidden, "invalid_host", "use the companion loopback address")
		return
	}
	w.Header().Set("Vary", "Origin")
	origins := r.Header.Values("Origin")
	if len(origins) != 1 || origins[0] != c.origin {
		writeError(w, http.StatusForbidden, "origin_denied", "browser origin is not allowed")
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", c.origin)
	w.Header().Set("Access-Control-Expose-Headers", "Location, Accept-Ranges, Content-Range, X-PCM-Generation, X-PCM-Sample-Rate, X-PCM-Channels, X-PCM-Start-Frame, X-PCM-Frame-Count, X-PCM-Length-Frames, ETag, X-Waveform-Sample-Rate, X-Waveform-Block-Frames, X-Waveform-Frames")
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, POST, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Last-Event-ID, Range")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.URL.Path == companionPairPath {
		c.pair(w, r)
		return
	}
	if r.URL.Path == "/v1/companion/version" {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeError(w, http.StatusMethodNotAllowed, "invalid_request", "use GET to inspect compatibility")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"protocol": CompanionProtocol, "desktop_version": c.DesktopVersion})
		return
	}
	authorization := r.Header.Values("Authorization")
	var token string
	if len(authorization) == 1 {
		if value, ok := strings.CutPrefix(authorization[0], "Bearer "); ok {
			token = value
		}
	}
	session, err := c.Authorize(c.origin, token)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "companion_grant_required", "pair the browser with the companion")
		return
	}
	ctx, cancel := context.WithCancel(context.WithValue(r.Context(), companionSessionKey{}, session))
	stop := context.AfterFunc(session.Context, cancel)
	defer stop()
	defer cancel()
	if session.Context.Err() != nil {
		writeError(w, http.StatusUnauthorized, "companion_grant_required", "pair the browser with the companion")
		return
	}
	c.dispatch(companionResponse{ResponseWriter: w, ctx: ctx}, r.WithContext(ctx), session)
}

// Protected responses cannot reuse the standalone API's media cache policy.
// Write also stops a stream whose handler doesn't observe cancellation itself.
type companionResponse struct {
	http.ResponseWriter
	ctx context.Context
}

func (w companionResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w companionResponse) WriteHeader(status int) {
	w.Header().Set("Cache-Control", "no-store")
	w.ResponseWriter.WriteHeader(status)
}

func (w companionResponse) Write(data []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	w.Header().Set("Cache-Control", "no-store")
	return w.ResponseWriter.Write(data)
}

func (w companionResponse) FlushError() error {
	if err := w.ctx.Err(); err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// browserName labels a grant for the local approval list. It never affects access.
// Other Chromium browsers can present themselves as Chrome.
func browserName(userAgent string) string {
	// Browsers name the engines they derive from, so the most specific token comes first.
	for _, browser := range []struct{ token, name string }{
		{"Edg/", "Edge"}, {"OPR/", "Opera"}, {"Firefox/", "Firefox"},
		{"Chrome/", "Chrome"}, {"Version/", "Safari"},
	} {
		if strings.Contains(userAgent, browser.token) {
			return browser.name
		}
	}
	return ""
}

type companionPairResponse struct {
	Token      string    `json:"token"`
	LibraryKey string    `json:"library_key"`
	AllowEdits bool      `json:"allow_edits"`
	ExpiresAt  time.Time `json:"expires_at"`
}

func (c *CompanionAccess) pair(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeError(w, http.StatusMethodNotAllowed, "invalid_request", "use POST to pair")
		return
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "invalid_content_type", "use application/json")
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	var body struct {
		Code string `json:"code"`
	}
	if r.URL.RawQuery != "" || decoder.Decode(&body) != nil || decoder.Decode(new(any)) != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid_request", "supply a pairing code in the request body")
		return
	}
	session, token, err := c.Exchange(c.origin, body.Code, browserName(r.UserAgent()))
	if err != nil {
		writeError(w, http.StatusUnauthorized, "companion_pairing_denied", "request a new code from the companion")
		return
	}
	writeJSON(w, http.StatusOK, companionPairResponse{
		Token: token, LibraryKey: session.Access.LibraryKey, AllowEdits: session.Access.AllowEdits, ExpiresAt: session.ExpiresAt,
	})
}
