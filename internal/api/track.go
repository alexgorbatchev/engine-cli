package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/artwork"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/details"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/track"
)

type addTrackParams struct {
	Paths      []string `json:"paths"`
	ToPlaylist string   `json:"to_playlist"`
	Move       bool     `json:"move"`
	importAnalysis
}

// importAnalysis analyzes BPM, key, and beat grid of the tracks an import adds.
type importAnalysis struct {
	Analyze  bool   `json:"analyze"`
	BPMRange string `json:"bpm_range"`
}

func (p importAnalysis) validate() error {
	if !p.Analyze {
		if p.BPMRange != "" {
			return fmt.Errorf("choose analyze to use a BPM range")
		}
		return nil
	}
	return track.AnalysisSelection{BPM: true, BPMRange: p.BPMRange}.Validate()
}

// importProgress leaves the second half of an analyzing import's progress to its analysis.
func (p importAnalysis) importProgress(ctx context.Context) context.Context {
	if p.Analyze {
		return progress.Range(ctx, 0, 50)
	}
	return ctx
}

type removeTrackParams struct {
	Tracks     []string `json:"tracks"`
	DeleteFile bool     `json:"delete_file"`
	DryRun     bool     `json:"dry_run"`
	PlanToken  string   `json:"plan_token"`
}

func (p removeTrackParams) operationPreview() bool        { return p.DryRun }
func (p removeTrackParams) operationCollectionRead() bool { return p.DryRun }

func (p removeTrackParams) validate() error {
	if !p.DeleteFile && (p.DryRun || p.PlanToken != "") {
		return fmt.Errorf("a removal review requires delete_file")
	}
	if p.DryRun && p.PlanToken != "" {
		return fmt.Errorf("a removal preview does not take a plan token")
	}
	return nil
}

type moveTrackParams struct {
	Identifier  string `json:"identifier"`
	Destination string `json:"destination"`
	DryRun      bool   `json:"dry_run"`
	PlanToken   string `json:"plan_token"`
}

func (p moveTrackParams) operationPreview() bool { return p.DryRun }

type relocateParams struct {
	From        string   `json:"from"`
	To          string   `json:"to"`
	SearchRoot  string   `json:"search_root"`
	Identifiers []string `json:"identifiers"`
	Exclude     []string `json:"exclude"`
	Include     []string `json:"include"`
	DryRun      bool     `json:"dry_run"`
	PlanToken   string   `json:"plan_token"`
}

func (p relocateParams) operationPreview() bool { return p.DryRun }

func (p relocateParams) validate() error {
	if strings.TrimSpace(p.SearchRoot) != "" {
		return nil
	}
	if strings.TrimSpace(p.From) == "" {
		return fmt.Errorf("from is required unless search_root is set")
	}
	if strings.TrimSpace(p.To) == "" {
		return fmt.Errorf("to is required unless search_root is set")
	}
	return nil
}

type artworkNormalizeParams struct {
	Exclude   []string `json:"exclude"`
	DryRun    bool     `json:"dry_run"`
	PlanToken string   `json:"plan_token"`
}

func (p artworkNormalizeParams) operationPreview() bool { return p.DryRun }

type upgradeParams struct {
	DryRun             bool    `json:"dry_run"`
	PlanToken          string  `json:"plan_token"`
	StagingID          string  `json:"staging_id"`
	SelectionToken     string  `json:"selection_token"`
	CandidateURL       string  `json:"candidate_url"`
	Sources            string  `json:"sources"`
	SkipVerify         bool    `json:"skip_verify"`
	SkipMetadata       bool    `json:"skip_metadata"`
	NoCache            bool    `json:"no_cache"`
	AutoInstall        bool    `json:"auto_install"`
	MinBandwidthKHz    float64 `json:"min_bandwidth_khz"`
	ConfirmFingerprint *bool   `json:"confirm_fingerprint"`
	JSRuntime          string  `json:"js_runtime"`
	Identifier         string  `json:"identifier"`
	Query              string  `json:"query"`
	KeepTiming         bool    `json:"keep_timing"`
	ClearTiming        bool    `json:"clear_timing"`
}

