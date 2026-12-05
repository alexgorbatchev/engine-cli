package api

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/acquisition"
	"github.com/alexgorbatchev/engine-cli/internal/duplicate"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/staging"
)

type fetchParams struct {
	SelectionToken     string  `json:"selection_token"`
	CandidateURL       string  `json:"candidate_url"`
	Query              string  `json:"query"`
	Sources            string  `json:"sources"`
	SkipVerify         bool    `json:"skip_verify"`
	SkipMetadata       bool    `json:"skip_metadata"`
	NoCache            bool    `json:"no_cache"`
	AutoInstall        bool    `json:"auto_install"`
	MinBandwidthKHz    float64 `json:"min_bandwidth_khz"`
	ConfirmFingerprint *bool   `json:"confirm_fingerprint"`
	JSRuntime          string  `json:"js_runtime"`
	Import             bool    `json:"import"`
	ToPlaylist         string  `json:"to_playlist"`
	// IfOwned decides an import whose download is already in the collection:
	// "stage" (the default) keeps it in Staging, "import" imports it anyway.
	IfOwned string `json:"if_owned"`
	importAnalysis
}

func (p fetchParams) options() acquire.TrackOptions {
	return acquire.TrackOptions{Sources: p.Sources, SkipVerify: p.SkipVerify, SkipMetadata: p.SkipMetadata, NoCache: p.NoCache, AutoInstall: p.AutoInstall, MinBandwidthKHz: p.MinBandwidthKHz, ConfirmFingerprint: p.ConfirmFingerprint, JSRuntime: p.JSRuntime}
}
func (p fetchParams) validate() error {
	if err := validateAcquisitionImport(p.Import, p.ToPlaylist, p.importAnalysis); err != nil {
		return err
	}
	if p.IfOwned != "" && p.IfOwned != "stage" && p.IfOwned != "import" {
		return fmt.Errorf("if_owned must be stage or import")
	}
	return p.options().Validate()
}
func (p fetchParams) operationEffect() string {
	if p.Import {
		return "collection"
	}
	return "staging"
}

type mixParams struct {
	PlanToken      string                    `json:"plan_token"`
	Tracks         []int                     `json:"tracks"`
	Owned          map[int]int64             `json:"owned"`
	Candidates     map[int]mixTrackCandidate `json:"candidates"`
	SelectionToken string                    `json:"selection_token"`
	CandidateURL   string                    `json:"candidate_url"`
	Query          string                    `json:"query"`
	Extractor      string                    `json:"extractor"`
	LLMProvider    string                    `json:"llm_provider"`
	LLMModel       string                    `json:"llm_model"`
	Sources        string                    `json:"sources"`
	NoCache        bool                      `json:"no_cache"`
	AutoInstall    bool                      `json:"auto_install"`
	SkipVerify     bool                      `json:"skip_verify"`
	SkipMetadata   bool                      `json:"skip_metadata"`
	Import         bool                      `json:"import"`
	ToPlaylist     string                    `json:"to_playlist"`
	importAnalysis
}

func (p mixParams) options() acquire.MixOptions {
	return acquire.MixOptions{Extractor: p.Extractor, LLMProvider: p.LLMProvider, LLMModel: p.LLMModel, Sources: p.Sources, NoCache: p.NoCache, AutoInstall: p.AutoInstall, SkipVerify: p.SkipVerify, SkipMetadata: p.SkipMetadata}
}
func (p mixParams) validate() error {
	if err := validateAcquisitionImport(p.Import, p.ToPlaylist, p.importAnalysis); err != nil {
		return err
	}
	if p.PlanToken == "" {
		if p.Tracks != nil || p.Owned != nil || p.Candidates != nil {
			return fmt.Errorf("tracks, owned and candidates require plan_token")
		}
		if strings.TrimSpace(p.Query) == "" {
			return fmt.Errorf("query is required")
		}
	} else {
		if len(p.Tracks) == 0 && len(p.Owned) == 0 {
			return fmt.Errorf("select at least one track to fetch or place from the mix plan")
		}
		if len(p.Owned) > 0 && (!p.Import || p.ToPlaylist == "") {
			return fmt.Errorf("placing collection tracks requires import and a destination playlist")
		}
		if p.SelectionToken != "" || p.CandidateURL != "" || p.AutoInstall {
			return fmt.Errorf("a mix plan already fixes the source and cannot install tools")
		}
	}
	return p.options().Validate()
}

func validateAcquisitionImport(importing bool, playlist string, analysis importAnalysis) error {
	if !importing && playlist != "" {
		return fmt.Errorf("to_playlist requires import")
	}
	if !importing && analysis.Analyze {
		return fmt.Errorf("analyze requires import")
	}
	return analysis.validate()
}

