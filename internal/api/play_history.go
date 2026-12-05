package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/details"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/playhistory"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

type sessionParams struct {
	Session int64 `json:"session"`
}

func (p sessionParams) validate() error {
	return playhistory.ImportOptions{Session: p.Session}.Validate()
}

type importSessionParams playhistory.ImportOptions

func (p importSessionParams) validate() error { return playhistory.ImportOptions(p).Validate() }

func (p importSessionParams) operationPreview() bool { return p.DryRun }

// playHistory reads the plays every track record reports; nil when the library has no readable history.
func (s *Server) playHistory(ctx context.Context, library db.Querier) (details.History, error) {
	return playhistory.TrackCounts(ctx, s.config.LibraryDir, library)
}

func (s *Server) sessionOperations() []operation {
	before := func(ctx context.Context, p importSessionParams, _ *boundOperation) error {
		if p.DryRun {
			return nil
		}
		_, err := s.database(ctx, func(d *sql.DB) (any, error) {
			return nil, playhistory.CheckImport(ctx, s.config.LibraryDir, d, playhistory.ImportOptions(p))
		})
		return err
	}
	return []operation{
		defineCollectionRead("session.list", nil, func(ctx context.Context, _ emptyParams) (any, error) {
			return operationResult(playhistory.List(ctx, s.config.LibraryDir))
		}),
		defineCollectionRead("session.inspect", []string{"session"}, func(ctx context.Context, p sessionParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				return operationResult(playhistory.Inspect(ctx, s.config.LibraryDir, d, p.Session))
			})
		}),
		defineChecked("session.import", "collection", []string{"session"}, before, func(ctx context.Context, p importSessionParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				if p.DryRun {
					return operationResult(playhistory.PreviewImport(ctx, s.config.LibraryDir, d, playhistory.ImportOptions(p)))
				}
				return operationResult(playhistory.ApplyImport(ctx, s.config.LibraryDir, d, playhistory.ImportOptions(p)))
			})
		}),
	}
}

// operationResult keeps a failed read from reaching callers as a typed nil pointer.
func operationResult[T any](value *T, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	return value, nil
}

// openLibrary opens m.db read-only for a history route, reporting a missing library as Engine's other reads do.
func (s *Server) openLibrary() (*sql.DB, error) {
	path := filepath.Join(s.config.LibraryDir, "Database2", "m.db")
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, &collectionReadError{http.StatusNotFound, "library_not_found", "The library database is missing. Check the configured library folder."}
		}
		return nil, &collectionReadError{http.StatusServiceUnavailable, "library_unavailable", "Could not open the library. Check the configured library folder."}
	}
	library, err := db.Open(path, true)
	if err != nil {
		return nil, &collectionReadError{http.StatusServiceUnavailable, "library_unavailable", "Could not open the library. Check the configured library folder."}
	}
	return library, nil
}

func (s *Server) playedSessions(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	var trackID int64
	if query.Has("track") {
		id, err := strconv.ParseInt(query.Get("track"), 10, 64)
		if err != nil || id <= 0 {
			writeError(w, http.StatusBadRequest, "invalid_track", "Use a positive numeric track ID.")
			return
		}
		trackID = id
	}
	result, err := history.ReadSmartlistSafe(r.Context(), s.config.LibraryDir, func(ctx context.Context) (*playhistory.Sessions, error) {
		library, err := s.openLibrary()
		if err != nil {
			return nil, err
		}
		defer library.Close()
		if trackID > 0 {
			return playhistory.SearchTrack(ctx, s.config.LibraryDir, query.Get("q"), library, trackID)
		}
		return playhistory.Search(ctx, s.config.LibraryDir, query.Get("q"))
	})
	if err != nil {
		writeHistoryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) playedSession(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid_session", "Use a positive numeric session ID.")
		return
	}
	result, err := history.ReadSmartlistSafe(r.Context(), s.config.LibraryDir, func(ctx context.Context) (*playhistory.SessionDetails, error) {
		library, err := s.openLibrary()
		if err != nil {
			return nil, err
		}
		defer library.Close()
		return playhistory.Inspect(ctx, s.config.LibraryDir, library, id)
	})
	if err != nil {
		writeHistoryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func writeHistoryError(w http.ResponseWriter, err error) {
	if progress.ErrorCode(err) == "smartlist_repair_pending" {
		writeCollectionReadError(w, err)
		return
	}
	var readErr *collectionReadError
	if errors.As(err, &readErr) {
		writeCollectionReadError(w, err)
		return
	}
	var coded *progress.Error
	errors.As(err, &coded)
	switch {
	case coded != nil && coded.Code == "session_not_found":
		writeError(w, http.StatusNotFound, coded.Code, "This played session is no longer in the history.")
	case coded != nil && coded.Code == "play_history_unavailable":
		writeError(w, http.StatusNotFound, coded.Code, "This library has no play history yet.")
	case coded != nil && coded.Code == "play_history_unreadable":
		writeError(w, http.StatusServiceUnavailable, coded.Code, "Could not read the library's play history.")
	default:
		writeError(w, http.StatusServiceUnavailable, "library_unavailable", "Could not read the library.")
	}
}

func (p importSessionParams) operationCollectionRead() bool { return p.DryRun }
