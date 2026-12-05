package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/acquisition"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/duplicate"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/playlist"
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

type mixTrackCandidate struct {
	SelectionToken string `json:"selection_token"`
	URL            string `json:"candidate_url"`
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
	mix, downloads, err := s.mixPlanDownloads(ctx, p)
	if err != nil {
		return nil, err
	}
	if !p.Import {
		return s.acquisitionService().DownloadMixSelection(ctx, mix, downloads)
	}
	return s.applyReviewedMix(ctx, p, mix, &acquisition.ReviewedMixReport{}, 0)
}

func (s *Server) prepareReviewedMix(p mixParams, bound *boundOperation) {
	if p.PlanToken == "" || !p.Import || len(p.Tracks) == 0 {
		return
	}
	var mix *acquire.MixResult
	var report *acquisition.ReviewedMixReport
	var playlistID int64
	bound.prepare = func(ctx context.Context) (any, error) {
		var downloads []acquisition.MixDownload
		var err error
		mix, downloads, err = s.mixPlanDownloads(ctx, p)
		if err != nil {
			return nil, err
		}
		if err := s.writeGuard(ctx); err != nil {
			return nil, err
		}
		if p.ToPlaylist != "" {
			if err := s.collection.Acquire(ctx, 1); err != nil {
				return nil, err
			}
			placement, err := s.reviewedMixPlacement(ctx, p, mix)
			s.collection.Release(1)
			if err != nil {
				return nil, err
			}
			playlistID = placement.PlaylistID
		}
		// Downloaded files precede the collection snapshot. Undo of the import
		// restores them to Staging, even when the collection closed mid-download.
		report, err = s.acquisitionService().DownloadMixSelection(progress.Range(ctx, 0, acquisitionProgressEnd), mix, downloads)
		if err != nil {
			return report, err
		}
		progress.Stage(ctx, "mix.waiting", acquisitionProgressEnd)
		return report, nil
	}
	bound.run = func(ctx context.Context) (any, error) {
		return s.applyReviewedMix(ctx, p, mix, report, playlistID)
	}
}

func (s *Server) mixPlanDownloads(ctx context.Context, p mixParams) (*acquire.MixResult, []acquisition.MixDownload, error) {
	service := s.acquisitionService()
	request, mix, err := service.MixPlan(ctx, p.PlanToken)
	if err != nil {
		return nil, nil, err
	}
	if p.Query != "" && p.Query != request.Query {
		return nil, nil, mixPlanSelectionError("the query changed after the tracklist was reviewed")
	}
	selected := make(map[int]bool, len(p.Tracks))
	for _, index := range p.Tracks {
		_, placing := p.Owned[index]
		if index <= 0 || selected[index] || placing {
			return nil, nil, mixPlanSelectionError("select each mix position for either fetching or placement")
		}
		selected[index] = true
	}
	for index := range p.Candidates {
		if !selected[index] {
			return nil, nil, mixPlanSelectionError("a retry source must target a position selected for fetching")
		}
	}
	opts := acquire.TrackOptions{Sources: request.Options.Sources, NoCache: request.Options.NoCache,
		SkipVerify: request.Options.SkipVerify, SkipMetadata: request.Options.SkipMetadata}
	downloads := make([]acquisition.MixDownload, 0, len(selected))
	for _, track := range mix.Tracks {
		if !selected[track.Index] {
			continue
		}
		if unidentifiedMixTitle(track.Title) {
			return nil, nil, mixPlanSelectionError("an unidentified track needs a source before it can be fetched")
		}
		query := track.Title
		if track.Artist != "" {
			query = track.Artist + " - " + track.Title
		}
		request := acquisition.TrackRequest{Query: query, Options: opts}
		if source, ok := p.Candidates[track.Index]; ok {
			if err := service.ValidateSelection(ctx, source.SelectionToken, "track", request, source.URL); err != nil {
				return nil, nil, err
			}
			request.Options.CandidateURL = source.URL
		}
		downloads = append(downloads, acquisition.MixDownload{Track: track, Request: request})
	}
	if len(downloads) != len(selected) {
		return nil, nil, mixPlanSelectionError("a selected position is missing from the reviewed tracklist")
	}
	return mix, downloads, nil
}

