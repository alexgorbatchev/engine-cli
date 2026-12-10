package intake

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/staging"
	enginesync "github.com/alexgorbatchev/engine-cli/internal/sync"
	"github.com/alexgorbatchev/engine-cli/internal/track"
)

// MixedImportItemSpec specifies either an incoming queue item (ID > 0) or an
// acquired staged item (StagingID != "") along with per-item review overrides.
type MixedImportItemSpec struct {
	ID          int64               `json:"id,omitempty"`
	StagingID   string              `json:"staging_id,omitempty"`
	Decision    string              `json:"decision,omitempty"`
	ToPlaylist  string              `json:"to_playlist,omitempty"`
	NewPlaylist string              `json:"new_playlist,omitempty"`
	Tags        *track.TagOverrides `json:"tags,omitempty"`
}

// MixedBatchOptions describes a reviewed mixed batch of incoming and acquired items.
type MixedBatchOptions struct {
	Items       []MixedImportItemSpec
	ToPlaylist  string
	NewPlaylist string
	PlanToken   string
	Runner      enginesync.CommandRunner
}

func (o MixedBatchOptions) Validate() error {
	if len(o.Items) == 0 || len(o.Items) > MaxImportItems {
		return &progress.Error{Code: "intake_selection_invalid", Cause: fmt.Errorf("choose between 1 and %d items", MaxImportItems)}
	}
	seenIntake := make(map[int64]bool)
	seenStaging := make(map[string]bool)
	for _, spec := range o.Items {
		if (spec.ID > 0) == (spec.StagingID != "") {
			return &progress.Error{Code: "intake_selection_invalid", Cause: fmt.Errorf("each item must specify either id or staging_id")}
		}
		if spec.ID > 0 {
			if seenIntake[spec.ID] {
				return &progress.Error{Code: "intake_selection_invalid", Cause: fmt.Errorf("incoming item IDs must be unique")}
			}
			seenIntake[spec.ID] = true
		} else {
			if seenStaging[spec.StagingID] {
				return &progress.Error{Code: "intake_selection_invalid", Cause: fmt.Errorf("staging item IDs must be unique")}
			}
			seenStaging[spec.StagingID] = true
		}
		if spec.Decision != "" && spec.Decision != "import" && spec.Decision != "leave" {
			return &progress.Error{Code: "intake_selection_invalid", Cause: fmt.Errorf("decision must be import or leave")}
		}
		if spec.NewPlaylist != "" && (strings.TrimSpace(spec.NewPlaylist) == "" || spec.ToPlaylist != "") {
			return &progress.Error{Code: "intake_selection_invalid", Cause: fmt.Errorf("choose either an existing playlist or a name for a new playlist")}
		}
	}
	if o.NewPlaylist != "" && (strings.TrimSpace(o.NewPlaylist) == "" || o.ToPlaylist != "") {
		return &progress.Error{Code: "intake_selection_invalid", Cause: fmt.Errorf("choose either an existing playlist or a name for a new playlist")}
	}
	return nil
}

