package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/acquisition"
	"github.com/alexgorbatchev/engine-cli/internal/duplicate"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/staging"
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

func (s *Server) fetchMixPlan(ctx context.Context, p mixParams) (any, error) {
	service := s.acquisitionService()
	request, mix, err := service.MixPlan(ctx, p.PlanToken)
	if err != nil {
		return nil, err
	}
	if p.Query != "" && p.Query != request.Query {
		return nil, mixPlanSelectionError("the query changed after the tracklist was reviewed")
	}
	selected := make(map[int]bool, len(p.Tracks))
	for _, index := range p.Tracks {
		if index <= 0 || selected[index] {
			return nil, mixPlanSelectionError("select each mix position only once")
		}
		selected[index] = true
	}
	opts := acquire.TrackOptions{Sources: request.Options.Sources, NoCache: request.Options.NoCache,
		SkipVerify: request.Options.SkipVerify, SkipMetadata: request.Options.SkipMetadata}
	downloads := make([]acquisition.MixDownload, 0, len(selected))
	for _, track := range mix.Tracks {
		if !selected[track.Index] {
			continue
		}
		if unidentifiedMixTitle(track.Title) {
			return nil, mixPlanSelectionError("an unidentified track needs a source before it can be fetched")
		}
		query := track.Title
		if track.Artist != "" {
			query = track.Artist + " - " + track.Title
		}
		downloads = append(downloads, acquisition.MixDownload{Track: track, Request: acquisition.TrackRequest{Query: query, Options: opts}})
	}
	if len(downloads) != len(selected) {
		return nil, mixPlanSelectionError("a selected position is missing from the reviewed tracklist")
	}
	report, err := service.DownloadMixSelection(p.acquisitionProgress(ctx), mix, downloads)
	if err != nil || !p.Import {
		return report, err
	}
	return s.importReviewedMix(ctx, p, report)
}

func (s *Server) importReviewedMix(ctx context.Context, p mixParams, report *acquisition.ReviewedMixReport) (any, error) {
	found, err := s.database(ctx, func(d *sql.DB) (any, error) {
		return duplicate.ReadCollectionIndex(ctx, d)
	})
	if err != nil {
		return report, err
	}
	collection := found.(*duplicate.CollectionIndex)
	ids := make([]string, 0, len(report.Tracks))
	byID := make(map[string]*acquisition.MixDownloadResult, len(report.Tracks))
	for i := range report.Tracks {
		row := &report.Tracks[i]
		if row.Status != "staged" {
			continue
		}
		if matches := matchingDownload(collection, row.Report); len(matches) != 0 {
			row.Status, row.Matches = "held", matches
			continue
		}
		ids = append(ids, row.StagedID)
		byID[row.StagedID] = row
	}
	if len(ids) == 0 {
		history.LeaveCollection(ctx)
		return report, nil
	}
	if p.Analyze {
		ctx = progress.Range(ctx, acquisitionProgressEnd, 100)
	}
	store := staging.New(s.config.LibraryDir)
	value, err := s.importStagedTracks(ctx, store, staging.ImportOptions{
		IDs: ids, ToPlaylist: p.ToPlaylist, Runner: s.config.ToolRunner,
	}, p.importAnalysis)
	if imported, ok := value.(*staging.ImportReport); ok && imported != nil {
		for _, item := range imported.Imported {
			row := byID[item.ID]
			row.Status, row.TrackID = "imported", item.TrackID
		}
		for _, failure := range imported.Failed {
			row := byID[failure.ID]
			if row.TrackID == 0 {
				row.Status = "failed"
			}
			row.ErrorCode = failure.ErrorCode
		}
	}
	if err == nil {
		// The import selects individual children because held downloads must stay in Staging.
		remaining, inspectErr := store.Inspect(ctx, report.Item.ID)
		if inspectErr != nil {
			return report, inspectErr
		}
		if len(remaining.Items) == 0 {
			_, err = store.Remove(ctx, []string{report.Item.ID})
		}
	}
	return report, err
}

func mixPlanSelectionError(message string) error {
	return &progress.Error{Code: "mix_plan_selection_invalid", Cause: errors.New(message)}
}
