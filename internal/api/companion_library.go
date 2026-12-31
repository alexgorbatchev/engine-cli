package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/netip"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/browsergrant"
	"github.com/alexgorbatchev/engine-cli/internal/systemcheck"
)

type companionSessionKey struct{}

type CompanionLibrary struct {
	Key  string `json:"key"`
	Path string `json:"path"`
}

// NewCompanionServer opens only the chosen libraries without resuming intake
// or recording them in standalone discovery preferences.
func NewCompanionServer(config Config) (*Server, error) {
	config.companionMode = true
	return New(config)
}

// CompanionLibraries supplies the native controller with its local selection.
func (s *Server) CompanionLibraries() []CompanionLibrary {
	s.mu.Lock()
	defer s.mu.Unlock()
	libraries := make([]CompanionLibrary, 0, len(s.libraries))
	for _, lib := range s.libraries {
		libraries = append(libraries, CompanionLibrary{Key: lib.Key, Path: lib.Path})
	}
	sort.Slice(libraries, func(i, j int) bool { return libraries[i].Path < libraries[j].Path })
	return libraries
}

func companionSessionID(ctx context.Context) string {
	return companionSession(ctx).ID
}

func companionSession(ctx context.Context) browsergrant.Session {
	session, _ := ctx.Value(companionSessionKey{}).(browsergrant.Session)
	return session
}

// CompanionHandler shares the standalone server's library and write barriers
// while exposing only the collection routes covered by a browser grant.
func (s *Server) CompanionHandler(addr netip.AddrPort, origin string) (*CompanionAccess, error) {
	access, err := NewCompanionAccess(addr, origin, s.companionLibraryRequest)
	if err == nil {
		access.libraryOpen = func(key string) bool { return s.companionLibrary(key).server != nil }
	}
	return access, err
}

// ServeRemoteRequest answers one request that a remote access service relayed.
// The caller names the library and access from an approval given on this
// computer. The browser label keeps one signed-in browser's jobs and playback
// apart from every other session, and stays the same when it reconnects.
func (s *Server) ServeRemoteRequest(w http.ResponseWriter, r *http.Request, browser string, access browsergrant.Access) {
	digest := sha256.Sum256([]byte("remote\n" + browser + "\n" + access.LibraryKey))
	session := browsergrant.Session{ID: "remote-" + hex.EncodeToString(digest[:]), Access: access, Context: r.Context()}
	ctx := context.WithValue(r.Context(), companionSessionKey{}, session)
	s.companionLibraryRequest(companionResponse{ResponseWriter: w, ctx: ctx}, r.WithContext(ctx), session)
}

func (s *Server) companionLibrary(key string) openedLibrary {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, open := range s.libraries {
		if open.Key == key && !s.closed {
			return open
		}
	}
	return openedLibrary{}
}

func (s *Server) companionLibraryRequest(w http.ResponseWriter, r *http.Request, session browsergrant.Session) {
	if r.URL.RawPath != "" || path.Clean(r.URL.Path) != r.URL.Path {
		writeError(w, http.StatusNotFound, "unknown_resource", "resource is unavailable to this grant")
		return
	}
	lib := s.companionLibrary(session.Access.LibraryKey)
	if lib.server == nil {
		writeError(w, http.StatusNotFound, "unknown_library", "the approved library is not open")
		return
	}
	if r.Method == http.MethodGet {
		switch r.URL.Path {
		case "/v1/libraries":
			s.collectionRead(func(w http.ResponseWriter, r *http.Request) {
				s.writeLibraries(w, r, []openedLibrary{lib})
			})(w, r)
			return
		case "/v1/operations":
			lib.server.companionCatalog(w, session.Access)
			return
		}
	}
	resource, ok := strings.CutPrefix(r.URL.Path, lib.URL+"/")
	if !ok {
		writeError(w, http.StatusNotFound, "unknown_resource", "resource is unavailable to this grant")
		return
	}
	if session.Access.AllowEdits && r.Method == http.MethodGet && resource == "system/check" &&
		r.URL.RawQuery == "checks="+systemcheck.EngineDesktop {
		lib.server.companionDesktopStatus(w, r)
		return
	}
	if session.Access.AllowEdits && r.Method == http.MethodGet && resource == "jobs/active-writes" {
		lib.server.activeLibraryWrites(w, r)
		return
	}
	request := r.Clone(r.Context())
	request.URL.Path = "/v1/" + resource
	_, pattern := lib.server.mux.Handler(request)
	if pattern == "GET /v1/system/browse" {
		lib.server.browseInterchange(w, request)
		return
	}
	switch pattern {
	case "GET /v1/tracks", "GET /v1/playlists", "GET /v1/tracks/overviews", "GET /v1/tracks/revision",
		"GET /v1/tracks/{id}", "GET /v1/tracks/{id}/audio", "GET /v1/tracks/{id}/artwork",
		"GET /v1/tracks/{id}/beatgrid", "GET /v1/tracks/{id}/performance", "GET /v1/tracks/{id}/waveform",
		"POST /v1/tracks/{id}/pcm", "GET /v1/pcm/{generation}", "GET /v1/pcm/{generation}/windows", "DELETE /v1/pcm/{generation}",
		"GET /v1/jobs/{id}", "POST /v1/jobs/{id}/cancel", "GET /v1/jobs/{id}/events", "POST /v1/operations/{operation}":
		lib.server.mux.ServeHTTP(libraryResponse{ResponseWriter: w, prefix: lib.URL}, request)
	default:
		writeError(w, http.StatusNotFound, "unknown_resource", "resource is unavailable to this grant")
	}
}

