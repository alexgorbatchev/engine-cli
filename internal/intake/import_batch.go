package intake

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/intakestate"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/staging"
	"github.com/alexgorbatchev/engine-cli/internal/track"
)

// MaxImportItems is the largest reviewed incoming import.
const MaxImportItems = 500

type BatchImportOptions struct {
	ImportOptions
	IDs         []int64
	NewPlaylist string
}

type BatchImportReceipt struct {
	HistoryID string          `json:"history_id"`
	Items     []ImportReceipt `json:"items"`
}

func (o BatchImportOptions) Validate() error {
	if len(o.IDs) == 0 || len(o.IDs) > MaxImportItems {
		return &progress.Error{Code: "intake_selection_invalid", Cause: fmt.Errorf("choose between 1 and %d incoming tracks", MaxImportItems)}
	}
	seen := make(map[int64]bool, len(o.IDs))
	for _, id := range o.IDs {
		if id <= 0 || seen[id] {
			return &progress.Error{Code: "intake_selection_invalid", Cause: fmt.Errorf("incoming track IDs must be positive and unique")}
		}
		seen[id] = true
	}
	if o.NewPlaylist != "" && (strings.TrimSpace(o.NewPlaylist) == "" || o.ToPlaylist != "") {
		return &progress.Error{Code: "intake_selection_invalid", Cause: fmt.Errorf("choose either an existing playlist or a name for a new playlist")}
	}
	return nil
}

func (s *Store) importBatchSelection(ctx context.Context, opts BatchImportOptions) ([]*Item, staging.ImportOptions, error) {
	selection := staging.ImportOptions{ToPlaylist: opts.ToPlaylist, NewPlaylist: opts.NewPlaylist, Runner: opts.Runner}
	if err := opts.Validate(); err != nil {
		return nil, selection, err
	}
	if err := s.requireActive(ctx); err != nil {
		return nil, selection, err
	}
	items := make([]*Item, 0, len(opts.IDs))
	stageIDs := make(map[string]bool, len(opts.IDs))
	for _, id := range opts.IDs {
		item, err := s.stagedItem(ctx, id)
		if err != nil {
			return nil, selection, err
		}
		if item.StageID == "" || stageIDs[item.StageID] {
			return nil, selection, stateChanged()
		}
		stageIDs[item.StageID] = true
		items = append(items, item)
		selection.IDs = append(selection.IDs, item.StageID)
	}
	return items, selection, nil
}

// ReviewBatchImport binds the staged bytes, collection and destination to an
// ordered selection. None of the incoming items is consumed during review.
func (s *Store) ReviewBatchImport(ctx context.Context, d *sql.DB, opts BatchImportOptions) (*staging.ImportReview, error) {
	items, selection, err := s.importBatchSelection(ctx, opts)
	if err != nil {
		return nil, err
	}
	staged := staging.New(s.library)
	review, err := staged.ReviewImport(ctx, d, selection)
	if err != nil {
		return nil, err
	}
	if len(review.Items) != len(items) || review.Ready != len(items) {
		return nil, stateChanged()
	}
	for _, item := range items {
		path, err := staged.Resolve(ctx, item.StageID)
		if err != nil {
			return nil, err
		}
		if err := track.RequireAudio(ctx, path, opts.Runner); err != nil {
			return nil, err
		}
	}
	return review, nil
}

// ApplyBatchImport retains one durable receipt for each incoming track under the
// same protected History entry and applies the collection changes together.
func (s *Store) ApplyBatchImport(ctx context.Context, d *sql.DB, opts BatchImportOptions) (*BatchImportReceipt, error) {
	historyID, err := history.OperationID(ctx, s.library, "intake.import", history.ScopeCollection)
	if err != nil {
		return nil, err
	}
	receipt := &BatchImportReceipt{HistoryID: historyID}
	err = s.withWorker(ctx, func(ctx context.Context) error {
		items, selection, err := s.importBatchSelection(ctx, opts)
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
		begin := func(ctx context.Context) error {
			return s.withImportReceipts(ctx, func(tx *sql.Tx) error {
				for _, item := range items {
					if err := beginImport(ctx, tx, item, historyID, opts.ImportOptions); err != nil {
						return err
					}
				}
				return nil
			})
		}
		tracks, err := staging.New(s.library).ImportRetainedBatch(ctx, d, selection, opts.PlanToken, begin, abort)
		if err != nil {
			return err
		}
		if len(tracks) != len(items) {
			return errors.Join(stateChanged(), history.RequireRecovery(ctx))
		}
		finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer cancel()
		if err := s.withImportReceipts(finish, func(tx *sql.Tx) error {
			for i, item := range items {
				trackID := tracks[i].TrackID
				if err := recordImport(finish, tx, item.ID, historyID, trackID); err != nil {
					return err
				}
				receipt.Items = append(receipt.Items, ImportReceipt{ItemID: item.ID, HistoryID: historyID, TrackID: trackID})
			}
			return nil
		}); err != nil {
			return errors.Join(err, history.RequireRecovery(ctx))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return receipt, nil
}

func (s *Store) withImportReceipts(ctx context.Context, apply func(*sql.Tx) error) error {
	return intakestate.With(ctx, s.library, func(ctx context.Context) error {
		tx, err := s.database.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := apply(tx); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return errors.Join(err, history.RequireRecovery(ctx))
		}
		return nil
	})
}
