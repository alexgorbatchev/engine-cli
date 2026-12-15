package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/acquisition"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/staging"
	"github.com/alexgorbatchev/engine-cli/internal/track"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

const (
	upgradePlanLifetime = 30 * time.Minute
	maxUpgradePlans     = 32 // Each entry owns a complete replacement audio file.
)

// A server owns only its library's plans. The token carries no source paths.
type upgradePlans struct {
	mu      sync.Mutex
	entries map[string]upgradePlanEntry
	closed  bool
}

type upgradePlanEntry struct {
	replacement *track.PreparedUpgrade
	expiration  *time.Timer
}

func (p *upgradePlans) put(prepared *track.PreparedUpgrade) (string, error) {
	token := rand.Text()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return "", context.Canceled
	}
	if len(p.entries) >= maxUpgradePlans {
		return "", &progress.Error{Code: "upgrade_review_limit", Cause: errors.New("too many prepared replacements; apply one or wait for a review to expire")}
	}
	if p.entries == nil {
		p.entries = make(map[string]upgradePlanEntry)
	}
	p.entries[token] = upgradePlanEntry{replacement: prepared, expiration: time.AfterFunc(upgradePlanLifetime, func() {
		if expired := p.take(token, ""); expired != nil {
			expired.Close()
		}
	})}
	return token, nil
}

func (p *upgradePlans) open(token string) (*os.File, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry, ok := p.entries[token]
	if !ok || entry.replacement == nil {
		return nil, os.ErrNotExist
	}
	return entry.replacement.OpenAudio()
}

func (p *upgradePlans) take(token, identifier string) *track.PreparedUpgrade {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry, ok := p.entries[token]
	if !ok || identifier != "" && identifier != strconv.FormatInt(entry.replacement.TrackID, 10) {
		return nil
	}
	delete(p.entries, token)
	entry.expiration.Stop()
	return entry.replacement
}

func (p *upgradePlans) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	for _, entry := range p.entries {
		entry.expiration.Stop()
		entry.replacement.Close()
	}
	clear(p.entries)
}

type upgradePlanResult struct {
	PlanToken    string                `json:"plan_token"`
	TrackID      int64                 `json:"track_id"`
	FileType     string                `json:"file_type"`
	TargetName   string                `json:"target_name"`
	UndoCoverage undocoverage.Coverage `json:"undo_coverage"`
	track.UpgradeComparison
}

func (s *Server) upgradeOperation() operation {
	return define("track.upgrade", true, []string{"identifier"}, s.runUpgrade)
}

func (s *Server) runUpgrade(ctx context.Context, p upgradeParams) (any, error) {
	if p.PlanToken != "" {
		return s.applyUpgradePlan(ctx, p)
	}
	options := p.acquisitionOptions()
	if p.SelectionToken != "" || p.CandidateURL != "" {
		if err := s.acquisitionService().ValidateSelection(ctx, p.SelectionToken, "track", acquisition.TrackRequest{Query: p.Query, Options: options}, p.CandidateURL); err != nil {
			return nil, err
		}
		options.CandidateURL = p.CandidateURL
	}
	opts := track.UpgradeOptions{Query: p.Query, KeepTiming: p.KeepTiming, ClearTiming: p.ClearTiming, Acquisition: options, Runner: s.config.ToolRunner, Tools: s.toolClient(), KnownMedia: s.knownMedia}
	if p.DryRun {
		if p.StagingID != "" {
			store := staging.New(s.config.LibraryDir)
			opts.StagedAudio = func(ctx context.Context) (*os.File, error) { return store.Open(ctx, p.StagingID, false) }
		}
		return s.withDatabase(ctx, true, func(database *sql.DB) (any, error) {
			prepared, err := track.PrepareUpgrade(ctx, database, s.config.LibraryDir, p.Identifier, opts)
			if err != nil {
				return upgradeOutcome(nil, err)
			}
			if err := ctx.Err(); err != nil {
				prepared.Close()
				return nil, err
			}
			token, err := s.upgrades.put(prepared)
			if err != nil {
				prepared.Close()
				return nil, err
			}
			return upgradePlanResult{
				PlanToken: token, TrackID: prepared.TrackID, FileType: prepared.FileType, TargetName: prepared.TargetName,
				UndoCoverage:      prepared.UndoCoverage(),
				UpgradeComparison: prepared.Comparison,
			}, nil
		})
	}
	return s.database(ctx, func(database *sql.DB) (any, error) {
		runCtx := ctx
		if p.ClearTiming {
			runCtx = progress.Range(ctx, 0, 50)
		}
		result, err := track.UpgradeTrack(runCtx, database, s.config.LibraryDir, p.Identifier, opts)
		if err != nil {
			return upgradeOutcome(result, err)
		}
		if p.ClearTiming {
			analyzed, analysisErr := s.analyzeImports(ctx, database, []int64{result.Track.ID}, "")
			if outcome, ok := analyzed[result.Track.ID]; ok {
				result.Analysis = &outcome
			}
			if analysisErr != nil {
				return upgradeOutcome(result, analysisErr)
			}
		}
		return upgradeOutcome(result, nil)
	})
}

