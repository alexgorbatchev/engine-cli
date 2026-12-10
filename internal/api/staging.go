package api

import (
	"context"
	"database/sql"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/duplicate"
	"github.com/alexgorbatchev/engine-cli/internal/staging"
)

type stagedIDParams struct {
	ID string `json:"id"`
}
type stagedIDsParams struct {
	IDs []string `json:"ids"`
}
type stagedImportParams struct {
	IDs        []string `json:"ids"`
	ToPlaylist string   `json:"to_playlist"`
	importAnalysis
}

func (p stagedImportParams) validate() error { return p.importAnalysis.validate() }

func (s *Server) stagingOperations() []operation {
	store := staging.New(s.config.LibraryDir)
	return []operation{
		define("staging.list", false, nil, func(ctx context.Context, _ emptyParams) (any, error) {
			items, err := store.Acquired(ctx)
			if err != nil {
				return nil, err
			}
			s.enrichStagingItems(ctx, store, items)
			return items, nil
		}),
		define("staging.inspect", false, []string{"id"}, func(ctx context.Context, p stagedIDParams) (any, error) {
			item, err := store.Inspect(ctx, p.ID)
			if err != nil {
				return nil, err
			}
			single := []staging.Item{*item}
			s.enrichStagingItems(ctx, store, single)
			*item = single[0]
			if len(item.Items) > 0 {
				s.enrichStagingItems(ctx, store, item.Items)
			}
			return item, nil
		}),
		defineCollectionRead("staging.duplicates", []string{"id"}, func(ctx context.Context, p stagedIDParams) (any, error) {
			item, err := store.Inspect(ctx, p.ID)
			if err != nil {
				return nil, err
			}
			return s.database(ctx, func(d *sql.DB) (any, error) {
				return duplicate.Candidates(ctx, d, duplicate.Track{Title: item.Title, Artist: item.Artist}, "metadata")
			})
		}),
		defineEffect("staging.rm", "staging", []string{"ids"}, func(ctx context.Context, p stagedIDsParams) (any, error) {
			ids, err := store.Remove(ctx, p.IDs)
			return map[string]any{"removed": ids}, err
		}),
		define("staging.import", true, []string{"ids"}, func(ctx context.Context, p stagedImportParams) (any, error) {
			return s.importStagedTracks(ctx, store, staging.ImportOptions{IDs: p.IDs, ToPlaylist: p.ToPlaylist}, p.importAnalysis)
		}),
	}
}

func (s *Server) importStagedTracks(ctx context.Context, store *staging.Store, opts staging.ImportOptions, analysis importAnalysis) (any, error) {
	return s.database(ctx, func(d *sql.DB) (any, error) {
		report, err := store.Import(analysis.importProgress(ctx), d, opts)
		if err != nil || !analysis.Analyze {
			return report, err
		}
		ids := make([]int64, len(report.Imported))
		for i, imported := range report.Imported {
			ids[i] = imported.TrackID
		}
		analyzed, analysisErr := s.analyzeImports(ctx, d, ids, analysis.BPMRange)
		for i := range report.Imported {
			if outcome, ok := analyzed[report.Imported[i].TrackID]; ok {
				report.Imported[i].Analysis = &outcome
			}
		}
		// Imports stay committed when analysis stops early, so report them with the error.
		return report, analysisErr
	})
}

func (s *Server) stagedList(w http.ResponseWriter, r *http.Request) {
	store := staging.New(s.config.LibraryDir)
	items, err := store.Acquired(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "staging_unavailable", err.Error())
		return
	}
	s.enrichStagingItems(r.Context(), store, items)
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) enrichStagingItems(ctx context.Context, store *staging.Store, items []staging.Item) {
	if len(items) == 0 {
		return
	}
	var matcher *duplicate.StagedMatcher
	_, _ = s.database(ctx, func(d *sql.DB) (any, error) {
		m, err := duplicate.NewStagedMatcher(ctx, d, s.config.LibraryDir)
		if err == nil {
			matcher = m
		}
		return nil, nil
	})
	for i := range items {
		item := &items[i]
		if item.Kind == "mix" || item.Status != "ready" || item.AudioPath == "" {
			continue
		}
		if item.ArtworkPath != "" {
			item.HasArtwork = true
		}
		fullPath, err := store.Resolve(ctx, item.ID)
		if err != nil {
			continue
		}
		if item.Duration == 0 || item.Format == "" || item.Bitrate == 0 || item.FileSize == 0 {
			item.ApplyMedia(staging.ProbeMedia(ctx, fullPath, s.config.ToolRunner), false)
		}
		if matcher != nil {
			item.Matches = matcher.Match(ctx, fullPath, item.ContentHash, item.FileSize, item.Artist, item.Title, item.Duration)
		}
	}
}

func (s *Server) stagedMedia(artwork bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		release, ok := s.beginCollectionRead(w, r.Context())
		if !ok {
			return
		}
		defer release()
		if r.Header.Get("Sec-Fetch-Dest") == "audio" && r.Header.Get("Sec-Fetch-Site") != "same-origin" && r.Header.Get("Origin") == "" {
			writeError(w, http.StatusForbidden, "origin_required", "Audio previews require an allowed browser origin.")
			return
		}
		f, err := staging.New(s.config.LibraryDir).Open(r.Context(), r.PathValue("id"), artwork)
		if err != nil {
			writeError(w, http.StatusNotFound, "staged_media_unavailable", "This staged media is unavailable.")
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			writeError(w, http.StatusNotFound, "staged_media_unavailable", "This staged media is unavailable.")
			return
		}
		typ := mime.TypeByExtension(strings.ToLower(filepath.Ext(info.Name())))
		if strings.EqualFold(filepath.Ext(info.Name()), ".m4a") {
			typ = "audio/mp4"
		}
		prefix := "audio/"
		if artwork {
			prefix = "image/"
		}
		if !strings.HasPrefix(typ, prefix) {
			writeError(w, http.StatusUnsupportedMediaType, "unsupported_media", "This file type is not available for preview.")
			return
		}
		w.Header().Set("Content-Type", typ)
		if artwork {
			data, err := io.ReadAll(f)
			if err != nil {
				writeError(w, http.StatusServiceUnavailable, "staged_media_unavailable", "This staged media is unavailable.")
				return
			}
			serveArtworkContent(w, r, data)
			return
		}
		w.Header().Set("Cache-Control", audioCacheControl)
		release()
		http.ServeContent(w, r, info.Name(), info.ModTime(), f)
	}
}
