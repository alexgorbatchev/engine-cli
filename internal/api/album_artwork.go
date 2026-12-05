package api

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/alexgorbatchev/engine-cli/internal/track"
)

type albumArtworkParams struct {
	SourceID  int64  `json:"source_id"`
	DryRun    bool   `json:"dry_run"`
	PlanToken string `json:"plan_token"`
}

func (p albumArtworkParams) validate() error {
	if p.SourceID <= 0 {
		return fmt.Errorf("choose a source track")
	}
	if p.DryRun == (p.PlanToken != "") {
		return fmt.Errorf("review without a plan token, then apply with it")
	}
	return nil
}

func (p albumArtworkParams) operationPreview() bool        { return p.DryRun }
func (p albumArtworkParams) operationCollectionRead() bool { return p.DryRun }

func (s *Server) albumArtworkOperation() operation {
	before := func(ctx context.Context, p albumArtworkParams, _ *boundOperation) error {
		if p.DryRun {
			return nil
		}
		_, err := s.withDatabase(ctx, true, func(d *sql.DB) (any, error) {
			plan, err := track.ReviewAlbumArtwork(ctx, d, p.SourceID, s.config.ToolRunner)
			if err != nil {
				return nil, err
			}
			return nil, track.CheckAlbumArtworkPlan(plan, p.PlanToken)
		})
		return err
	}
	return defineChecked("track.artwork.apply-album", "collection", []string{"source_id"}, before,
		func(ctx context.Context, p albumArtworkParams) (any, error) {
			return s.withDatabase(ctx, p.DryRun, func(d *sql.DB) (any, error) {
				if p.DryRun {
					return track.ReviewAlbumArtwork(ctx, d, p.SourceID, s.config.ToolRunner)
				}
				return track.ApplyAlbumArtwork(ctx, d, p.SourceID, p.PlanToken, s.config.ToolRunner)
			})
		})
}
