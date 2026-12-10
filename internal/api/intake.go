package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/duplicate"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/intake"
	"github.com/alexgorbatchev/engine-cli/internal/intakecontrol"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/staging"
	"github.com/alexgorbatchev/engine-cli/internal/systemcheck"
)

type IntakeViewItem struct {
	intake.Item
	Matches []duplicate.CollectionMatch `json:"matches,omitempty"`
}

type IntakeView struct {
	Items             []IntakeViewItem    `json:"items"`
	Control           intakecontrol.State `json:"control"`
	WorkerErrorCode   string              `json:"worker_error_code,omitempty"`
	RecoveryErrorCode string              `json:"recovery_error_code,omitempty"`
}

type intakePaths struct {
	Paths []string `json:"paths"`
}

type intakeID struct {
	ID        int64   `json:"id,omitempty"`
	IDs       []int64 `json:"ids,omitempty"`
	RePrepare bool    `json:"reprepare,omitempty"`
}

func (p intakeID) resolveIDs() ([]int64, error) {
	if len(p.IDs) > 0 && p.ID != 0 {
		return nil, fmt.Errorf("choose either id or ids")
	}
	if len(p.IDs) > 0 {
		return p.IDs, nil
	}
	if p.ID <= 0 {
		return nil, fmt.Errorf("id or ids is required")
	}
	return []int64{p.ID}, nil
}

type intakeImport struct {
	ID          int64                        `json:"id,omitempty"`
	IDs         []int64                      `json:"ids,omitempty"`
	Items       []intake.MixedImportItemSpec `json:"items,omitempty"`
	ToPlaylist  string                       `json:"to_playlist"`
	NewPlaylist string                       `json:"new_playlist,omitempty"`
	PlanToken   string                       `json:"plan_token"`
}

type intakeApply struct {
	intakeImport
	importAnalysis
}

func (p intakeImport) validate() error {
	modes := 0
	if p.ID != 0 {
		modes++
	}
	if p.IDs != nil {
		modes++
	}
	if p.Items != nil {
		modes++
	}
	if modes == 0 {
		return fmt.Errorf("id, ids, or items is required")
	}
	if modes > 1 {
		return fmt.Errorf("choose only one of id, ids, or items")
	}
	if p.Items != nil {
		return p.mixedOptions().Validate()
	}
	if p.IDs != nil {
		return p.batchOptions().Validate()
	}
	if p.ID <= 0 {
		return fmt.Errorf("id or ids is required")
	}
	if p.NewPlaylist != "" {
		return fmt.Errorf("use ids to create a destination playlist")
	}
	return nil
}

func (intakeImport) operationLimits() map[string]int {
	return itemLimits(intake.MaxImportItems, "ids", "items")
}

func (p intakeImport) batchOptions() intake.BatchImportOptions {
	return intake.BatchImportOptions{
		ImportOptions: intake.ImportOptions{ToPlaylist: p.ToPlaylist, PlanToken: p.PlanToken},
		IDs:           p.IDs, NewPlaylist: p.NewPlaylist,
	}
}

func (p intakeImport) mixedOptions() intake.MixedBatchOptions {
	return intake.MixedBatchOptions{
		Items:       p.Items,
		ToPlaylist:  p.ToPlaylist,
		NewPlaylist: p.NewPlaylist,
		PlanToken:   p.PlanToken,
	}
}

func (p intakeApply) validate() error {
	if err := p.intakeImport.validate(); err != nil {
		return err
	}
	return p.importAnalysis.validate()
}

