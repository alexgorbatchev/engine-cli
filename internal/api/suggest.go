package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/state"
	"github.com/alexgorbatchev/engine-cli/internal/suggest"
)

type suggestionParams struct {
	suggest.Selection
	acquire.AskOptions
	Rules       *suggest.CleanupRules `json:"rules,omitempty"`
	ReportID    string                `json:"report_id,omitempty"`
	ScopeLabel  string                `json:"scope_label,omitempty"`
	TotalTracks int                   `json:"total_tracks,omitempty"`
}

func (p suggestionParams) validate() error {
	if err := p.Selection.Validate(); err != nil {
		return err
	}
	if len(strings.TrimSpace(p.ReportID)) > 128 {
		return fmt.Errorf("report_id must be at most 128 characters")
	}
	if len(strings.TrimSpace(p.ScopeLabel)) > 200 {
		return fmt.Errorf("scope_label must be at most 200 characters")
	}
	if p.TotalTracks < 0 {
		return fmt.Errorf("total_tracks must be non-negative")
	}
	return p.AskOptions.Validate()
}

type suggestionListParams struct {
	Limit int `json:"limit,omitempty"`
}

type suggestionIDParams struct {
	ID string `json:"id"`
}

func (p suggestionIDParams) validate() error {
	if strings.TrimSpace(p.ID) == "" {
		return fmt.Errorf("id is required")
	}
	return nil
}

func (s *Server) suggestionOperation() operation {
	op := define("track.suggest", false, []string{"harness"}, func(ctx context.Context, p suggestionParams) (any, error) {
		var rules suggest.CleanupRules
		if p.Rules != nil {
			rules = *p.Rules
		}
		reportID := strings.TrimSpace(p.ReportID)
		if reportID == "" {
			reportID = newReportID()
		}
		var existing *state.SuggestionReport
		if s.state != nil && strings.TrimSpace(p.ReportID) != "" {
			if loaded, err := s.state.GetSuggestionReport(ctx, s.config.LibraryDir, reportID); err == nil {
				existing = loaded
			}
		}
		scopeKind := "tracks"
		switch {
		case p.Selection.Library:
			scopeKind = "library"
		case len(p.Selection.Playlists) > 0:
			scopeKind = "playlists"
		}
		scopeLabel := strings.TrimSpace(p.ScopeLabel)
		if scopeLabel == "" && existing != nil {
			scopeLabel = existing.ScopeLabel
		}
		if scopeLabel == "" {
			scopeLabel = defaultScopeLabel(p.Selection)
		}
		var rulesJSON json.RawMessage
		if p.Rules != nil {
			rulesJSON, _ = json.Marshal(rules)
		} else if existing != nil {
			rulesJSON = existing.Rules
		}

		mergedItems := loadSavedItems(existing)
		mergedRequested := []int64{}
		if existing != nil {
			mergedRequested = append(mergedRequested, existing.RequestedTrackIDs...)
		}
		createdAt := ""
		if existing != nil {
			createdAt = existing.CreatedAt
		}

		persist := func(saveCtx context.Context, status string, report *suggest.Report, runErr error) {
			if s.state == nil {
				return
			}
			if report != nil {
				mergedRequested = mergeTrackIDs(mergedRequested, report.RequestedTrackIDs)
				mergedItems = mergeSuggestionItems(mergedItems, report.Items)
			}
			unfinished := computeUnfinishedIDs(mergedRequested, mergedItems)
			total := len(mergedRequested)
			if p.TotalTracks > total {
				total = p.TotalTracks
			}
			if report != nil && report.Total > total {
				total = report.Total
			}
			itemsJSON, _ := json.Marshal(mergedItems)
			saved := state.SuggestionReport{
				ID:                 reportID,
				LibraryPath:        s.config.LibraryDir,
				ScopeLabel:         scopeLabel,
				ScopeKind:          scopeKind,
				Harness:            p.AskOptions.Harness,
				Model:              p.AskOptions.Model,
				Effort:             p.AskOptions.Effort,
				Thinking:           p.AskOptions.Thinking,
				Rules:              rulesJSON,
				Status:             status,
				RequestedTrackIDs:  mergedRequested,
				UnfinishedTrackIDs: unfinished,
				Processed:          len(mergedItems),
				Total:              total,
				ProposalCount:      countProposals(mergedItems),
				Items:              itemsJSON,
				CreatedAt:          createdAt,
			}
			if runErr != nil {
				saved.ErrorCode = progress.ErrorCode(runErr)
				saved.Error = progress.PublicError(runErr)
			}
			_ = s.state.SaveSuggestionReport(saveCtx, saved)
		}

		report, err := suggest.RunWithOptions(
			ctx,
			s.config.LibraryDir,
			p.Selection,
			p.AskOptions,
			suggest.RunOptions{Rules: rules, ReportID: reportID},
			s.toolClient(),
			func(batch suggest.Report) error {
				persist(ctx, "running", &batch, nil)
				return nil
			},
		)

		// Save terminal report state using a background context so cancellation still persists finished batches.
		saveCtx := context.WithoutCancel(ctx)
		if err != nil {
			status := "failed"
			if errors.Is(err, context.Canceled) {
				status = "cancelled"
			} else if report != nil && len(report.Items) > 0 {
				status = "partial"
			}
			if existing != nil && len(mergedItems) > 0 && status == "failed" {
				status = "partial"
			}
			persist(saveCtx, status, report, err)
			return report, err
		}
		status := "completed"
		if report != nil && len(computeUnfinishedIDs(mergeTrackIDs(mergedRequested, report.RequestedTrackIDs), mergeSuggestionItems(mergedItems, report.Items))) > 0 {
			status = "partial"
		}
		persist(saveCtx, status, report, nil)
		return report, nil
	})
	op.reduceResult = accumulateSuggestions
	return op
}

