package api

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/acquisition"
	"github.com/alexgorbatchev/engine-cli/internal/duplicate"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

type mixInspectParams struct {
	mixLookupParams
	WithPlan       bool   `json:"with_plan"`
	SelectionToken string `json:"selection_token"`
	CandidateURL   string `json:"candidate_url"`
}

func (p mixInspectParams) validate() error {
	if (p.SelectionToken == "") != (p.CandidateURL == "") || (!p.WithPlan && p.SelectionToken != "") {
		return fmt.Errorf("source selection requires with_plan, selection_token and candidate_url")
	}
	if p.WithPlan && p.AutoInstall {
		return fmt.Errorf("auto_install is unavailable during a mix plan review")
	}
	return p.mixLookupParams.validate()
}

type mixPlanSource struct {
	URL   string `json:"url,omitempty"`
	Title string `json:"title"`
	Site  string `json:"site,omitempty"`
}

type mixPlanMatch struct {
	duplicate.CollectionMatch
	Kind string `json:"kind"`
}

type mixPlanTrack struct {
	acquire.MixTrack
	Unidentified bool           `json:"unidentified"`
	Matches      []mixPlanMatch `json:"matches"`
}

type mixPlanReport struct {
	*acquire.MixResult
	Tracks    []mixPlanTrack `json:"tracks"`
	Source    mixPlanSource  `json:"source"`
	PlanToken string         `json:"plan_token"`
}

func (s *Server) inspectMix(ctx context.Context, p mixInspectParams) (any, error) {
	service := s.acquisitionService()
	request := acquisition.MixRequest{Query: p.Query, Options: p.options()}
	if !p.WithPlan {
		return service.InspectMix(ctx, request, false)
	}
	if p.SelectionToken != "" {
		if err := service.ValidateSelection(ctx, p.SelectionToken, "mix", request, p.CandidateURL); err != nil {
			return nil, err
		}
		request.Options.CandidateURL = p.CandidateURL
	}
	var collection *duplicate.CollectionIndex
	found, err := s.database(ctx, func(d *sql.DB) (any, error) {
		return duplicate.ReadCollectionIndex(ctx, d)
	})
	if err != nil && progress.ErrorCode(err) != "library_not_found" {
		return nil, err
	}
	if err == nil {
		collection = found.(*duplicate.CollectionIndex)
	}
	preview, err := service.PlanMix(ctx, request)
	if err != nil {
		return nil, err
	}
	result := preview.Result
	source := mixPlanSource{URL: result.SourceURL, Title: result.Title}
	if parsed, err := url.Parse(source.URL); err == nil {
		source.Site = strings.TrimPrefix(parsed.Hostname(), "www.")
	}
	report := mixPlanReport{
		MixResult: result,
		Tracks:    make([]mixPlanTrack, 0, len(result.Tracks)),
		Source:    source,
		PlanToken: preview.SelectionToken,
	}
	for _, track := range result.Tracks {
		entry := mixPlanTrack{MixTrack: track, Unidentified: unidentifiedMixTitle(track.Title), Matches: []mixPlanMatch{}}
		if collection != nil && !entry.Unidentified {
			for _, item := range collection.Match(track.Artist, track.Title, track.Duration) {
				kind := "possible"
				if item.SameLength && strings.EqualFold(item.Title, track.Title) {
					kind = "exact"
				}
				entry.Matches = append(entry.Matches, mixPlanMatch{CollectionMatch: item, Kind: kind})
			}
		}
		report.Tracks = append(report.Tracks, entry)
	}
	return report, nil
}

func unidentifiedMixTitle(text string) bool {
	switch strings.ToLower(strings.Trim(text, " \t\r\n?–—-")) {
	case "", "id", "unknown", "unidentified", "untitled":
		return true
	default:
		return false
	}
}
