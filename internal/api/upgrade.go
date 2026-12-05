package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/acquisition"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/staging"
	"github.com/alexgorbatchev/engine-cli/internal/track"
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
	PlanToken  string `json:"plan_token"`
	TrackID    int64  `json:"track_id"`
	FileType   string `json:"file_type"`
	TargetName string `json:"target_name"`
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
				UpgradeComparison: prepared.Comparison,
			}, nil
		})
	}
	return s.database(ctx, func(database *sql.DB) (any, error) {
		return upgradeOutcome(track.UpgradeTrack(ctx, database, s.config.LibraryDir, p.Identifier, opts))
	})
}

func (s *Server) applyUpgradePlan(ctx context.Context, p upgradeParams) (any, error) {
	return s.database(ctx, func(database *sql.DB) (any, error) {
		prepared := s.upgrades.take(p.PlanToken, p.Identifier)
		if prepared == nil {
			return nil, &progress.Error{Code: "upgrade_plan_stale", Cause: fmt.Errorf("prepared upgrade is unavailable for this track")}
		}
		defer prepared.Close()
		return upgradeOutcome(prepared.Apply(ctx, database, p.KeepTiming, p.ClearTiming))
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
