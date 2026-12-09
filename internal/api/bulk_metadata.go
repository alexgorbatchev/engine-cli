package api

import (
	"context"
	"database/sql"

	"github.com/alexgorbatchev/engine-cli/internal/track"
)

// batchMetadataOperation checks selection, artwork and review before Desktop checks, snapshots and history.
func (s *Server) batchMetadataOperation() operation {
	return defineBound("track.batch.update", "collection", nil, func(p batchMetadataParams, bound *boundOperation) {
		edit := track.BatchMetadataEdit(p)
		bound.before = func(ctx context.Context) error {
			if err := edit.PrepareArtwork(ctx, s.config.ArtworkRunner); err != nil || edit.DryRun {
				return err
			}
			_, err := s.withDatabase(ctx, true, func(d *sql.DB) (any, error) {
				return nil, track.CheckMetadataBatch(ctx, d, edit)
			})
			return err
		}
		bound.run = func(ctx context.Context) (any, error) {
			return s.withDatabase(ctx, edit.DryRun, func(d *sql.DB) (any, error) {
				if edit.DryRun {
					return track.PreviewMetadataBatch(ctx, d, edit)
				}
				result, err := track.EditMetadataBatch(ctx, d, edit)
				if err != nil {
					return nil, err
				}
				if p.RatingStars != nil {
					if err := s.reconcileTagPlaylists(ctx, d); err != nil {
						return nil, err
					}
				}
				return result, nil
			})
		}
	}, nil)
}
