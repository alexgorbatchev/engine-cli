package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/artwork"
	"github.com/alexgorbatchev/engine-cli/internal/track"
)

const maxFileCoverPlans = 16
const fileCoverReviewLifetime = 15 * time.Minute

type artworkProbeParams struct {
	Path string `json:"path"`
	URL  string `json:"url"`
}

func (p artworkProbeParams) validate() error {
	if (strings.TrimSpace(p.Path) == "") == (strings.TrimSpace(p.URL) == "") {
		return fmt.Errorf("provide either path or url")
	}
	return nil
}

// artworkProbeOperation validates and reads an image from a server path or URL
// so the UI can show its thumbnail, dimensions, and file size before staging.
func (s *Server) artworkProbeOperation() operation {
	return define("track.artwork.probe", false, nil, func(ctx context.Context, p artworkProbeParams) (any, error) {
		return artwork.ProbeImage(ctx, strings.TrimSpace(p.Path), strings.TrimSpace(p.URL), artwork.ProbeOptions{
			Runner: s.config.ArtworkRunner,
		})
	})
}

type fileCoverParams struct {
	Identifiers []string      `json:"identifiers"`
	Paths       []string      `json:"paths"`
	StagingIDs  []string      `json:"staging_ids"`
	Image       []byte        `json:"artwork_image"`
	ArtworkPath string        `json:"artwork_path"`
	ArtworkURL  string        `json:"artwork_url"`
	Shape       artwork.Shape `json:"shape"`
	DryRun      bool          `json:"dry_run"`
	PlanToken   string        `json:"plan_token"`
}

func (p fileCoverParams) operationPreview() bool { return p.DryRun }
func (fileCoverParams) operationLimits() map[string]int {
	return itemLimits(track.MaxArtworkImports, "identifiers", "paths", "staging_ids")
}

func (p fileCoverParams) operationPaths() []string {
	if len(p.Paths) > 0 {
		return p.Paths
	}
	return nil
}

func (p fileCoverParams) operationEffect() string {
	if len(p.Identifiers) > 0 {
		return "collection"
	}
	if len(p.Paths) > 0 {
		return "filesystem"
	}
	if len(p.StagingIDs) > 0 {
		return "staging"
	}
	return "collection"
}

func (p fileCoverParams) selectors() []track.CoverTargetSelector {
	switch {
	case len(p.Identifiers) > 0:
		out := make([]track.CoverTargetSelector, len(p.Identifiers))
		for i, id := range p.Identifiers {
			out[i] = track.CoverTargetSelector{Identifier: id}
		}
		return out
	case len(p.Paths) > 0:
		out := make([]track.CoverTargetSelector, len(p.Paths))
		for i, path := range p.Paths {
			out[i] = track.CoverTargetSelector{Path: path}
		}
		return out
	case len(p.StagingIDs) > 0:
		out := make([]track.CoverTargetSelector, len(p.StagingIDs))
		for i, id := range p.StagingIDs {
			out[i] = track.CoverTargetSelector{StagingID: id}
		}
		return out
	default:
		return nil
	}
}

func (p fileCoverParams) validate() error {
	if p.DryRun {
		sources := 0
		if len(p.Image) > 0 {
			sources++
		}
		if strings.TrimSpace(p.ArtworkPath) != "" {
			sources++
		}
		if strings.TrimSpace(p.ArtworkURL) != "" {
			sources++
		}
		if p.PlanToken != "" || sources != 1 || len(p.Image) > artwork.MaxUploadBytes || !p.Shape.Valid() {
			return fmt.Errorf("review requires an image up to 8 MB and Crop, Pad or Keep")
		}
		families := 0
		for _, count := range []int{len(p.Identifiers), len(p.Paths), len(p.StagingIDs)} {
			if count > 0 {
				families++
			}
		}
		if families != 1 {
			return fmt.Errorf("choose exactly one of identifiers, paths, or staging_ids")
		}
		if len(p.Identifiers) > 0 {
			return track.ValidateArtworkImport(p.Identifiers)
		}
		if len(p.Paths) > track.MaxArtworkImports || len(p.StagingIDs) > track.MaxArtworkImports {
			return fmt.Errorf("select at most %d files", track.MaxArtworkImports)
		}
		return nil
	}
	if strings.TrimSpace(p.PlanToken) == "" || p.Identifiers != nil || p.Paths != nil || p.StagingIDs != nil || p.Image != nil || p.ArtworkPath != "" || p.ArtworkURL != "" || p.Shape != "" {
		return fmt.Errorf("a cover write accepts only the reviewed plan_token")
	}
	return nil
}