func (s *Server) applyReviewedMix(ctx context.Context, p mixParams, mix *acquire.MixResult, report *acquisition.ReviewedMixReport, playlistID int64) (any, error) {
	placement, err := s.reviewedMixPlacement(ctx, p, mix)
	if err != nil {
		return report, err
	}
	if playlistID > 0 && playlistID != placement.PlaylistID {
		return report, mixPlanSelectionError("the destination playlist changed while downloading")
	}
	if err := ctx.Err(); err != nil {
		return report, err
	}
	progress.Stage(ctx, "mix.import", acquisitionProgressEnd)
	commitCtx := context.WithoutCancel(ctx)
	if report.Item != nil {
		importCtx := progress.Range(commitCtx, acquisitionProgressEnd, 75)
		if err := s.importReviewedMix(importCtx, p, report); err != nil {
			return report, err
		}
	}
	report.Tracks = append(report.Tracks, placement.Tracks...)
	slices.SortFunc(report.Tracks, func(a, b acquisition.MixDownloadResult) int { return a.Index - b.Index })
	ids := make([]int64, 0, len(report.Tracks))
	for _, row := range report.Tracks {
		if row.TrackID > 0 {
			ids = append(ids, row.TrackID)
		}
	}
	if placement.PlaylistID != 0 && len(ids) != 0 {
		_, err = s.database(commitCtx, func(d *sql.DB) (any, error) {
			return nil, playlist.AppendOrdered(commitCtx, d, placement.PlaylistID, ids)
		})
		if err != nil {
			return report, err
		}
		report.PlaylistID = placement.PlaylistID
		for i := range report.Tracks {
			if report.Tracks[i].Status == "collection" {
				report.Tracks[i].Status = "placed"
			}
		}
	}
	if !p.Analyze {
		return report, nil
	}
	return report, s.analyzeReviewedMix(commitCtx, p.BPMRange, report)
}

func (s *Server) reviewedMixPlacement(ctx context.Context, p mixParams, mix *acquire.MixResult) (*acquisition.ReviewedMixReport, error) {
	result := &acquisition.ReviewedMixReport{}
	if p.ToPlaylist == "" {
		return result, nil
	}
	_, err := s.database(ctx, func(d *sql.DB) (any, error) {
		target, err := db.FindPlaylist(ctx, d, p.ToPlaylist)
		if err != nil {
			return nil, err
		}
		if target == nil {
			return nil, mixPlanSelectionError("the destination playlist no longer exists")
		}
		result.PlaylistID = target.ID
		if len(p.Owned) == 0 {
			return nil, nil
		}
		collection, err := duplicate.ReadCollectionIndex(ctx, d)
		if err != nil {
			return nil, err
		}
		for _, track := range mix.Tracks {
			id, selected := p.Owned[track.Index]
			if !selected {
				continue
			}
			matches := collection.Match(track.Artist, track.Title, track.Duration)
			isCurrent := slices.ContainsFunc(matches, func(match duplicate.CollectionMatch) bool { return match.TrackID == id })
			if unidentifiedMixTitle(track.Title) || !isCurrent {
				return nil, mixPlanSelectionError("a collection match changed after the tracklist was reviewed")
			}
			result.Tracks = append(result.Tracks, acquisition.MixDownloadResult{
				Index: track.Index, Artist: track.Artist, Title: track.Title, Status: "collection", TrackID: id,
			})
		}
		if len(result.Tracks) != len(p.Owned) {
			return nil, mixPlanSelectionError("a placement is missing from the reviewed tracklist")
		}
		return nil, nil
	})
	return result, err
}

func (s *Server) importReviewedMix(ctx context.Context, p mixParams, report *acquisition.ReviewedMixReport) error {
	found, err := s.database(ctx, func(d *sql.DB) (any, error) {
		return duplicate.ReadCollectionIndex(ctx, d)
	})
	if err != nil {
		return err
	}
	collection := found.(*duplicate.CollectionIndex)
	store := staging.New(s.config.LibraryDir)
	ids := make([]string, 0, len(report.Tracks))
	byID := make(map[string]*acquisition.MixDownloadResult, len(report.Tracks))
	for i := range report.Tracks {
		row := &report.Tracks[i]
		if row.Status != "staged" {
			continue
		}
		current, err := store.Inspect(ctx, row.StagedID)
		if err != nil || current.Status != "ready" || current.AudioPath != row.Report.Item.AudioPath ||
			current.Title != row.Report.Item.Title || current.Artist != row.Report.Item.Artist {
			row.Status, row.ErrorCode = "failed", "staging_import_stale"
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
		if len(p.Owned) == 0 {
			history.LeaveCollection(ctx)
		}
		return nil
	}
	value, err := s.importStagedTracks(ctx, store, staging.ImportOptions{
		IDs: ids, Runner: s.config.ToolRunner,
	}, importAnalysis{})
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
			return inspectErr
		}
		if len(remaining.Items) == 0 {
			_, err = store.Remove(ctx, []string{report.Item.ID})
		}
	}
	return err
}

func (s *Server) analyzeReviewedMix(ctx context.Context, bpmRange string, report *acquisition.ReviewedMixReport) error {
	var ids []int64
	for _, row := range report.Tracks {
		if row.Status == "imported" {
			ids = append(ids, row.TrackID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	progress.Stage(ctx, "mix.analyze", 75)
	ctx = progress.Range(ctx, 75, 100)
	_, err := s.database(ctx, func(d *sql.DB) (any, error) {
		return s.analyzeImports(ctx, d, ids, bpmRange)
	})
	return err
}

func mixPlanSelectionError(message string) error {
	return &progress.Error{Code: "mix_plan_selection_invalid", Cause: errors.New(message)}
}