func (s *Store) resolveMixedSpecs(ctx context.Context, opts MixedBatchOptions) (map[int64]*Item, staging.MixedImportOptions, error) {
	stagedOpts := staging.MixedImportOptions{
		Items:       make([]staging.ImportItemSpec, 0, len(opts.Items)),
		ToPlaylist:  opts.ToPlaylist,
		NewPlaylist: opts.NewPlaylist,
		Runner:      opts.Runner,
	}
	if err := opts.Validate(); err != nil {
		return nil, stagedOpts, err
	}
	intakeByID := map[int64]*Item{}
	hasIntake := false
	for _, spec := range opts.Items {
		if spec.ID > 0 {
			hasIntake = true
			break
		}
	}
	if hasIntake {
		if err := s.requireActive(ctx); err != nil {
			return nil, stagedOpts, err
		}
	}
	for _, spec := range opts.Items {
		if spec.ID > 0 {
			item, err := s.stagedItem(ctx, spec.ID)
			if err != nil {
				return nil, stagedOpts, err
			}
			if item.StageID == "" {
				return nil, stagedOpts, stateChanged()
			}
			intakeByID[item.ID] = item
			stagedOpts.Items = append(stagedOpts.Items, staging.ImportItemSpec{
				ID:          item.StageID,
				IntakeID:    item.ID,
				Decision:    spec.Decision,
				ToPlaylist:  spec.ToPlaylist,
				NewPlaylist: spec.NewPlaylist,
				Tags:        spec.Tags,
			})
		} else {
			stagedOpts.Items = append(stagedOpts.Items, staging.ImportItemSpec{
				ID:          spec.StagingID,
				Decision:    spec.Decision,
				ToPlaylist:  spec.ToPlaylist,
				NewPlaylist: spec.NewPlaylist,
				Tags:        spec.Tags,
			})
		}
	}
	return intakeByID, stagedOpts, nil
}

// ReviewMixedBatch reviews a mixed selection of incoming and acquired items.
func (s *Store) ReviewMixedBatch(ctx context.Context, d *sql.DB, opts MixedBatchOptions) (*staging.ImportReview, error) {
	_, stagedOpts, err := s.resolveMixedSpecs(ctx, opts)
	if err != nil {
		return nil, err
	}
	return staging.New(s.library).ReviewMixedImport(ctx, d, stagedOpts)
}

// ApplyMixedBatch applies a reviewed mixed selection of incoming and acquired items
// as one atomic transaction and one History entry.
func (s *Store) ApplyMixedBatch(ctx context.Context, d *sql.DB, opts MixedBatchOptions) (*staging.MixedImportResult, error) {
	historyID, err := history.OperationID(ctx, s.library, "intake.import", history.ScopeCollection)
	if err != nil {
		return nil, err
	}
	var result *staging.MixedImportResult
	err = s.withWorker(ctx, func(ctx context.Context) error {
		intakeByID, stagedOpts, err := s.resolveMixedSpecs(ctx, opts)
		if err != nil {
			return err
		}
		abort := func(ctx context.Context) error {
			return s.withImportReceipts(ctx, func(tx *sql.Tx) error {
				if _, err := tx.ExecContext(ctx, `DELETE FROM ImportIntent WHERE history_id=? AND track_id IS NULL`, historyID); err != nil {
					return err
				}
				_, err := tx.ExecContext(ctx, `UPDATE Item SET status='staged',history_id='' WHERE history_id=? AND status='importing'`, historyID)
				return err
			})
		}
		begin := func(ctx context.Context, readyIntakeIDs []int64) error {
			return s.withImportReceipts(ctx, func(tx *sql.Tx) error {
				for _, id := range readyIntakeIDs {
					item := intakeByID[id]
					if item == nil {
						return stateChanged()
					}
					if err := beginImport(ctx, tx, item, historyID, ImportOptions{
						ToPlaylist: opts.ToPlaylist,
						PlanToken:  opts.PlanToken,
					}); err != nil {
						return err
					}
				}
				return nil
			})
		}
		mixed, err := staging.New(s.library).ApplyMixedImport(ctx, d, stagedOpts, opts.PlanToken, begin, abort)
		if err != nil {
			return err
		}
		mixed.HistoryID = historyID
		var intakeImported []staging.MixedImported
		for _, imp := range mixed.Imported {
			if imp.IntakeID > 0 {
				intakeImported = append(intakeImported, imp)
			}
		}
		if len(intakeImported) > 0 {
			finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
			defer cancel()
			if err := s.withImportReceipts(finish, func(tx *sql.Tx) error {
				for _, imp := range intakeImported {
					if err := recordImport(finish, tx, imp.IntakeID, historyID, imp.TrackID); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				return errors.Join(err, history.RequireRecovery(ctx))
			}
		}
		result = mixed
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