func (s *Server) applyUpgradePlan(ctx context.Context, p upgradeParams) (any, error) {
	return s.database(ctx, func(database *sql.DB) (any, error) {
		prepared := s.upgrades.take(p.PlanToken, p.Identifier)
		if prepared == nil {
			return nil, &progress.Error{Code: "upgrade_plan_stale", Cause: fmt.Errorf("prepared upgrade is unavailable for this track")}
		}
		defer prepared.Close()
		applyCtx := ctx
		if p.ClearTiming {
			applyCtx = progress.Range(ctx, 0, 50)
		}
		result, err := prepared.Apply(applyCtx, database, p.KeepTiming, p.ClearTiming)
		if err != nil {
			return upgradeOutcome(result, err)
		}
		if p.ClearTiming {
			analyzed, analysisErr := s.analyzeImports(ctx, database, []int64{result.Track.ID}, "")
			if outcome, ok := analyzed[result.Track.ID]; ok {
				result.Analysis = &outcome
			}
			if analysisErr != nil {
				return upgradeOutcome(result, analysisErr)
			}
		}
		return upgradeOutcome(result, nil)
	})
}

func (s *Server) upgradeAudio(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Sec-Fetch-Dest") == "audio" && r.Header.Get("Sec-Fetch-Site") != "same-origin" && r.Header.Get("Origin") == "" {
		writeError(w, http.StatusForbidden, "origin_required", "Audio previews require an allowed browser origin.")
		return
	}
	f, err := s.upgrades.open(r.PathValue("token"))
	if err != nil {
		writeError(w, http.StatusNotFound, "upgrade_preview_unavailable", "This prepared replacement audio is unavailable.")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		writeError(w, http.StatusNotFound, "upgrade_preview_unavailable", "This prepared replacement audio is unavailable.")
		return
	}
	ext := strings.ToLower(filepath.Ext(info.Name()))
	typ := mime.TypeByExtension(ext)
	if ext == ".m4a" {
		typ = "audio/mp4"
	}
	if !strings.HasPrefix(typ, "audio/") {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media", "This file type is not available for preview.")
		return
	}
	w.Header().Set("Content-Type", typ)
	w.Header().Set("Cache-Control", audioCacheControl)
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
}

func (s *Server) createUpgradePCM(w http.ResponseWriter, r *http.Request) {
	s.createPCM(w, r, func(w http.ResponseWriter, r *http.Request) *os.File {
		file, err := s.upgrades.open(r.PathValue("token"))
		if err != nil {
			writeError(w, http.StatusNotFound, "upgrade_preview_unavailable", "This prepared replacement audio is unavailable.")
			return nil
		}
		return file
	})
}

func upgradeOutcome(result *track.UpgradeResult, err error) (any, error) {
	// A refusal that compared both files reports the comparison with the failed job.
	if refusal, ok := errors.AsType[*track.UpgradeRefusal](err); ok {
		return refusal, err
	}
	if err != nil {
		return nil, err
	}
	return newUpgradedTrack(result), nil
}
