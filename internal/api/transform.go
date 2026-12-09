package api

import (
	"context"
	"database/sql"

	"github.com/alexgorbatchev/engine-cli/internal/track"
)

type batchTransformParams track.BatchTransformOptions

func (p batchTransformParams) validate() error               { return track.BatchTransformOptions(p).Validate() }
func (p batchTransformParams) operationPreview() bool        { return p.DryRun }
func (p batchTransformParams) operationCollectionRead() bool { return p.DryRun }

func (s *Server) batchTransformOperation() operation {
	before := func(ctx context.Context, p batchTransformParams, _ *boundOperation) error {
		if p.DryRun {
			return nil
		}
		_, err := s.database(ctx, func(d *sql.DB) (any, error) {
			return track.CheckBatchTransform(ctx, d, s.config.LibraryDir, track.BatchTransformOptions(p))
		})
		return err
	}
	return defineChecked("track.batch.transform", "collection", []string{"steps"}, before, func(ctx context.Context, p batchTransformParams) (any, error) {
		return s.database(ctx, func(d *sql.DB) (any, error) {
			if p.DryRun {
				return track.PreviewBatchTransform(ctx, d, s.config.LibraryDir, track.BatchTransformOptions(p))
			}
			return track.ApplyBatchTransform(ctx, d, s.config.LibraryDir, track.BatchTransformOptions(p))
		})
	})
}