func (s *Server) suggestionReportOperations() []operation {
	return []operation{
		defineEffect("suggestion.list", "read", nil, func(ctx context.Context, p suggestionListParams) (any, error) {
			reports, err := s.state.ListSuggestionReports(ctx, s.config.LibraryDir, p.Limit)
			if err != nil {
				return nil, err
			}
			return map[string]any{"reports": reports}, nil
		}),
		defineEffect("suggestion.get", "read", []string{"id"}, func(ctx context.Context, p suggestionIDParams) (any, error) {
			report, err := s.state.GetSuggestionReport(ctx, s.config.LibraryDir, strings.TrimSpace(p.ID))
			if errors.Is(err, sql.ErrNoRows) {
				return nil, &progress.Error{Code: "not_found", Cause: fmt.Errorf("cleanup report %q was not found", p.ID)}
			}
			return report, err
		}),
		defineEffect("suggestion.dismiss", "read", []string{"id"}, func(ctx context.Context, p suggestionIDParams) (any, error) {
			id := strings.TrimSpace(p.ID)
			err := s.state.DismissSuggestionReport(ctx, s.config.LibraryDir, id)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, &progress.Error{Code: "not_found", Cause: fmt.Errorf("cleanup report %q was not found", id)}
			}
			if err != nil {
				return nil, err
			}
			return map[string]any{"id": id, "dismissed": true}, nil
		}),
	}
}

func accumulateSuggestions(current any, data json.RawMessage) any {
	var batch suggest.Report
	if err := json.Unmarshal(data, &batch); err != nil {
		return current
	}
	if previous, ok := current.(*suggest.Report); ok && previous != nil {
		// Published snapshots stay immutable while polling encodes them outside
		// the job lock. SSE carries only the new batch, avoiding repeated data.
		batch.Items = append(append([]suggest.Item{}, previous.Items...), batch.Items...)
	}
	return &batch
}

func newReportID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func defaultScopeLabel(s suggest.Selection) string {
	if s.Library {
		return "Whole library"
	}
	if len(s.Playlists) == 1 {
		return "1 playlist"
	}
	if len(s.Playlists) > 1 {
		return fmt.Sprintf("%d playlists", len(s.Playlists))
	}
	if len(s.Tracks) == 1 {
		return "1 track"
	}
	return fmt.Sprintf("%d tracks", len(s.Tracks))
}

func loadSavedItems(existing *state.SuggestionReport) []suggest.Item {
	if existing == nil || len(existing.Items) == 0 {
		return []suggest.Item{}
	}
	var items []suggest.Item
	if json.Unmarshal(existing.Items, &items) != nil || items == nil {
		return []suggest.Item{}
	}
	return items
}

func mergeTrackIDs(existing, added []int64) []int64 {
	seen := make(map[int64]bool, len(existing)+len(added))
	out := make([]int64, 0, len(existing)+len(added))
	for _, id := range existing {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, id := range added {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func mergeSuggestionItems(existing, added []suggest.Item) []suggest.Item {
	index := make(map[int64]int, len(existing))
	out := make([]suggest.Item, 0, len(existing)+len(added))
	for _, item := range existing {
		index[item.ID] = len(out)
		out = append(out, item)
	}
	for _, item := range added {
		if pos, ok := index[item.ID]; ok {
			out[pos] = item
		} else {
			index[item.ID] = len(out)
			out = append(out, item)
		}
	}
	return out
}

func computeUnfinishedIDs(requested []int64, items []suggest.Item) []int64 {
	done := make(map[int64]bool, len(items))
	for _, item := range items {
		done[item.ID] = true
	}
	out := []int64{}
	for _, id := range requested {
		if !done[id] {
			out = append(out, id)
		}
	}
	return out
}

func countProposals(items []suggest.Item) int {
	n := 0
	for _, item := range items {
		if item.Suggestion != nil {
			n++
		}
	}
	return n
}
