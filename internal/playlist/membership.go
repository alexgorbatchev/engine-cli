package playlist

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

// Membership item statuses returned by batch membership mutations.
const (
	MembershipStatusAdded          = "added"
	MembershipStatusAlreadyPresent = "already_present"
	MembershipStatusRemoved        = "removed"
	MembershipStatusMoved          = "moved"
	MembershipStatusFailed         = "failed"
)

// MembershipItem records the outcome of one track selector in a membership batch.
type MembershipItem struct {
	Identifier     string `json:"identifier,omitempty"`
	PlaylistID     int64  `json:"playlist_id,omitempty"`
	FromPlaylistID int64  `json:"from_playlist_id,omitempty"`
	ToPlaylistID   int64  `json:"to_playlist_id,omitempty"`
	TrackID        int64  `json:"track_id,omitempty"`
	Title          string `json:"title,omitempty"`
	Status         string `json:"status"`
	AlreadyPresent bool   `json:"already_present,omitempty"`
	ErrorCode      string `json:"error_code,omitempty"`
	Error          string `json:"error,omitempty"`
}

// MembershipResult summarizes a batch playlist membership add, remove, or move.
type MembershipResult struct {
	PlaylistID        int64            `json:"playlist_id,omitempty"`
	PlaylistTitle     string           `json:"playlist_title,omitempty"`
	FromPlaylistID    int64            `json:"from_playlist_id,omitempty"`
	FromPlaylistTitle string           `json:"from_playlist_title,omitempty"`
	ToPlaylistID      int64            `json:"to_playlist_id,omitempty"`
	ToPlaylistTitle   string           `json:"to_playlist_title,omitempty"`
	Changed           int              `json:"changed"`
	AlreadyPresent    int              `json:"already_present"`
	Failed            int              `json:"failed"`
	Items             []MembershipItem `json:"items"`
}

func trackDisplayName(tr *db.Track) string {
	if tr == nil {
		return ""
	}
	if title := strings.TrimSpace(tr.Title.String); title != "" {
		return title
	}
	return strings.TrimSpace(tr.Filename.String)
}

func resolvePlaylistOrErr(ctx context.Context, database *sql.DB, identifier string, role string) (*db.Playlist, error) {
	pl, err := db.FindPlaylist(ctx, database, identifier)
	if err != nil {
		return nil, fmt.Errorf("finding %s %q: %w", role, identifier, err)
	}
	if pl == nil {
		return nil, &progress.Error{
			Code:  "playlist_not_found",
			Cause: fmt.Errorf("%s %q not found", role, identifier),
		}
	}
	return pl, nil
}

// AddTracksToPlaylist adds one or more tracks to a playlist, continuing past per-track failures
// and discarding history when nothing changed (all tracks already present).
func AddTracksToPlaylist(ctx context.Context, database *sql.DB, playlistIdentifier string, trackIdentifiers []string) (*MembershipResult, error) {
	if database == nil {
		return nil, fmt.Errorf("database cannot be nil")
	}
	pl, err := resolvePlaylistOrErr(ctx, database, playlistIdentifier, "playlist")
	if err != nil {
		return nil, err
	}

	res := &MembershipResult{
		PlaylistID:    pl.ID,
		PlaylistTitle: pl.Title,
		Items:         make([]MembershipItem, 0, len(trackIdentifiers)),
	}
	var firstErr error
	for i, identifier := range trackIdentifiers {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		tr, err := db.FindTrack(ctx, database, identifier)
		if err != nil {
			itemErr := fmt.Errorf("finding track %q: %w", identifier, err)
			if firstErr == nil {
				firstErr = itemErr
			}
			res.Failed++
			res.Items = append(res.Items, MembershipItem{
				Identifier: identifier,
				PlaylistID: pl.ID,
				Status:     MembershipStatusFailed,
				ErrorCode:  progress.ErrorCode(itemErr),
				Error:      itemErr.Error(),
			})
			progress.Item(ctx, "playlist.track.add", i+1, len(trackIdentifiers))
			continue
		}
		if tr == nil {
			itemErr := &progress.Error{
				Code:  "track_not_found",
				Cause: fmt.Errorf("track %q not found in collection", identifier),
			}
			if firstErr == nil {
				firstErr = itemErr
			}
			res.Failed++
			res.Items = append(res.Items, MembershipItem{
				Identifier: identifier,
				PlaylistID: pl.ID,
				Status:     MembershipStatusFailed,
				ErrorCode:  "track_not_found",
				Error:      itemErr.Error(),
			})
			progress.Item(ctx, "playlist.track.add", i+1, len(trackIdentifiers))
			continue
		}
		_, added, err := db.AddTrackToPlaylistChecked(ctx, database, pl.ID, tr.ID)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			res.Failed++
			res.Items = append(res.Items, MembershipItem{
				Identifier: identifier,
				PlaylistID: pl.ID,
				TrackID:    tr.ID,
				Title:      trackDisplayName(tr),
				Status:     MembershipStatusFailed,
				ErrorCode:  progress.ErrorCode(err),
				Error:      err.Error(),
			})
		} else if added {
			res.Changed++
			res.Items = append(res.Items, MembershipItem{
				Identifier: identifier,
				PlaylistID: pl.ID,
				TrackID:    tr.ID,
				Title:      trackDisplayName(tr),
				Status:     MembershipStatusAdded,
			})
		} else {
			res.AlreadyPresent++
			res.Items = append(res.Items, MembershipItem{
				Identifier:     identifier,
				PlaylistID:     pl.ID,
				TrackID:        tr.ID,
				Title:          trackDisplayName(tr),
				Status:         MembershipStatusAlreadyPresent,
				AlreadyPresent: true,
			})
		}
		progress.Item(ctx, "playlist.track.add", i+1, len(trackIdentifiers))
	}

	if res.Changed == 0 && res.AlreadyPresent == 0 && res.Failed > 0 {
		return res, firstErr
	}
	if res.Changed == 0 {
		history.DiscardIfUnchanged(ctx)
	}
	return res, nil
}

