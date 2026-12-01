package verify

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/mediapath"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/regularfile"
)

// IssueType categorizes an integrity check failure.
type IssueType string

const (
	IssueMissingOnDisk     IssueType = "missing_on_disk"
	IssueVolumeNotMounted  IssueType = "volume_not_mounted"
	IssueAudioUnreadable   IssueType = "audio_unreadable"
	IssueFileBytesMismatch IssueType = "file_bytes_mismatch"
	IssueMissingAlbumArt   IssueType = "missing_album_art"
	IssueOrphanedEntity    IssueType = "orphaned_entity"
	IssueEmptyPlaylist     IssueType = "empty_playlist"
)

// Issue represents a single detected integrity problem.
type Issue struct {
	Type        IssueType `json:"type"`
	TrackID     int64     `json:"trackId,omitempty"`
	PlaylistID  int64     `json:"playlistId,omitempty"`
	Path        string    `json:"path,omitempty"`
	Description string    `json:"description"`
}

// VerifyReport summarizes the integrity health of an Engine DJ collection.
type VerifyReport struct {
	TotalTracks    int `json:"totalTracks"`
	TotalPlaylists int `json:"totalPlaylists"`
	// MissingOnDiskCount counts absent files only. Audio on a volume that is not
	// mounted and audio that cannot be opened have their own counts.
	MissingOnDiskCount int     `json:"missingOnDiskCount"`
	NotMountedCount    int     `json:"volumeNotMountedCount"`
	UnreadableCount    int     `json:"audioUnreadableCount"`
	BytesMismatchCount int     `json:"bytesMismatchCount"`
	MissingArtCount    int     `json:"missingArtCount"`
	OrphanedCount      int     `json:"orphanedCount"`
	EmptyPlaylistCount int     `json:"emptyPlaylistCount"`
	Issues             []Issue `json:"issues"`
	IsHealthy          bool    `json:"isHealthy"`
}

