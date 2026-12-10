package api

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/track"
)

type tagEditParams struct {
	Edits       []track.TagEdit `json:"edits"`
	DryRun      bool            `json:"dry_run"`
	PlanToken   string          `json:"plan_token"`
	AutoInstall bool            `json:"auto_install"`
}

func (p tagEditParams) validate() error        { return track.ValidateTagEdits(p.Edits) }
func (p tagEditParams) operationPreview() bool { return p.DryRun }
func (tagEditParams) operationLimits() map[string]int {
	return itemLimits(track.MaxTagEdits, "edits")
}

func (p tagEditParams) operationPaths() []string {
	var paths []string
	for _, edit := range p.Edits {
		if edit.Path != "" {
			paths = append(paths, edit.Path)
		}
	}
	return paths
}

func (p tagEditParams) operationEffect() string {
	hasPath := false
	hasStaging := false
	for _, edit := range p.Edits {
		if edit.Identifier != "" {
			return "collection"
		}
		if edit.Path != "" {
			hasPath = true
		}
		if edit.StagingID != "" {
			hasStaging = true
		}
	}
	if hasPath {
		return "filesystem"
	}
	if hasStaging {
		return "staging"
	}
	return "collection"
}

func (s *Server) tagEditOptions(p tagEditParams) track.TagEditOptions {
	resolveCollection := s.collectionPathOwned
	if p.DryRun {
		resolveCollection = s.collectionPath
	}
	return track.TagEditOptions{
		Library:               s.config.LibraryDir,
		AutoInstall:           p.AutoInstall,
		Runner:                s.config.ToolRunner,
		ResolveCollectionPath: resolveCollection,
		ResolveStagedPath:     s.stagedPath,
		ResolveStagedID: func(ctx context.Context, id string) (string, error) {
			return s.acquisitionService().ResolveStaged(ctx, id)
		},
		TagStaged: func(ctx context.Context, id, action string, opts acquire.TagOptions) error {
			_, err := s.acquisitionService().TagStaged(ctx, id, action, opts)
			return err
		},
		RequireCollectionEffect: func(ctx context.Context) error {
			if ctx.Value(mediaEffectKey{}) != "collection" {
				return fmt.Errorf("file now belongs to the collection; retry with a fresh safety check")
			}
			return nil
		},
	}
}

func (s *Server) withOptionalDatabase(ctx context.Context, readOnly bool, run func(*sql.DB) (any, error)) (any, error) {
	res, err := s.withDatabase(ctx, readOnly, run)
	if err != nil && progress.ErrorCode(err) == "library_not_found" {
		return run(nil)
	}
	return res, err
}

// tagEditOperation reviews per-file embedded tag values from the files
// themselves with dry_run, and writes exactly that review, bound to its
// plan_token, in place and without online lookup. Review checks run before
// Desktop checks, snapshots and history, so a refused write leaves none.
func (s *Server) tagEditOperation() operation {
	before := func(ctx context.Context, p tagEditParams, _ *boundOperation) error {
		if p.DryRun {
			return nil
		}
		_, err := s.withOptionalDatabase(ctx, true, func(d *sql.DB) (any, error) {
			return nil, track.CheckTagEdits(ctx, d, p.Edits, p.PlanToken, s.tagEditOptions(p))
		})
		return err
	}
	return defineChecked("track.tags.edit", "collection", []string{"edits"}, before, func(ctx context.Context, p tagEditParams) (any, error) {
		if p.DryRun {
			return s.withOptionalDatabase(ctx, true, func(d *sql.DB) (any, error) {
				return track.PreviewTagEdits(ctx, d, p.Edits, s.tagEditOptions(p))
			})
		}
		return s.withOptionalDatabase(ctx, false, func(d *sql.DB) (any, error) {
			return track.ApplyTagEdits(ctx, d, p.Edits, p.PlanToken, s.tagEditOptions(p))
		})
	})
}