type metadataParams track.MetadataEdit

func (p metadataParams) validate() error { return track.MetadataEdit(p).Validate() }

type batchMetadataParams track.BatchMetadataEdit

func (p batchMetadataParams) validate() error               { return track.BatchMetadataEdit(p).Validate() }
func (p batchMetadataParams) operationPreview() bool        { return p.DryRun }
func (p batchMetadataParams) operationCollectionRead() bool { return p.DryRun }

func (p addTrackParams) validate() error { return p.importAnalysis.validate() }

func (p upgradeParams) validate() error {
	if p.KeepTiming && p.ClearTiming {
		return fmt.Errorf("choose keep_timing or clear_timing, not both")
	}
	if p.DryRun && (p.AutoInstall || p.PlanToken != "" || p.SkipVerify) {
		return fmt.Errorf("prepare a verified replacement without auto_install, skip_verify or plan_token")
	}
	if p.StagingID != "" && (!p.DryRun || p.Query != "" || p.CandidateURL != "" || p.SelectionToken != "") {
		return fmt.Errorf("prepare one staged or online replacement")
	}
	if p.DryRun && p.StagingID == "" && (p.SelectionToken == "" || p.CandidateURL == "") {
		return fmt.Errorf("prepare a staged item or a specifically selected online candidate")
	}
	if p.PlanToken != "" && (p.Query != "" || p.CandidateURL != "" || p.SelectionToken != "" || p.acquisitionOptions() != (acquire.TrackOptions{})) {
		return fmt.Errorf("applying a prepared upgrade only accepts the reviewed source and timing choice")
	}
	return p.acquisitionOptions().Validate()
}

func (p upgradeParams) operationPreview() bool { return p.DryRun }

func (p upgradeParams) acquisitionOptions() acquire.TrackOptions {
	return acquire.TrackOptions{Sources: p.Sources, SkipVerify: p.SkipVerify, SkipMetadata: p.SkipMetadata, NoCache: p.NoCache, AutoInstall: p.AutoInstall, MinBandwidthKHz: p.MinBandwidthKHz, ConfirmFingerprint: p.ConfirmFingerprint, JSRuntime: p.JSRuntime}
}