// VerifyLibrary performs a comprehensive integrity check on an Engine DJ database and files.
func VerifyLibrary(ctx context.Context, database *sql.DB, musicBaseDir string) (*VerifyReport, error) {
	progress.Stage(ctx, "verify", 10)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if database == nil {
		return nil, fmt.Errorf("database cannot be nil")
	}
	if musicBaseDir == "" {
		return nil, fmt.Errorf("empty music base directory")
	}

	tracks, err := db.GetAllTracks(ctx, database)
	if err != nil {
		return nil, incompleteVerification(fmt.Errorf("fetching tracks for verification: %w", err))
	}

	playlists, err := db.GetAllPlaylists(ctx, database)
	if err != nil {
		return nil, incompleteVerification(fmt.Errorf("fetching playlists for verification: %w", err))
	}

	albumArtRecords, err := db.GetAllAlbumArt(ctx, database)
	if err != nil {
		return nil, incompleteVerification(fmt.Errorf("fetching album art for verification: %w", err))
	}

	artMap := make(map[int64]bool)
	for _, a := range albumArtRecords {
		artMap[a.ID] = true
	}

	var issues []Issue
	missingDisk := 0
	notMounted := 0
	unreadable := 0
	bytesMismatch := 0
	missingArt := 0

	// Check tracks
	for i, t := range tracks {
		progress.Item(progress.Range(ctx, 10, 65), "verify.tracks", i, len(tracks))
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// A track without a stored path, such as a streaming track, has no file to check.
		if pathStr := t.PathString(); pathStr != "" {
			issue, size := checkAudio(t.ID, pathStr, mediapath.Resolve(musicBaseDir, pathStr))
			switch {
			case issue != nil:
				issues = append(issues, *issue)
				switch issue.Type {
				case IssueMissingOnDisk:
					missingDisk++
				case IssueVolumeNotMounted:
					notMounted++
				default:
					unreadable++
				}
			case t.FileBytes.Valid && t.FileBytes.Int64 > 0 && t.FileBytes.Int64 != size:
				bytesMismatch++
				issues = append(issues, Issue{
					Type:        IssueFileBytesMismatch,
					TrackID:     t.ID,
					Path:        pathStr,
					Description: fmt.Sprintf("Track ID %d fileBytes mismatch (DB: %d, Disk: %d bytes)", t.ID, t.FileBytes.Int64, size),
				})
			}
		}

		// Check albumArtId
		if t.AlbumArtID.Valid && t.AlbumArtID.Int64 > 0 {
			if !artMap[t.AlbumArtID.Int64] {
				missingArt++
				issues = append(issues, Issue{
					Type:        IssueMissingAlbumArt,
					TrackID:     t.ID,
					Description: fmt.Sprintf("Track ID %d references missing AlbumArt ID %d", t.ID, t.AlbumArtID.Int64),
				})
			}
		}
	}

	// Check orphaned playlist entities
	progress.Stage(ctx, "verify.memberships", 70)
	orphans, err := orphanedMemberships(ctx, database)
	if err != nil {
		return nil, incompleteVerification(err)
	}
	issues = append(issues, orphans...)

	// Check empty playlists
	emptyPlaylistCount := 0
	for i, p := range playlists {
		progress.Item(progress.Range(ctx, 75, 95), "verify.playlists", i, len(playlists))
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		plTracks, errPL := db.GetPlaylistTracks(ctx, database, p.ID)
		if errPL != nil {
			return nil, incompleteVerification(fmt.Errorf("verifying playlist %d: %w", p.ID, errPL))
		}
		if len(plTracks) == 0 {
			emptyPlaylistCount++
			issues = append(issues, Issue{
				Type:        IssueEmptyPlaylist,
				PlaylistID:  p.ID,
				Description: fmt.Sprintf("Playlist %q (ID %d) contains 0 tracks", p.Title, p.ID),
			})
		}
	}

	report := &VerifyReport{
		TotalTracks:        len(tracks),
		TotalPlaylists:     len(playlists),
		MissingOnDiskCount: missingDisk,
		NotMountedCount:    notMounted,
		UnreadableCount:    unreadable,
		BytesMismatchCount: bytesMismatch,
		MissingArtCount:    missingArt,
		OrphanedCount:      len(orphans),
		EmptyPlaylistCount: emptyPlaylistCount,
		Issues:             issues,
		IsHealthy:          len(issues) == 0,
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return report, nil
}

// checkAudio opens the file exactly as audio streaming does, so both agree on
// whether the track's audio is available, and returns its issue or its size.
func checkAudio(trackID int64, stored, path string) (*Issue, int64) {
	file, err := regularfile.Open(path)
	if err == nil {
		defer file.Close()
		info, statErr := file.Stat()
		if statErr == nil {
			return nil, info.Size()
		}
		err = statErr
	}
	issue := &Issue{TrackID: trackID, Path: stored}
	switch {
	case !errors.Is(err, fs.ErrNotExist):
		issue.Type = IssueAudioUnreadable
		issue.Description = fmt.Sprintf("Track ID %d audio could not be opened at %s", trackID, path)
	case mediapath.VolumeNotMounted(path):
		issue.Type = IssueVolumeNotMounted
		issue.Description = fmt.Sprintf("Track ID %d is on a volume that is not mounted: %s", trackID, path)
	default:
		issue.Type = IssueMissingOnDisk
		issue.Description = fmt.Sprintf("Track ID %d not found on disk at %s", trackID, path)
	}
	return issue, 0
}

func incompleteVerification(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return &progress.Error{Code: "library_verify_incomplete", Cause: err}
}

func orphanedMemberships(ctx context.Context, database *sql.DB) (issues []Issue, err error) {
	rows, err := database.QueryContext(ctx, `
		SELECT pe.id, pe.listId, pe.trackId, NOT EXISTS (
			SELECT 1 FROM Track t
			WHERE t.originTrackId = pe.trackId AND t.originDatabaseUuid = pe.databaseUuid
		)
		FROM PlaylistEntity pe`)
	if err != nil {
		return nil, fmt.Errorf("querying playlist memberships for verification: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("closing playlist memberships: %w", closeErr))
		}
	}()
	for rows.Next() {
		var entityID, listID, trackID int64
		var orphaned bool
		if err := rows.Scan(&entityID, &listID, &trackID, &orphaned); err != nil {
			return nil, fmt.Errorf("scanning playlist membership for verification: %w", err)
		}
		if orphaned {
			issues = append(issues, Issue{
				Type:        IssueOrphanedEntity,
				PlaylistID:  listID,
				TrackID:     trackID,
				Description: fmt.Sprintf("PlaylistEntity %d in playlist %d references an unresolved track origin (ID %d)", entityID, listID, trackID),
			})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating playlist memberships for verification: %w", err)
	}
	return issues, nil
}