const acquisitionProgressEnd = 45

func (p importAnalysis) acquisitionProgress(ctx context.Context) context.Context {
	if p.Analyze {
		return progress.Range(ctx, 0, acquisitionProgressEnd)
	}
	return ctx
}
func (p mixParams) operationEffect() string {
	if p.Import {
		return "collection"
	}
	return "staging"
}

type trackLookupParams struct {
	Query              string  `json:"query"`
	Sources            string  `json:"sources"`
	SkipVerify         bool    `json:"skip_verify"`
	SkipMetadata       bool    `json:"skip_metadata"`
	NoCache            bool    `json:"no_cache"`
	AutoInstall        bool    `json:"auto_install"`
	MinBandwidthKHz    float64 `json:"min_bandwidth_khz"`
	ConfirmFingerprint *bool   `json:"confirm_fingerprint"`
	JSRuntime          string  `json:"js_runtime"`
}

func (p trackLookupParams) options() acquire.TrackOptions {
	return acquire.TrackOptions{Sources: p.Sources, SkipVerify: p.SkipVerify, SkipMetadata: p.SkipMetadata, NoCache: p.NoCache, AutoInstall: p.AutoInstall, MinBandwidthKHz: p.MinBandwidthKHz, ConfirmFingerprint: p.ConfirmFingerprint, JSRuntime: p.JSRuntime}
}
func (p trackLookupParams) validate() error { return p.options().Validate() }

type mixLookupParams struct {
	Query        string `json:"query"`
	Extractor    string `json:"extractor"`
	LLMProvider  string `json:"llm_provider"`
	LLMModel     string `json:"llm_model"`
	Sources      string `json:"sources"`
	NoCache      bool   `json:"no_cache"`
	AutoInstall  bool   `json:"auto_install"`
	SkipVerify   bool   `json:"skip_verify"`
	SkipMetadata bool   `json:"skip_metadata"`
}

func (p mixLookupParams) options() acquire.MixOptions {
	return acquire.MixOptions{Extractor: p.Extractor, LLMProvider: p.LLMProvider, LLMModel: p.LLMModel, Sources: p.Sources, NoCache: p.NoCache, AutoInstall: p.AutoInstall, SkipVerify: p.SkipVerify, SkipMetadata: p.SkipMetadata}
}
func (p mixLookupParams) validate() error { return p.options().Validate() }

func (s *Server) acquisitionService() acquisition.Service {
	return acquisition.Service{Library: s.config.LibraryDir, Client: s.toolClient()}
}
func (s *Server) acquisitionOperations() []operation {
	return []operation{
		defineEffect("track.candidates", "read", []string{"query"}, func(ctx context.Context, p trackLookupParams) (any, error) {
			r, err := s.acquisitionService().TrackCandidates(ctx, acquisition.TrackRequest{Query: p.Query, Options: p.options()})
			if err != nil {
				return nil, err
			}
			matches := candidateMatches{query: []duplicate.CollectionMatch{}, candidates: map[string][]duplicate.CollectionMatch{}}
			matched, err := s.database(ctx, func(d *sql.DB) (any, error) {
				return matchCandidates(ctx, d, p.Query, r.Result.Candidates)
			})
			// A library folder without a collection yet holds nothing to match.
			if err != nil && progress.ErrorCode(err) != "library_not_found" {
				return nil, err
			}
			if err == nil {
				matches = matched.(candidateMatches)
			}
			return map[string]any{"selection_token": r.SelectionToken, "result": r.Result, "parameters": p, "collection_matches": matches.query, "candidate_matches": matches.candidates}, nil
		}),
		defineEffect("track.fetch", "staging", []string{"query"}, func(ctx context.Context, p fetchParams) (any, error) {
			request := acquisition.TrackRequest{Query: p.Query, Options: p.options()}
			if p.SelectionToken != "" || p.CandidateURL != "" {
				if err := s.acquisitionService().ValidateSelection(ctx, p.SelectionToken, "track", request, p.CandidateURL); err != nil {
					return nil, err
				}
				request.Options.CandidateURL = p.CandidateURL
			}
			r, err := s.acquisitionService().FetchTrack(p.acquisitionProgress(ctx), request)
			if err != nil || !p.Import || r.Item.Status != "ready" {
				return r, err
			}
			if p.IfOwned != "import" {
				owned, err := s.ownedCopies(ctx, r)
				if err != nil {
					return r, err
				}
				if len(owned) > 0 {
					// The download stays staged; its history records only the staged files.
					history.LeaveCollection(ctx)
					return map[string]any{"acquisition": r, "import_withheld": map[string]any{"reason": "in_collection", "matches": owned}}, nil
				}
			}
			return s.importAcquisition(ctx, r.Item.ID, p.ToPlaylist, p.importAnalysis, r)
		}),
		defineEffect("mix.inspect", "read", []string{"query"}, s.inspectMix),
		defineEffect("mix.candidates", "read", []string{"query"}, func(ctx context.Context, p mixLookupParams) (any, error) {
			r, err := s.acquisitionService().MixCandidates(ctx, acquisition.MixRequest{Query: p.Query, Options: p.options()})
			if err != nil {
				return nil, err
			}
			return map[string]any{"selection_token": r.SelectionToken, "result": r.Result, "parameters": p}, nil
		}),
		defineBound("mix.fetch", "staging", nil, s.prepareReviewedMix, func(ctx context.Context, p mixParams) (any, error) {
			if p.PlanToken != "" {
				return s.fetchMixPlan(ctx, p)
			}
			request := acquisition.MixRequest{Query: p.Query, Options: p.options()}
			if p.SelectionToken != "" || p.CandidateURL != "" {
				if err := s.acquisitionService().ValidateSelection(ctx, p.SelectionToken, "mix", request, p.CandidateURL); err != nil {
					return nil, err
				}
				request.Options.CandidateURL = p.CandidateURL
			}
			r, err := s.acquisitionService().FetchMix(p.acquisitionProgress(ctx), request)
			if err != nil || !p.Import {
				return r, err
			}
			return s.importAcquisition(ctx, r.Item.ID, p.ToPlaylist, p.importAnalysis, r)
		}),
	}
}

