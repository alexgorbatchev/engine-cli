package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/artwork"
	"github.com/alexgorbatchev/engine-cli/internal/discovery"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/identity"
	"github.com/alexgorbatchev/engine-cli/internal/libraryops"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/state"
	enginesync "github.com/alexgorbatchev/engine-cli/internal/sync"
	"github.com/alexgorbatchev/engine-cli/internal/systemcheck"
	"github.com/alexgorbatchev/engine-cli/internal/transfer"
	"github.com/alexgorbatchev/engine-cli/internal/verify"
)

func (s *Server) libraryOperations() []operation {
	return []operation{
		fixtureCaptureOperation(),
		define("library.create", true, []string{"path"}, func(ctx context.Context, p createLibraryParams) (any, error) { return createLibrary(ctx, p) }),
		define("library.register", true, nil, func(ctx context.Context, p registerParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				if err := history.Preserve(ctx, identity.Path(s.config.LibraryDir)); err != nil {
					return nil, err
				}
				return identity.Register(ctx, d, s.config.LibraryDir, p.NewCopy)
			})
		}),
		defineCollectionRead("library.entity.list", nil, func(ctx context.Context, _ emptyParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) { return identity.List(ctx, d, s.config.LibraryDir) })
		}),
		define("library.discover", false, nil, func(ctx context.Context, p discoverParams) (any, error) {
			r, err := discovery.Discover(ctx, p.Paths)
			if err != nil {
				return nil, err
			}
			for _, lib := range r.Libraries {
				if err = s.state.Remember(ctx, lib.Path); err != nil {
					return nil, err
				}
			}
			return r, nil
		}),
		defineCollectionRead("library.verify", nil, func(ctx context.Context, _ emptyParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) { return verify.VerifyLibrary(ctx, d, s.config.LibraryDir) })
		}),
		define("library.refresh", true, nil, func(ctx context.Context, p refreshParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				opts := enginesync.RefreshOptions{
					Identifiers:   p.Identifiers,
					Playlist:      p.Playlist,
					Policy:        p.Policy,
					ReplaceFields: p.ReplaceFields,
					Exclude:       p.Exclude,
					DryRun:        p.DryRun,
					PlanToken:     p.PlanToken,
				}
				if p.DryRun {
					return enginesync.PlanRefresh(ctx, d, s.config.LibraryDir, opts)
				}
				if p.PlanToken != "" || len(p.Identifiers) > 0 || p.Playlist != "" || p.Policy != "" || len(p.ReplaceFields) > 0 || len(p.Exclude) > 0 {
					return enginesync.ApplyRefresh(ctx, d, s.config.LibraryDir, opts)
				}
				return enginesync.SyncLibrary(ctx, d, s.config.LibraryDir)
			})
		}),
		define("library.sync", true, []string{"source", "destination", "scope"}, func(ctx context.Context, p transfer.Options) (any, error) {
			p.NoBackup = s.config.NoBackup
			p.CheckMutation = func(ctx context.Context) error {
				r, err := s.checkSystem(ctx, nil)
				if err != nil {
					return err
				}
				return systemcheck.AllowMutation(r)
			}
			startedAt := time.Now().UTC().Format(time.RFC3339Nano)
			report, err := transfer.Run(ctx, p)
			if !p.DryRun && s.state != nil {
				s.recordSyncRun(p, startedAt, report, err)
			}
			return report, err
		}),
		define("library.sync.recent", false, nil, func(ctx context.Context, p recentSyncParams) (any, error) {
			runs, err := s.state.ListSyncRuns(ctx, state.SyncRunFilter{
				Source:      p.Source,
				Destination: p.Destination,
				Limit:       p.Limit,
			})
			if err != nil {
				return nil, err
			}
			return recentSyncReport{Runs: runs}, nil
		}),
		define("library.prune", true, nil, func(ctx context.Context, p pruneParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				artDir := filepath.Join(s.config.LibraryDir, "Artwork")
				opts := artwork.PruneOptions{
					Exclude:   p.Exclude,
					DryRun:    p.DryRun,
					PlanToken: p.PlanToken,
				}
				if p.DryRun {
					return artwork.PlanPrune(ctx, d, artDir, opts)
				}
				if p.PlanToken != "" || len(p.Exclude) > 0 {
					return artwork.ApplyPrune(ctx, d, artDir, opts)
				}
				return artwork.PruneArtwork(ctx, d, artDir)
			})
		}),
	}
}

type discoverParams struct {
	Paths []string `json:"paths"`
}

type registerParams struct {
	NewCopy bool `json:"new_copy"`
}

type recentSyncParams struct {
	Source      string `json:"source"`
	Destination string `json:"destination"`
	Limit       int    `json:"limit"`
}

type refreshParams struct {
	Identifiers   []string                      `json:"identifiers"`
	Playlist      string                        `json:"playlist"`
	Policy        string                        `json:"policy"`
	ReplaceFields []string                      `json:"replace_fields"`
	Exclude       []enginesync.RefreshExclusion `json:"exclude"`
	DryRun        bool                          `json:"dry_run"`
	PlanToken     string                        `json:"plan_token"`
}

func (p refreshParams) operationPreview() bool { return p.DryRun }

type pruneParams struct {
	Exclude   []string `json:"exclude"`
	DryRun    bool     `json:"dry_run"`
	PlanToken string   `json:"plan_token"`
}

func (p pruneParams) operationPreview() bool { return p.DryRun }

type recentSyncReport struct {
	Runs []state.SyncRun `json:"runs"`
}

func (s *Server) recordSyncRun(p transfer.Options, startedAt string, report *transfer.Report, runErr error) {
	outcome := "succeeded"
	errCode := ""
	if runErr != nil {
		if errors.Is(runErr, context.Canceled) {
			outcome = "cancelled"
			errCode = "cancelled"
		} else {
			outcome = "failed"
			errCode = progress.ErrorCode(runErr)
		}
	}
	sourcePath := p.Source
	destPath := p.Destination
	if norm, err := transfer.Normalize(p); err == nil {
		sourcePath = norm.Source
		destPath = norm.Destination
	}
	var srcInst, dstInst string
	if ids, err := libraryops.DescribeAll(context.Background(), []string{sourcePath, destPath}); err == nil && len(ids) == 2 {
		srcInst = ids[0].Instance
		dstInst = ids[1].Instance
	}
	var rawSummary json.RawMessage
	var opID string
	if report != nil {
		opID = report.OperationID
		if encoded, err := json.Marshal(report.Summary); err == nil {
			rawSummary = encoded
		}
	}
	var idBytes [12]byte
	_, _ = rand.Read(idBytes[:])
	_ = s.state.RecordSyncRun(context.Background(), state.SyncRun{
		ID:                  hex.EncodeToString(idBytes[:]),
		SourcePath:          sourcePath,
		SourceInstance:      srcInst,
		DestinationPath:     destPath,
		DestinationInstance: dstInst,
		CreatedAt:           startedAt,
		CompletedAt:         time.Now().UTC().Format(time.RFC3339Nano),
		Outcome:             outcome,
		ErrorCode:           errCode,
		OperationID:         opID,
		Mirror:              p.Mirror,
		ScopeRoot:           p.Scope.Root,
		Summary:             rawSummary,
	})
}
