package api

import (
	"context"
	"database/sql"

	"github.com/alexgorbatchev/engine-cli/internal/playlist"
)

type reorderPlaylistParams playlist.ReorderOptions

func (p reorderPlaylistParams) operationPreview() bool { return p.DryRun }

func (s *Server) reorderPlaylistOperation() operation {
	before := func(ctx context.Context, p reorderPlaylistParams, _ *boundOperation) error {
		_, err := s.database(ctx, func(d *sql.DB) (any, error) {
			if err := s.rejectTagPlaylistEdit(ctx, d, p.Playlist); err != nil {
				return nil, err
			}
			if p.DryRun {
				return nil, nil
			}
			return operationResult(playlist.CheckReorder(ctx, d, s.config.LibraryDir, playlist.ReorderOptions(p)))
		})
		return err
	}
	return defineChecked("playlist.reorder", "collection", []string{"playlist", "rows", "drop"}, before, func(ctx context.Context, p reorderPlaylistParams) (any, error) {
		return s.database(ctx, func(d *sql.DB) (any, error) {
			if err := s.rejectTagPlaylistEdit(ctx, d, p.Playlist); err != nil {
				return nil, err
			}
			if p.DryRun {
				return operationResult(playlist.PreviewReorder(ctx, d, s.config.LibraryDir, playlist.ReorderOptions(p)))
			}
			return operationResult(playlist.ApplyReorder(ctx, d, s.config.LibraryDir, playlist.ReorderOptions(p)))
		})
	})
}

func (p reorderPlaylistParams) operationCollectionRead() bool { return p.DryRun }