func (s *Server) companionDesktopStatus(w http.ResponseWriter, r *http.Request) {
	report, err := s.checkSystem(r.Context(), []string{systemcheck.EngineDesktop})
	if err != nil || report == nil {
		writeError(w, http.StatusServiceUnavailable, "check_unavailable", "Could not check Engine DJ Desktop. Retry the request.")
		return
	}
	check, ok := report.Checks[systemcheck.EngineDesktop]
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "check_unavailable", "Could not check Engine DJ Desktop. Retry the request.")
		return
	}
	// The browser needs the write barrier state without native process identifiers.
	check.PIDs = []int{}
	filtered := *report
	filtered.Checks = map[string]systemcheck.Result{systemcheck.EngineDesktop: check}
	writeJSON(w, http.StatusOK, &filtered)
}

func (s *Server) companionCatalog(w http.ResponseWriter, access browsergrant.Access) {
	ops := make([]operation, 0)
	for _, op := range s.operations {
		if allowed, fields := companionOperation(op.Name, access); allowed {
			if fields != nil {
				params := make(map[string]string, len(fields))
				for _, field := range fields {
					params[field] = op.Parameters[field]
				}
				op.Parameters = params
				op.HistoryParameters = nil
			}
			ops = append(ops, op)
		}
	}
	sort.Slice(ops, func(i, j int) bool { return ops[i].Name < ops[j].Name })
	writeJSON(w, http.StatusOK, ops)
}

func companionOperation(name string, access browsergrant.Access) (bool, []string) {
	switch name {
	case "track.list", "playlist.list", "playlist.tree":
		return true, nil
	case "playlist.inspect":
		return true, []string{"ids"}
	case "smartlist.get":
		return true, []string{"uuid", "time_zone"}
	case "smartlist.tracks":
		return true, []string{"uuid"}
	case "track.update":
		return access.AllowEdits, []string{"identifier", "rating_stars", "expected_revision"}
	case "library.undo":
		return access.AllowEdits, []string{"id", "plan_token", "dry_run"}
	case "playlist.create":
		return access.AllowFetch, []string{"name", "parent"}
	case "mix.candidates":
		return access.AllowFetch, companionMixLookup
	case "mix.inspect":
		return access.AllowFetch, slices.Concat(companionMixLookup, []string{"with_plan", "selection_token", "candidate_url"})
	case "mix.fetch":
		return access.AllowFetch, slices.Concat(companionMixLookup, []string{
			"selection_token", "candidate_url", "plan_token", "tracks", "owned", "import", "to_playlist", "analyze", "bpm_range",
		})
	default:
		return false, nil
	}
}

var companionMixLookup = []string{"query", "extractor", "llm_provider", "llm_model", "sources", "no_cache", "skip_verify", "skip_metadata"}

func (s *Server) validateCompanionOperation(name string, fields []string, raw json.RawMessage, sessionID string) (int, string) {
	var params map[string]json.RawMessage
	if err := json.Unmarshal(raw, &params); err != nil || params == nil {
		return http.StatusBadRequest, "provide a JSON object"
	}
	for field, value := range params {
		// The web app states that it installs nothing; no other value is in scope.
		if field == "auto_install" && strings.HasPrefix(name, "mix.") && string(value) == "false" {
			continue
		}
		if !slices.Contains(fields, field) {
			return http.StatusBadRequest, "parameter is unavailable to this grant: " + field
		}
	}
	switch name {
	case "playlist.inspect", "smartlist.get", "smartlist.tracks", "mix.candidates", "mix.inspect", "mix.fetch":
		return 0, ""
	case "playlist.create":
		if parent, ok := params["parent"]; ok && string(parent) != `""` {
			return http.StatusBadRequest, "create the playlist at the top level"
		}
		return 0, ""
	case "track.update":
		var identifier string
		if err := json.Unmarshal(params["identifier"], &identifier); err != nil {
			return http.StatusBadRequest, "provide a numeric track identifier"
		}
		id, err := strconv.ParseUint(identifier, 10, 63)
		if err != nil || id == 0 {
			return http.StatusBadRequest, "provide a numeric track identifier"
		}
		return 0, ""
	}
	var undo undoParams
	if err := json.Unmarshal(raw, &undo); err != nil || undo.ID == "" || (!undo.DryRun && undo.PlanToken == "") {
		return http.StatusBadRequest, "name a change and review its undo before applying"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, job := range s.jobs {
		if job.companionSession == sessionID && job.view.HistoryID == undo.ID && companionUndoable(job.view) {
			return 0, ""
		}
	}
	return http.StatusNotFound, "change is unavailable to this grant"
}

// companionUndoable reports whether a session may undo its own finished job. A
// fetch that stopped part way still recorded what it changed. Undoing its own undo
// is Redo, and every such undo was already held to the session's own changes.
func companionUndoable(job Job) bool {
	switch job.Operation {
	case "track.update", "library.undo":
		return job.State == "succeeded"
	case "mix.fetch", "playlist.create":
		return terminal(job.State)
	}
	return false
}