type fileCoverPlans struct {
	mu      sync.Mutex
	entries map[string]fileCoverPlanEntry
}

type fileCoverPlanEntry struct {
	plan    *track.FileCoverPlan
	expires time.Time
}

func (p *fileCoverPlans) put(plan *track.FileCoverPlan) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.entries == nil {
		p.entries = make(map[string]fileCoverPlanEntry)
	}
	var oldest string
	var first time.Time
	now := time.Now()
	for token, entry := range p.entries {
		if !entry.expires.After(now) {
			delete(p.entries, token)
		} else if oldest == "" || entry.expires.Before(first) {
			oldest, first = token, entry.expires
		}
	}
	if len(p.entries) >= maxFileCoverPlans {
		delete(p.entries, oldest)
	}
	plan.PlanToken = rand.Text()
	p.entries[plan.PlanToken] = fileCoverPlanEntry{plan: plan, expires: now.Add(fileCoverReviewLifetime)}
}

func (p *fileCoverPlans) get(token string) *track.FileCoverPlan {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry, ok := p.entries[token]
	if !ok {
		return nil
	}
	if !entry.expires.After(time.Now()) {
		delete(p.entries, token)
		return nil
	}
	return entry.plan
}

func (p *fileCoverPlans) remove(token string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.entries, token)
}

func (s *Server) fileCoverOptions(dryRun bool) track.FileCoverOptions {
	resolveCollection := s.collectionPathOwned
	if dryRun {
		resolveCollection = s.collectionPath
	}
	return track.FileCoverOptions{
		Library:               s.config.LibraryDir,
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

// fileCoverOperation binds the write to the image and files reviewed for this
// library or server. Check the plan before creating History; loose/staged-only
// plans run under ScopeFiles without requiring Engine DJ Desktop to close.
func (s *Server) fileCoverOperation() operation {
	return defineBound(track.FileCoverOperation, "collection", nil, func(p fileCoverParams, bound *boundOperation) {
		if p.DryRun {
			return
		}
		var plan *track.FileCoverPlan
		if peek := s.fileCovers.get(p.PlanToken); peek != nil && !peek.IncludesCollection {
			var paths []string
			hasStaged := false
			for _, item := range peek.Tracks {
				if item.Error != "" {
					continue
				}
				if item.StagingID != "" {
					hasStaged = true
				} else if item.Path != "" {
					paths = append(paths, item.Path)
				}
			}
			if len(paths) > 0 {
				bound.effect = "filesystem"
				bound.paths = paths
			} else if hasStaged {
				bound.effect = "staging"
			}
		}
		bound.before = func(ctx context.Context) error {
			plan = s.fileCovers.get(p.PlanToken)
			if plan == nil {
				return track.FileCoverPlanStale()
			}
			if err := (acquire.Client{Runner: s.config.ToolRunner}).RequirePreparedArtwork(ctx); err != nil {
				return err
			}
			_, err := s.withOptionalDatabase(ctx, true, func(d *sql.DB) (any, error) { return nil, plan.Check(ctx, d) })
			return err
		}
		bound.run = func(ctx context.Context) (any, error) {
			s.fileCovers.remove(p.PlanToken)
			return s.withOptionalDatabase(ctx, false, func(d *sql.DB) (any, error) {
				return plan.ApplyWithOptions(ctx, d, s.fileCoverOptions(false))
			})
		}
	}, func(ctx context.Context, p fileCoverParams) (any, error) {
		imageData := p.Image
		if len(imageData) == 0 {
			probed, err := artwork.ProbeImage(ctx, strings.TrimSpace(p.ArtworkPath), strings.TrimSpace(p.ArtworkURL), artwork.ProbeOptions{
				Runner: s.config.ArtworkRunner,
			})
			if err != nil {
				return nil, err
			}
			imageData = probed.Data
		}
		return s.withOptionalDatabase(ctx, true, func(d *sql.DB) (any, error) {
			plan, err := track.PreviewFileCoversForTargets(ctx, d, p.selectors(), imageData, p.Shape, s.fileCoverOptions(true))
			if err == nil && plan.CanApply {
				s.fileCovers.put(plan)
			}
			return plan, err
		})
	})
}