func (s *Server) trackOperations() []operation {
	return []operation{
		s.findReplaceOperation(),
		s.genreMergeOperation(),
		s.capitalizationOperation(),
		s.batchTransformOperation(),
		s.suggestionOperation(),
		s.lookupTagsOperation(),
		s.applyLookupTagsOperation(),
		s.detailOperation("track"),
		s.batchMetadataOperation(),
		s.albumArtworkOperation(),
		define("track.update", true, []string{"identifier"}, func(ctx context.Context, p metadataParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				id, err := track.EditMetadata(ctx, d, track.MetadataEdit(p), s.config.ArtworkRunner)
				if err != nil {
					return nil, err
				}
				if p.RatingStars != nil {
					if err := s.reconcileTagPlaylists(ctx, d); err != nil {
						return nil, err
					}
				}
				return changedTrack{TrackID: id}, nil
			})
		}),
		defineCollectionRead("track.list", nil, func(ctx context.Context, _ emptyParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				tracks, err := db.GetAllTracks(ctx, d)
				if err != nil {
					return nil, err
				}
				all := make([]*db.Track, len(tracks))
				for i := range tracks {
					all[i] = &tracks[i]
				}
				history, err := s.playHistory(ctx, d)
				if err != nil {
					return nil, err
				}
				listed, err := details.Tracks(ctx, d, history, all...)
				if err != nil {
					return nil, err
				}
				s.attachQuality(listed...)
				return listed, nil
			})
		}),
		define("track.add", true, []string{"paths"}, func(ctx context.Context, p addTrackParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				added, err := batch(p.importProgress(ctx), "track.add", p.Paths, func(ctx context.Context, path string) (addedTrack, error) {
					r, err := track.AddTrack(ctx, d, s.config.LibraryDir, path, p.ToPlaylist, p.Move)
					if err != nil {
						return addedTrack{}, err
					}
					return newAddedTrack(r), nil
				})
				if err != nil || !p.Analyze {
					return added, err
				}
				ids := make([]int64, len(added))
				for i, a := range added {
					ids[i] = a.TrackID
				}
				analyzed, analysisErr := s.analyzeImports(ctx, d, ids, p.BPMRange)
				for i := range added {
					if outcome, ok := analyzed[added[i].TrackID]; ok {
						added[i].Analysis = &outcome
					}
				}
				// Imports stay committed when analysis stops early, so report them with the error.
				return added, analysisErr
			})
		}),
		define("track.rm", true, []string{"tracks"}, func(ctx context.Context, p removeTrackParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				remover, err := track.NewRemover(ctx, d, s.config.LibraryDir, p.DeleteFile, s.knownMedia)
				if err != nil {
					return nil, err
				}
				if p.DryRun || p.PlanToken != "" {
					preview, err := remover.Preview(ctx, p.Tracks, p.PlanToken)
					if err != nil || p.DryRun {
						return preview, err
					}
					if preview.PlanToken != p.PlanToken {
						return nil, &progress.Error{Code: "remove_plan_stale", Cause: errors.New("the tracks or their audio files changed since removal was reviewed")}
					}
				}
				removed, err := batch(ctx, "track.rm", p.Tracks, remover.Remove)
				remover.Finish(ctx)
				return removed, err
			})
		}),
		defineChecked("track.move", "collection", []string{"identifier", "destination"}, s.checkMove, func(ctx context.Context, p moveTrackParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				if p.DryRun {
					return track.PlanMove(ctx, d, s.config.LibraryDir, p.Identifier, p.Destination, s.sharedLookup)
				}
				t, err := track.MoveTrackFile(ctx, d, s.config.LibraryDir, p.Identifier, p.Destination)
				if err != nil {
					return nil, err
				}
				return movedTrack{TrackID: t.ID, Path: t.PathString()}, nil
			})
		}),
		define("track.relocate", true, nil, func(ctx context.Context, p relocateParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				opts := track.RelocateOptions{
					From:        p.From,
					To:          p.To,
					SearchRoot:  p.SearchRoot,
					Identifiers: p.Identifiers,
					Exclude:     p.Exclude,
					Include:     p.Include,
					DryRun:      p.DryRun,
					PlanToken:   p.PlanToken,
				}
				if p.DryRun {
					return track.PlanRelocate(ctx, d, s.config.LibraryDir, opts)
				}
				if p.PlanToken != "" || strings.TrimSpace(p.SearchRoot) != "" || len(p.Identifiers) > 0 || len(p.Exclude) > 0 || len(p.Include) > 0 {
					return track.ApplyRelocate(ctx, d, s.config.LibraryDir, opts)
				}
				n, err := track.RelocateTracks(ctx, d, p.From, p.To)
				return map[string]int{"updated": n}, err
			})
		}),
		s.upgradeOperation(),
		define("track.artwork.normalize", true, nil, func(ctx context.Context, p artworkNormalizeParams) (any, error) {
			return s.database(ctx, func(d *sql.DB) (any, error) {
				artDir := filepath.Join(s.config.LibraryDir, "Artwork")
				opts := artwork.NormalizeOptions{
					Exclude:   p.Exclude,
					DryRun:    p.DryRun,
					PlanToken: p.PlanToken,
				}
				if p.DryRun {
					return artwork.PlanNormalize(ctx, d, artDir, opts)
				}
				if p.PlanToken != "" || len(p.Exclude) > 0 {
					return artwork.ApplyNormalize(ctx, d, artDir, opts)
				}
				return artwork.NormalizeArtwork(ctx, d, s.config.LibraryDir, artDir)
			})
		}),
	}
}
