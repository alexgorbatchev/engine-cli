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

type fileCoverParams struct {
	Identifiers []string      `json:"identifiers"`
	Image       []byte        `json:"artwork_image"`
	Shape       artwork.Shape `json:"shape"`
	DryRun      bool          `json:"dry_run"`
	PlanToken   string        `json:"plan_token"`
}

func (p fileCoverParams) operationPreview() bool { return p.DryRun }
func (fileCoverParams) operationLimits() map[string]int {
	return itemLimits(track.MaxArtworkImports, "identifiers")
}

func (p fileCoverParams) validate() error {
	if p.DryRun {
		if p.PlanToken != "" || len(p.Image) == 0 || len(p.Image) > artwork.MaxUploadBytes || !p.Shape.Valid() {
			return fmt.Errorf("review requires an image up to 8 MB and Crop, Pad or Keep")
		}
		return track.ValidateArtworkImport(p.Identifiers)
	}
	if strings.TrimSpace(p.PlanToken) == "" || p.Identifiers != nil || p.Image != nil || p.Shape != "" {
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

// fileCoverOperation binds the write to the image and files reviewed for this
// library. Check the plan under collection exclusion before creating History.
func (s *Server) fileCoverOperation() operation {
	return defineBound(track.FileCoverOperation, "collection", nil, func(p fileCoverParams, bound *boundOperation) {
		if p.DryRun {
			return
		}
		var plan *track.FileCoverPlan
		bound.before = func(ctx context.Context) error {
			plan = s.fileCovers.get(p.PlanToken)
			if plan == nil {
				return track.FileCoverPlanStale()
			}
			if err := (acquire.Client{Runner: s.config.ToolRunner}).RequirePreparedArtwork(ctx); err != nil {
				return err
			}
			_, err := s.withDatabase(ctx, true, func(d *sql.DB) (any, error) { return nil, plan.Check(ctx, d) })
			return err
		}
		bound.run = func(ctx context.Context) (any, error) {
			s.fileCovers.remove(p.PlanToken)
			return s.database(ctx, func(d *sql.DB) (any, error) {
				return plan.Apply(ctx, d, s.artworkImportOptions())
			})
		}
	}, func(ctx context.Context, p fileCoverParams) (any, error) {
		return s.withDatabase(ctx, true, func(d *sql.DB) (any, error) {
			plan, err := track.PreviewFileCovers(ctx, d, p.Identifiers, p.Image, p.Shape, s.artworkImportOptions())
			if err == nil && plan.CanApply {
				s.fileCovers.put(plan)
			}
			return plan, err
		})
	})
}
