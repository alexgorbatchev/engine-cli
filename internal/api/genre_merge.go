package api

import (
	"context"
	"database/sql"

	"github.com/alexgorbatchev/engine-cli/internal/track"
)

type genreMergeParams track.GenreMergeOptions

func (p genreMergeParams) validate() error               { return track.GenreMergeOptions(p).Validate() }
func (p genreMergeParams) operationPreview() bool        { return p.DryRun }
func (p genreMergeParams) operationCollectionRead() bool { return p.DryRun }
func (genreMergeParams) operationLimits() map[string]int {
	return itemLimits(track.MaxGenreMergeValues, "values")
}

func (s *Server) genreMergeOperation() operation {
	before := func(ctx context.Context, p genreMergeParams, _ *boundOperation) error {
		if p.DryRun {
			return nil
		}
		_, err := s.database(ctx, func(d *sql.DB) (any, error) {
			return track.CheckGenreMerge(ctx, d, track.GenreMergeOptions(p))
		})
		return err
	}
	return defineChecked("track.genre.merge", "collection", []string{"values", "canonical"}, before, func(ctx context.Context, p genreMergeParams) (any, error) {
		return s.database(ctx, func(d *sql.DB) (any, error) {
			if p.DryRun {
				return track.PreviewGenreMerge(ctx, d, track.GenreMergeOptions(p))
			}
			return track.ApplyGenreMerge(ctx, d, track.GenreMergeOptions(p))
		})
	})
}
