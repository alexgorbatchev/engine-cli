package staging

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/track"
)

// ImportRetainedBatch applies one reviewed batch and leaves the source files
// available to the intake receipt owner. History retains the rollback evidence
// if an interrupted commit cannot safely be distinguished from a refusal.
func (s *Store) ImportRetainedBatch(ctx context.Context, d *sql.DB, opts ImportOptions, token string, begin, abort func(context.Context) error) (result []Imported, err error) {
	unlock, err := s.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	review, observations, err := s.reviewImport(ctx, d, opts)
	if err != nil {
		return nil, err
	}
	if token == "" || token != review.PlanToken {
		return nil, staleImport()
	}
	if len(observations) == 0 || len(observations) != len(opts.IDs) || review.Ready != len(observations) {
		return nil, fmt.Errorf("retained intake import requires ready staged tracks")
	}
	for _, item := range observations {
		if item.DestinationHash != "" {
			return nil, &progress.Error{Code: "intake_destination_exists", Cause: fmt.Errorf("intake installation destination already exists; reconcile its import receipt first")}
		}
	}
	var target *db.Playlist
	if opts.ToPlaylist != "" {
		target, err = db.FindPlaylist(ctx, d, opts.ToPlaylist)
		if err != nil {
			return nil, err
		}
	}
	root, err := os.OpenRoot(s.lib)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if review.NewPlaylist != "" {
		id, err := db.CreatePlaylist(ctx, tx, review.NewPlaylist, 0, false)
		if err != nil {
			return nil, err
		}
		target = &db.Playlist{ID: id, Title: review.NewPlaylist}
	}
	if err := begin(ctx); err != nil {
		return nil, err
	}
	var paths []string
	commitAttempted := false
	defer func() {
		if err == nil || commitAttempted {
			return
		}
		finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		var cleanup error
		if rollbackErr := tx.Rollback(); !errors.Is(rollbackErr, sql.ErrTxDone) {
			cleanup = rollbackErr
		}
		for _, path := range paths {
			if removeErr := root.Remove(path); !errors.Is(removeErr, fs.ErrNotExist) {
				cleanup = errors.Join(cleanup, removeErr)
			}
		}
		if cleanup == nil {
			cleanup = abort(finish)
		}
		if cleanup != nil {
			err = errors.Join(err, cleanup, history.RequireRecovery(ctx))
		}
	}()
	imported := make([]Imported, 0, len(observations))
	for _, item := range observations {
		path, err := s.installTrack(ctx, item.Item, opts.Runner, &item)
		if path != "" {
			paths = append(paths, filepath.FromSlash(importDestination(item.Item)))
		}
		if err != nil {
			return nil, err
		}
		trackResult, err := track.AddInstalledTrack(ctx, tx, s.lib, path, target, opts.Runner)
		if err != nil {
			return nil, err
		}
		imported = append(imported, Imported{ID: item.Item.ID, TrackID: trackResult.Track.ID})
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	commitAttempted = true
	if err := tx.Commit(); err != nil {
		return nil, errors.Join(err, history.RequireRecovery(ctx))
	}
	return imported, nil
}