// RemoveTracksFromPlaylist removes one or more tracks from a playlist, continuing past per-track failures
// and discarding history when nothing changed.
func RemoveTracksFromPlaylist(ctx context.Context, database *sql.DB, playlistIdentifier string, trackIdentifiers []string) (*MembershipResult, error) {
	if database == nil {
		return nil, fmt.Errorf("database cannot be nil")
	}
	pl, err := resolvePlaylistOrErr(ctx, database, playlistIdentifier, "playlist")
	if err != nil {
		return nil, err
	}

	res := &MembershipResult{
		PlaylistID:    pl.ID,
		PlaylistTitle: pl.Title,
		Items:         make([]MembershipItem, 0, len(trackIdentifiers)),
	}
	var firstErr error
	for i, identifier := range trackIdentifiers {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		tr, err := db.FindTrack(ctx, database, identifier)
		if err != nil {
			itemErr := fmt.Errorf("finding track %q: %w", identifier, err)
			if firstErr == nil {
				firstErr = itemErr
			}
			res.Failed++
			res.Items = append(res.Items, MembershipItem{
				Identifier: identifier,
				PlaylistID: pl.ID,
				Status:     MembershipStatusFailed,
				ErrorCode:  progress.ErrorCode(itemErr),
				Error:      itemErr.Error(),
			})
			progress.Item(ctx, "playlist.track.rm", i+1, len(trackIdentifiers))
			continue
		}
		if tr == nil {
			itemErr := &progress.Error{
				Code:  "track_not_found",
				Cause: fmt.Errorf("track %q not found in collection", identifier),
			}
			if firstErr == nil {
				firstErr = itemErr
			}
			res.Failed++
			res.Items = append(res.Items, MembershipItem{
				Identifier: identifier,
				PlaylistID: pl.ID,
				Status:     MembershipStatusFailed,
				ErrorCode:  "track_not_found",
				Error:      itemErr.Error(),
			})
			progress.Item(ctx, "playlist.track.rm", i+1, len(trackIdentifiers))
			continue
		}
		if err := db.RemoveTrackFromPlaylist(ctx, database, pl.ID, tr.ID); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			res.Failed++
			res.Items = append(res.Items, MembershipItem{
				Identifier: identifier,
				PlaylistID: pl.ID,
				TrackID:    tr.ID,
				Title:      trackDisplayName(tr),
				Status:     MembershipStatusFailed,
				ErrorCode:  progress.ErrorCode(err),
				Error:      err.Error(),
			})
		} else {
			res.Changed++
			res.Items = append(res.Items, MembershipItem{
				Identifier: identifier,
				PlaylistID: pl.ID,
				TrackID:    tr.ID,
				Title:      trackDisplayName(tr),
				Status:     MembershipStatusRemoved,
			})
		}
		progress.Item(ctx, "playlist.track.rm", i+1, len(trackIdentifiers))
	}

	if res.Changed == 0 && res.Failed > 0 {
		return res, firstErr
	}
	if res.Changed == 0 {
		history.DiscardIfUnchanged(ctx)
	}
	return res, nil
}

