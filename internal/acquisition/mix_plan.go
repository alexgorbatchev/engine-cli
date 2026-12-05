package acquisition

import (
	"cmp"
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

var mixListMarker = regexp.MustCompile(`^\s*(?:#\s*\d+[.):]?\s+|#\s+|\d+[.):]\s+|[-*•]\s+)`)

// PlanMix retains the extracted tracklist for a later fetch on this library.
// A dry-run cannot create staged items, undo history or library changes.
func (s Service) PlanMix(ctx context.Context, request MixRequest) (*Selection[*acquire.MixResult], error) {
	result, err := s.InspectMix(ctx, request, false)
	if result != nil && result.ErrorCode == "mix_tracklist_unavailable" {
		return nil, selectionError("mix_tracklist_unavailable", "No tracklist found for this mix")
	}
	if err != nil {
		return nil, err
	}
	if len(result.Tracks) == 0 && len(result.Skipped) == 0 {
		return nil, selectionError("mix_tracklist_unavailable", "No tracklist found for this mix")
	}
	result.Title = cmp.Or(strings.TrimSpace(result.Title), request.Query)
	seen := make(map[int]bool, len(result.Tracks))
	for i := range result.Tracks {
		track := &result.Tracks[i]
		if track.Index < 1 || seen[track.Index] {
			return nil, selectionError("mix_tracklist_unavailable", "The mix did not return unique track positions")
		}
		seen[track.Index] = true
		track.Artist = strings.TrimSpace(mixListMarker.ReplaceAllString(track.Artist, ""))
		track.Title = strings.TrimSpace(track.Title)
		track.OutputFile = ""
	}
	slices.SortFunc(result.Tracks, func(a, b acquire.MixTrack) int { return cmp.Compare(a.Index, b.Index) })
	token, err := s.writeSelection(ctx, "mix.plan", request, nil, result)
	if err != nil {
		return nil, err
	}
	return &Selection[*acquire.MixResult]{SelectionToken: token, Result: result}, nil
}

// MixPlan returns the retained request and rows, with an explicit stale-plan
// code if the client needs to show the tracklist again.
func (s Service) MixPlan(ctx context.Context, token string) (MixRequest, *acquire.MixResult, error) {
	record, err := s.readSelection(ctx, token)
	switch progress.ErrorCode(err) {
	case "invalid_selection_token", "selection_expired":
		return MixRequest{}, nil, selectionError("mix_fetch_plan_stale", "Show the mix tracklist again before fetching")
	}
	if err != nil {
		return MixRequest{}, nil, err
	}
	var request MixRequest
	if record.Kind != "mix.plan" || record.Plan == nil || json.Unmarshal(record.Request, &request) != nil {
		return MixRequest{}, nil, selectionError("mix_fetch_plan_stale", "Show the mix tracklist again before fetching")
	}
	return request, record.Plan, nil
}