func (s *Server) intakeOperations() []operation {
	ops := []operation{
		define("intake.list", false, nil, func(ctx context.Context, _ emptyParams) (any, error) {
			return s.intakeView(ctx)
		}),
		defineEffect("intake.process", "system", nil, func(ctx context.Context, _ emptyParams) (any, error) {
			service, err := s.intake.open(s.config.LibraryDir, true)
			if err != nil {
				return nil, err
			}
			if err := service.Process(ctx); err != nil {
				return nil, err
			}
			return s.intakeView(ctx)
		}),
		defineEffect("intake.enqueue", "system", []string{"paths"}, func(ctx context.Context, p intakePaths) (any, error) {
			service, err := s.intake.open(s.config.LibraryDir, true)
			if err != nil {
				return nil, err
			}
			var items []intake.Item
			err = service.Use(ctx, func(q *intake.Store) error {
				for _, path := range p.Paths {
					item, err := q.Enqueue(ctx, path)
					if err != nil {
						return err
					}
					items = append(items, *item)
				}
				return nil
			})
			service.Wake() // Earlier items remain durable even if a later source refused.
			return items, err
		}),
		defineEffect("intake.cancel", "system", nil, func(ctx context.Context, p intakeID) (any, error) {
			return s.intakeItems(ctx, p, false)
		}),
		defineEffect("intake.retry", "system", nil, func(ctx context.Context, p intakeID) (any, error) {
			return s.intakeItems(ctx, p, true)
		}),
		defineEffect("intake.pause", "system", nil, func(ctx context.Context, _ emptyParams) (any, error) {
			return s.intakeControl(ctx, false)
		}),
		defineEffect("intake.resume", "system", nil, func(ctx context.Context, _ emptyParams) (any, error) {
			return s.intakeControl(ctx, true)
		}),
		define("intake.import.review", false, nil, func(ctx context.Context, p intakeImport) (any, error) {
			return s.intakeImport(ctx, p, false)
		}),
		define("intake.import", true, []string{"plan_token"}, func(ctx context.Context, p intakeApply) (any, error) {
			result, err := s.intakeImport(ctx, p.intakeImport, true)
			if err != nil || !p.Analyze {
				return result, err
			}
			var receipts []*intake.ImportReceipt
			var mixedItems []*staging.MixedImported
			switch receipt := result.(type) {
			case *intake.ImportReceipt:
				receipts = []*intake.ImportReceipt{receipt}
			case *intake.BatchImportReceipt:
				for i := range receipt.Items {
					receipts = append(receipts, &receipt.Items[i])
				}
			case *staging.MixedImportResult:
				for i := range receipt.Imported {
					mixedItems = append(mixedItems, &receipt.Imported[i])
				}
			}
			if len(receipts) == 0 && len(mixedItems) == 0 {
				return result, nil
			}
			progress.Stage(ctx, "analyze", 50)
			_, analysisErr := s.database(ctx, func(d *sql.DB) (any, error) {
				trackIDs := make([]int64, 0, len(receipts)+len(mixedItems))
				for _, receipt := range receipts {
					trackIDs = append(trackIDs, receipt.TrackID)
				}
				for _, imp := range mixedItems {
					trackIDs = append(trackIDs, imp.TrackID)
				}
				analyzed, err := s.analyzeImports(ctx, d, trackIDs, p.BPMRange)
				for _, receipt := range receipts {
					if outcome, ok := analyzed[receipt.TrackID]; ok {
						receipt.Analysis = &outcome
					}
				}
				for _, imp := range mixedItems {
					if outcome, ok := analyzed[imp.TrackID]; ok {
						imp.Analysis = &outcome
					}
				}
				return nil, err
			})
			return result, stopAfterHistory(ctx, analysisErr)
		}),
	}
	return append(ops, s.intakeWatchOperations()...)
}

type stoppedAnalysisKey struct{}

// stopAfterHistory fails the job with an analysis that stopped after its incoming import committed, once History has
// recorded the import. Receipt reconciliation accepts only completed History, and the import did complete.
func stopAfterHistory(ctx context.Context, err error) error {
	stopped, ok := ctx.Value(stoppedAnalysisKey{}).(*error)
	if !ok || err == nil {
		return err
	}
	// These codes stay apart from a failed History's, so clients know that this import was recorded.
	code := "analysis_failed"
	var desktop *systemcheck.Error
	switch {
	case ctx.Err() != nil:
		code = "cancelled"
	case errors.As(err, &desktop):
		code = desktop.Code
	}
	*stopped = &progress.Error{Code: code, Cause: err}
	return nil
}

// intakeList serves polling clients without spending a slot in the bounded job
// store, where each poll would evict an older job's retained result.
func (s *Server) intakeList(w http.ResponseWriter, r *http.Request) {
	view, err := s.intakeView(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, progress.ErrorCode(err), "The incoming queue could not be read.")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) intakeView(ctx context.Context) (*IntakeView, error) {
	view := &IntakeView{Items: []IntakeViewItem{}}
	service, err := s.intake.open(s.config.LibraryDir, false)
	if err != nil {
		// Browsing remains available after a committed replacement even when
		// its queue needs recovery. Only catalog codes cross the wire.
		view.RecoveryErrorCode = progress.ErrorCode(err)
		return view, nil
	}
	if service == nil {
		return view, nil
	}
	if err := service.Ready(ctx); err != nil {
		return nil, err
	}
	var rawItems []intake.Item
	err = service.Use(ctx, func(q *intake.Store) error {
		var err error
		rawItems, err = q.List(ctx)
		if err == nil {
			view.Control, err = q.Control(ctx)
		}
		return err
	})
	view.WorkerErrorCode = service.ErrorCode()
	if err == nil && len(rawItems) > 0 {
		view.Items = make([]IntakeViewItem, len(rawItems))
		for i, raw := range rawItems {
			view.Items[i] = IntakeViewItem{Item: raw}
		}
		s.enrichIntakeItems(ctx, view.Items)
	}
	return view, err
}