type candidateMatches struct {
	query      []duplicate.CollectionMatch
	candidates map[string][]duplicate.CollectionMatch
}

// matchCandidates reports the collection tracks a search names and, by
// candidate URL, those each candidate matches. A candidate title without
// "Artist - Title" takes its artist from the channel or uploader.
func matchCandidates(ctx context.Context, d *sql.DB, query string, candidates []acquire.Candidate) (candidateMatches, error) {
	index, err := duplicate.ReadCollectionIndex(ctx, d)
	if err != nil {
		return candidateMatches{}, err
	}
	result := candidateMatches{query: index.MatchQuery(query), candidates: map[string][]duplicate.CollectionMatch{}}
	for _, candidate := range candidates {
		artist, title := duplicate.SplitArtistTitle(candidate.Title)
		if artist == "" {
			artist = strings.TrimSuffix(cmp.Or(candidate.Channel, candidate.Uploader), " - Topic")
		}
		if matches := index.Match(artist, title, candidate.Duration); len(matches) > 0 && candidate.WebpageURL != "" {
			result.candidates[candidate.WebpageURL] = matches
		}
	}
	return result, nil
}

// ownedCopies returns the collection tracks a finished download already is:
// the same artist and title, versions in parentheses aside, and a decoded
// length within the same-length tolerance. Another edit of the title, with
// another length, is not an owned copy.
func (s *Server) ownedCopies(ctx context.Context, r *acquisition.TrackReport) ([]duplicate.CollectionMatch, error) {
	matched, err := s.database(ctx, func(d *sql.DB) (any, error) {
		index, err := duplicate.ReadCollectionIndex(ctx, d)
		if err != nil {
			return nil, err
		}
		return matchingDownload(index, r), nil
	})
	if err != nil {
		return nil, err
	}
	return matched.([]duplicate.CollectionMatch), nil
}

func matchingDownload(index *duplicate.CollectionIndex, r *acquisition.TrackReport) []duplicate.CollectionMatch {
	artist, title := r.Item.Artist, r.Item.Title
	duration := 0.0
	if r.Result != nil {
		if r.Result.Metadata != nil {
			artist, title = cmp.Or(r.Result.Metadata.Artist, artist), cmp.Or(r.Result.Metadata.Title, title)
		}
		if r.Result.Verification != nil {
			duration = r.Result.Verification.DurationSeconds
		}
	}
	owned := []duplicate.CollectionMatch{}
	for _, match := range index.Match(artist, title, duration) {
		if match.SameLength {
			owned = append(owned, match)
		}
	}
	return owned
}

func (s *Server) importAcquisition(ctx context.Context, id, playlist string, analysis importAnalysis, result any) (any, error) {
	if analysis.Analyze {
		ctx = progress.Range(ctx, acquisitionProgressEnd, 100)
	}
	imported, err := s.importStagedTracks(ctx, staging.New(s.config.LibraryDir), staging.ImportOptions{
		IDs: []string{id}, ToPlaylist: playlist, Runner: s.config.ToolRunner,
	}, analysis)
	return map[string]any{"acquisition": result, "import": imported}, err
}
