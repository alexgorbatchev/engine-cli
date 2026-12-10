package api

import "github.com/alexgorbatchev/engine-cli/internal/track"

// Mutation results report what the operation changed, using values the
// operation already holds. Consumers read changed entities separately, so a
// committed change is never reported as failed because a follow-up read failed.

type changedTrack struct {
	TrackID int64 `json:"track_id"`
}

type movedTrack struct {
	TrackID int64  `json:"track_id"`
	Path    string `json:"path"`
}

type addedTrack struct {
	TrackID    int64                `json:"track_id"`
	Path       string               `json:"path"`
	PlaylistID int64                `json:"playlist_id,omitempty"`
	Moved      bool                 `json:"moved"`
	Analysis   *track.AnalyzedTrack `json:"analysis,omitempty"`
}

func newAddedTrack(r *track.AddTrackResult) addedTrack {
	added := addedTrack{TrackID: r.Track.ID, Path: r.Track.PathString(), Moved: r.Moved}
	if r.Playlist != nil {
		added.PlaylistID = r.Playlist.ID
	}
	return added
}

// UpgradedTrack reports where replacement audio was installed and what it cleared.
type UpgradedTrack struct {
	TrackID            int64                    `json:"track_id"`
	Path               string                   `json:"path"`
	OriginalPath       string                   `json:"original_path"`
	TimingCleared      bool                     `json:"timing_cleared"`
	ReanalysisRequired bool                     `json:"reanalysis_required"`
	Comparison         *track.UpgradeComparison `json:"comparison,omitempty"`
	Analysis           *track.AnalyzedTrack     `json:"analysis,omitempty"`
}

func newUpgradedTrack(r *track.UpgradeResult) UpgradedTrack {
	reanalysisRequired := r.Analysis == nil || r.Analysis.Grid == nil || r.Analysis.Grid.Error != nil || r.Analysis.Grid.Status == "failed"
	return UpgradedTrack{
		TrackID:            r.Track.ID,
		Path:               r.Track.PathString(),
		OriginalPath:       r.OriginalPath,
		TimingCleared:      r.TimingCleared,
		ReanalysisRequired: reanalysisRequired,
		Comparison:         r.Comparison,
		Analysis:           r.Analysis,
	}
}