func (s *Server) enrichIntakeItems(ctx context.Context, items []IntakeViewItem) {
	store := staging.New(s.config.LibraryDir)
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
		if item.SourceModified > 0 {
			item.ArrivedAt = time.Unix(0, item.SourceModified).UTC().Format(time.RFC3339)
		}
		item.Format = strings.TrimPrefix(strings.ToLower(filepath.Ext(item.SourcePath)), ".")
		if item.StageID == "" {
			continue
		}
		if stagedItem, err := store.Inspect(ctx, item.StageID); err == nil {
			if !stagedItem.CreatedAt.IsZero() {
				item.ArrivedAt = stagedItem.CreatedAt.UTC().Format(time.RFC3339)
			}
			if stagedItem.ArtworkPath != "" {
				item.HasArtwork = true
			}
		}
		if item.Status == "staged" && item.ContentHash != "" {
			if !store.MatchesContentHash(ctx, item.StageID, item.ContentHash) {
				item.StagedChanged = true
			}
		}
		fullPath, err := store.Resolve(ctx, item.StageID)
		if err != nil {
			continue
		}
		media := staging.ProbeMedia(ctx, fullPath, s.config.ToolRunner)
		item.Title = media.Title
		item.Artist = media.Artist
		item.Album = media.Album
		item.Genre = media.Genre
		item.Year = media.Year
		item.Duration = media.Duration
		if media.Format != "" {
			item.Format = media.Format
		}
		item.Bitrate = media.Bitrate
		if media.HasArtwork {
			item.HasArtwork = true
		}
		if matcher != nil && (item.Status == "staged" || item.Status == "queued" || item.Status == "preparing") {
			titleForMatch := item.Title
			if titleForMatch == "" {
				titleForMatch = filepath.Base(item.SourcePath)
			}
			item.Matches = matcher.Match(ctx, fullPath, item.ContentHash, media.FileSize, item.Artist, titleForMatch, item.Duration)
		}
	}
}

func (s *Server) intakeItems(ctx context.Context, p intakeID, retry bool) (any, error) {
	ids, err := p.resolveIDs()
	if err != nil {
		return nil, err
	}
	service, err := s.intake.open(s.config.LibraryDir, true)
	if err != nil {
		return nil, err
	}
	items := make([]intake.Item, 0, len(ids))
	err = service.Use(ctx, func(q *intake.Store) error {
		for _, id := range ids {
			var item *intake.Item
			var itemErr error
			if retry {
				if p.RePrepare {
					item, itemErr = q.RePrepare(ctx, id)
				} else {
					item, itemErr = q.Retry(ctx, id)
				}
			} else {
				item, itemErr = q.Cancel(ctx, id)
			}
			if itemErr != nil {
				return itemErr
			}
			if item != nil {
				items = append(items, *item)
			}
		}
		return nil
	})
	service.Wake()
	if err != nil {
		return nil, err
	}
	if p.IDs == nil && len(items) == 1 {
		return &items[0], nil
	}
	return items, nil
}

func (s *Server) intakeControl(ctx context.Context, resume bool) (result any, err error) {
	// The outer lifecycle owner already cancelled and joined the old service
	// before scheduler acquisition. Use a temporary store without a worker.
	q, err := intake.Open(ctx, s.config.LibraryDir)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, q.Close()) }()
	if resume {
		err = q.Resume(ctx)
	} else {
		err = q.Pause(ctx)
	}
	if err != nil {
		return nil, err
	}
	return q.Control(ctx)
}

func (s *Server) intakeImport(ctx context.Context, p intakeImport, apply bool) (any, error) {
	service, err := s.intake.open(s.config.LibraryDir, true)
	if err != nil {
		return nil, err
	}
	var result any
	err = service.Use(ctx, func(q *intake.Store) error {
		var err error
		run := func(ctx context.Context) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				opts := intake.ImportOptions{ID: p.ID, ToPlaylist: p.ToPlaylist, PlanToken: p.PlanToken, Runner: s.config.ToolRunner}
				if p.Items != nil {
					mixed := p.mixedOptions()
					mixed.Runner = opts.Runner
					if !apply {
						return q.ReviewMixedBatch(ctx, d, mixed)
					}
					return q.ApplyMixedBatch(ctx, d, mixed)
				}
				if p.IDs == nil {
					if apply {
						return q.ApplyImport(ctx, d, opts)
					}
					return q.ReviewImport(ctx, d, opts)
				}
				batch := p.batchOptions()
				batch.Runner = opts.Runner
				if !apply {
					return q.ReviewBatchImport(ctx, d, batch)
				}
				result, err := q.ApplyBatchImport(ctx, d, batch)
				if err != nil {
					return nil, err
				}
				return result, nil
			})
		}
		if apply {
			result, err = run(ctx)
		} else {
			// Only the observation may rerun; opening the service can start
			// reconciliation and must remain outside History read ownership.
			result, err = history.ReadSmartlistSafe(ctx, s.config.LibraryDir, run)
		}
		return err
	})
	return result, err
}
