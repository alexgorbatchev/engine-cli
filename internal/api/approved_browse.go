package api

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/approvedbrowse"
)

func (s *Server) browseInterchange(w http.ResponseWriter, r *http.Request) {
	session := companionSession(r.Context())
	allowed := localBrowseRequest(r)
	if s.config.companionMode || session.ID != "" {
		allowed = session.ID != "" && session.Access.AllowBrowse && session.Context != nil && session.Context.Err() == nil
	}
	if !allowed {
		writeError(w, http.StatusForbidden, "browse_grant_required", "browse access requires a verified local session or browse grant")
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid browse query")
		return
	}
	for key, values := range query {
		if len(values) != 1 || len(values[0]) > 4096 || (key != "kind" && key != "root" && key != "path" && key != "after" && key != "q") {
			writeError(w, http.StatusBadRequest, "invalid_request", "invalid browse parameter")
			return
		}
	}
	params := approvedbrowse.Request{Kind: query.Get("kind"), Root: query.Get("root"), Path: query.Get("path"), After: query.Get("after"), Search: query.Get("q")}
	if params.Kind != "import" && params.Kind != "export" {
		writeError(w, http.StatusBadRequest, "invalid_request", "choose import or export browsing")
		return
	}
	listing, err := s.config.browseLocations.List(r.Context(), params)
	switch {
	case errors.Is(err, approvedbrowse.ErrOutside):
		writeError(w, http.StatusForbidden, "browse_outside_roots", "folder is outside the approved locations")
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "browse_unavailable", "approved folder is unavailable")
	default:
		writeJSON(w, http.StatusOK, listing)
	}
}

func localBrowseRequest(r *http.Request) bool {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || !peer.Addr().Unmap().IsLoopback() || !loopbackBrowseHost(r.Host) {
		return false
	}
	origins := r.Header.Values("Origin")
	if len(origins) > 1 {
		return false
	}
	if len(origins) == 1 {
		origin, err := url.Parse(origins[0])
		if err != nil || !loopbackBrowseHost(origin.Host) {
			return false
		}
	}
	// Proxies that preserve the original host and peer (including devhost) must
	// report a wholly local hop. A translated Origin alone grants nothing.
	if len(r.Header.Values("Forwarded")) > 0 {
		return false
	}
	forwardedHost := r.Header.Values("X-Forwarded-Host")
	forwardedFor := r.Header.Values("X-Forwarded-For")
	if len(forwardedHost) == 0 && len(forwardedFor) == 0 {
		return len(r.Header.Values("X-Forwarded-Proto")) == 0
	}
	if len(forwardedHost) != 1 || !loopbackBrowseHost(forwardedHost[0]) || len(forwardedFor) != 1 {
		return false
	}
	address, err := netip.ParseAddr(strings.TrimSpace(forwardedFor[0]))
	return err == nil && address.Unmap().IsLoopback()
}

func loopbackBrowseHost(host string) bool {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	if address, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		return address.Unmap().IsLoopback()
	}
	return host == "localhost" || strings.HasSuffix(host, ".localhost") && !strings.ContainsAny(host, " ,/\\\t\r\n")
}