// MoveTracksBetweenPlaylists moves one or more tracks between playlists, continuing past per-track failures,
// tracking already-present destination memberships, and discarding history when nothing changed.
func MoveTracksBetweenPlaylists(ctx context.Context, database *sql.DB, srcPlaylistIdentifier string, dstPlaylistIdentifier string, trackIdentifiers []string) (*MembershipResult, error) {
	if database == nil {
		return nil, fmt.Errorf("database cannot be nil")
	}
	srcPL, err := resolvePlaylistOrErr(ctx, database, srcPlaylistIdentifier, "source playlist")
	if err != nil {
		return nil, err
	}
	dstPL, err := resolvePlaylistOrErr(ctx, database, dstPlaylistIdentifier, "destination playlist")
	if err != nil {
		return nil, err
	}

	res := &MembershipResult{
		FromPlaylistID:    srcPL.ID,
		FromPlaylistTitle: srcPL.Title,
		ToPlaylistID:      dstPL.ID,
		ToPlaylistTitle:   dstPL.Title,
		Items:             make([]MembershipItem, 0, len(trackIdentifiers)),
	}
	var firstErr error
	for i, identifier := range trackIdentifiers {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		tr, err := db.FindTrack(ctx, database, identifier)
		if err != nil {
			itemErr := fmt.Errorf("finding track %q: %w", identifier, err)
			if firstErr == nil {
				firstErr = itemErr
			}
			res.Failed++
			res.Items = append(res.Items, MembershipItem{
				Identifier:     identifier,
				FromPlaylistID: srcPL.ID,
				ToPlaylistID:   dstPL.ID,
				Status:         MembershipStatusFailed,
				ErrorCode:      progress.ErrorCode(itemErr),
				Error:          itemErr.Error(),
			})
			progress.Item(ctx, "playlist.track.move", i+1, len(trackIdentifiers))
			continue
		}
		if tr == nil {
			itemErr := &progress.Error{
				Code:  "track_not_found",
				Cause: fmt.Errorf("track %q not found in collection", identifier),
			}
			if firstErr == nil {
				firstErr = itemErr
			}
			res.Failed++
			res.Items = append(res.Items, MembershipItem{
				Identifier:     identifier,
				FromPlaylistID: srcPL.ID,
				ToPlaylistID:   dstPL.ID,
				Status:         MembershipStatusFailed,
				ErrorCode:      "track_not_found",
				Error:          itemErr.Error(),
			})
			progress.Item(ctx, "playlist.track.move", i+1, len(trackIdentifiers))
			continue
		}
		moved, alreadyInDst, err := db.MoveTrackInPlaylistChecked(ctx, database, srcPL.ID, dstPL.ID, tr.ID)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			res.Failed++
			res.Items = append(res.Items, MembershipItem{
				Identifier:     identifier,
				FromPlaylistID: srcPL.ID,
				ToPlaylistID:   dstPL.ID,
				TrackID:        tr.ID,
				Title:          trackDisplayName(tr),
				Status:         MembershipStatusFailed,
				ErrorCode:      progress.ErrorCode(err),
				Error:          err.Error(),
			})
		} else if moved {
			res.Changed++
			if alreadyInDst {
				res.AlreadyPresent++
			}
			res.Items = append(res.Items, MembershipItem{
				Identifier:     identifier,
				FromPlaylistID: srcPL.ID,
				ToPlaylistID:   dstPL.ID,
				TrackID:        tr.ID,
				Title:          trackDisplayName(tr),
				Status:         MembershipStatusMoved,
				AlreadyPresent: alreadyInDst,
			})
		} else {
			res.AlreadyPresent++
			res.Items = append(res.Items, MembershipItem{
				Identifier:     identifier,
				FromPlaylistID: srcPL.ID,
				ToPlaylistID:   dstPL.ID,
				TrackID:        tr.ID,
				Title:          trackDisplayName(tr),
				Status:         MembershipStatusAlreadyPresent,
				AlreadyPresent: true,
			})
		}
		progress.Item(ctx, "playlist.track.move", i+1, len(trackIdentifiers))
	}

	if res.Changed == 0 && res.AlreadyPresent == 0 && res.Failed > 0 {
		return res, firstErr
	}
	if res.Changed == 0 {
		history.DiscardIfUnchanged(ctx)
	}
	return res, nil
}
