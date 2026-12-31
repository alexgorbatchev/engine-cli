package verify

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/fingerprint"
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
	Type           IssueType `json:"type"`
	TrackID        int64     `json:"trackId,omitempty"`
	PlaylistID     int64     `json:"playlistId,omitempty"`
	Path           string    `json:"path,omitempty"`
	FolderPrefix   string    `json:"folderPrefix,omitempty"`
	Volume         string    `json:"volume,omitempty"`
	TrackTitle     string    `json:"trackTitle,omitempty"`
	TrackArtist    string    `json:"trackArtist,omitempty"`
	PlaylistTitle  string    `json:"playlistTitle,omitempty"`
	PlaylistParent string    `json:"playlistParent,omitempty"`
	ExpectedBytes  int64     `json:"expectedBytes,omitempty"`
	ActualBytes    int64     `json:"actualBytes,omitempty"`
	Description    string    `json:"description"`
}

// VerifyReport summarizes the integrity health of an Engine DJ collection.
type VerifyReport struct {
	TotalTracks    int `json:"totalTracks"`
	TotalPlaylists int `json:"totalPlaylists"`
	// MissingOnDiskCount counts absent files only. Audio on a volume that is not
	// mounted and audio that cannot be opened have their own counts.
	MissingOnDiskCount int   `json:"missingOnDiskCount"`
	NotMountedCount    int   `json:"volumeNotMountedCount"`
	UnreadableCount    int   `json:"audioUnreadableCount"`
	BytesMismatchCount int   `json:"bytesMismatchCount"`
	MissingArtCount    int   `json:"missingArtCount"`
	OrphanedCount      int   `json:"orphanedCount"`
	EmptyPlaylistCount int   `json:"emptyPlaylistCount"`
	ExternalMediaCount int   `json:"externalMediaCount"`
	ExternalMediaBytes int64 `json:"externalMediaBytes"`
	UnusedArtworkCount int   `json:"unusedArtworkCount"`
	UnusedArtworkBytes int64 `json:"unusedArtworkBytes"`
	NonSquareArtCount  int   `json:"nonSquareArtCount"`
	// LeftoverRowCount counts the performance data and prepare list rows of tracks
	// that no longer exist, which library prune removes.
	LeftoverRowCount     int     `json:"leftoverRowCount"`
	FingerprintedCount   int     `json:"fingerprintedCount"`
	SmartlistDamageCount int     `json:"smartlistDamageCount"`
	Issues               []Issue `json:"issues"`
	IsHealthy            bool    `json:"isHealthy"`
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

	artMap := make(map[int64]bool, len(albumArtRecords))
	nonSquareArt := 0
	for _, a := range albumArtRecords {
		artMap[a.ID] = true
		if len(a.AlbumArt) > 0 {
			if cfg, _, decErr := image.DecodeConfig(bytes.NewReader(a.AlbumArt)); decErr == nil && cfg.Width > 0 && cfg.Height > 0 && cfg.Width != cfg.Height {
				nonSquareArt++
			}
		}
	}

	fpIndex, _ := fingerprint.Load(musicBaseDir)
	absLibDir, _ := filepath.Abs(musicBaseDir)

	var issues []Issue
	missingDisk := 0
	notMounted := 0
	unreadable := 0
	bytesMismatch := 0
	missingArt := 0
	externalMediaCount := 0
	var externalMediaBytes int64
	fingerprintedCount := 0
	referencedArtIDs := make(map[int64]bool)
	referencedHashes := make(map[string]bool)

	// Check tracks
	for i, t := range tracks {
		progress.Item(progress.Range(ctx, 10, 65), "verify.tracks", i, len(tracks))
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if t.AlbumArtID.Valid && t.AlbumArtID.Int64 > 0 {
			referencedArtIDs[t.AlbumArtID.Int64] = true
		}
		if t.AlbumArtSourceHash.Valid && t.AlbumArtSourceHash.String != "" {
			addArtHashRef(referencedHashes, t.AlbumArtSourceHash.String)
		}
		// A track without a stored path, such as a streaming track, has no file to check.
		if pathStr := t.PathString(); pathStr != "" {
			resolved := mediapath.Resolve(musicBaseDir, pathStr)
			issue, size := checkAudio(t, pathStr, resolved)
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
			default:
				if isExternalMedia(absLibDir, resolved) {
					externalMediaCount++
					externalMediaBytes += size
				}
				if len(fpIndex) > 0 {
					if h, hErr := fingerprint.FileHash(ctx, resolved); hErr == nil {
						if a, ok := fpIndex[h]; ok && a.Profile == fingerprint.Profile {
							fingerprintedCount++
						}
					}
				}
				if t.FileBytes.Valid && t.FileBytes.Int64 > 0 && t.FileBytes.Int64 != size {
					bytesMismatch++
					issues = append(issues, Issue{
						Type:          IssueFileBytesMismatch,
						TrackID:       t.ID,
						Path:          pathStr,
						FolderPrefix:  folderPrefix(pathStr),
						TrackTitle:    t.Title.String,
						TrackArtist:   t.Artist.String,
						ExpectedBytes: t.FileBytes.Int64,
						ActualBytes:   size,
						Description:   fmt.Sprintf("Track ID %d fileBytes mismatch (DB: %d, Disk: %d bytes)", t.ID, t.FileBytes.Int64, size),
					})
				}
			}
		}

		// Check albumArtId
		if t.AlbumArtID.Valid && t.AlbumArtID.Int64 > 0 {
			if !artMap[t.AlbumArtID.Int64] {
				missingArt++
				issues = append(issues, Issue{
					Type:        IssueMissingAlbumArt,
					TrackID:     t.ID,
					Path:        t.PathString(),
					TrackTitle:  t.Title.String,
					TrackArtist: t.Artist.String,
					Description: fmt.Sprintf("Track ID %d references missing AlbumArt ID %d", t.ID, t.AlbumArtID.Int64),
				})
			}
		}
	}

	unusedArtCount, unusedArtBytes := countUnusedArtwork(albumArtRecords, referencedArtIDs, referencedHashes, filepath.Join(musicBaseDir, "Artwork"))

	leftovers, err := db.LeftoverTrackRows(ctx, database)
	if err != nil {
		return nil, incompleteVerification(err)
	}

	// Check orphaned playlist entities
	progress.Stage(ctx, "verify.memberships", 70)
	orphans, err := orphanedMemberships(ctx, database)
	if err != nil {
		return nil, incompleteVerification(err)
	}
	issues = append(issues, orphans...)

	// Check empty playlists: folders with children are not leaf empty playlists.
	hasChild := make(map[int64]bool, len(playlists))
	playlistByID := make(map[int64]db.Playlist, len(playlists))
	for _, p := range playlists {
		playlistByID[p.ID] = p
		if p.ParentListID > 0 {
			hasChild[p.ParentListID] = true
		}
	}

	emptyPlaylistCount := 0
	for i, p := range playlists {
		progress.Item(progress.Range(ctx, 75, 95), "verify.playlists", i, len(playlists))
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if hasChild[p.ID] {
			continue
		}
		plTracks, errPL := db.GetPlaylistTracks(ctx, database, p.ID)
		if errPL != nil {
			return nil, incompleteVerification(fmt.Errorf("verifying playlist %d: %w", p.ID, errPL))
		}
		if len(plTracks) == 0 {
			emptyPlaylistCount++
			issues = append(issues, Issue{
				Type:           IssueEmptyPlaylist,
				PlaylistID:     p.ID,
				PlaylistTitle:  p.Title,
				PlaylistParent: playlistParentPath(playlistByID, p.ParentListID),
				Description:    fmt.Sprintf("Playlist %q (ID %d) contains 0 tracks", p.Title, p.ID),
			})
		}
	}

	smartlistDamageCount := 0
	if tree, treeErr := db.ReadPlaylistTree(ctx, database); treeErr == nil && tree != nil {
		smartlistDamageCount = len(tree.Issues)
	}

	report := &VerifyReport{
		TotalTracks:          len(tracks),
		TotalPlaylists:       len(playlists),
		MissingOnDiskCount:   missingDisk,
		NotMountedCount:      notMounted,
		UnreadableCount:      unreadable,
		BytesMismatchCount:   bytesMismatch,
		MissingArtCount:      missingArt,
		OrphanedCount:        len(orphans),
		EmptyPlaylistCount:   emptyPlaylistCount,
		ExternalMediaCount:   externalMediaCount,
		ExternalMediaBytes:   externalMediaBytes,
		UnusedArtworkCount:   unusedArtCount,
		UnusedArtworkBytes:   unusedArtBytes,
		NonSquareArtCount:    nonSquareArt,
		LeftoverRowCount:     len(leftovers),
		FingerprintedCount:   fingerprintedCount,
		SmartlistDamageCount: smartlistDamageCount,
		Issues:               issues,
		IsHealthy:            len(issues) == 0,
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return report, nil
}

func addArtHashRef(refs map[string]bool, raw string) {
	h := strings.ToLower(raw)
	refs[h] = true
	if b, err := hex.DecodeString(h); err == nil {
		refs[strings.ToLower(base64.RawURLEncoding.EncodeToString(b))] = true
	}
}

func countUnusedArtwork(records []db.AlbumArtRecord, referencedIDs map[int64]bool, referencedHashes map[string]bool, artCacheDir string) (int, int64) {
	count := 0
	var totalBytes int64
	for _, art := range records {
		if !referencedIDs[art.ID] {
			count++
			totalBytes += int64(len(art.AlbumArt))
		} else if art.Hash != "" {
			addArtHashRef(referencedHashes, art.Hash)
		}
	}
	if entries, err := os.ReadDir(artCacheDir); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			base := strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
			if !referencedHashes[strings.ToLower(base)] {
				count++
				if info, infoErr := e.Info(); infoErr == nil {
					totalBytes += info.Size()
				}
			}
		}
	}
	return count, totalBytes
}

func isExternalMedia(absLibDir, resolved string) bool {
	if absLibDir == "" {
		return false
	}
	absPath, err := filepath.Abs(resolved)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absLibDir, absPath)
	return err != nil || !filepath.IsLocal(rel)
}

func folderPrefix(stored string) string {
	cleaned := strings.ReplaceAll(stored, `\`, "/")
	dir := path.Dir(cleaned)
	if dir == "." {
		return ""
	}
	return dir
}

func playlistParentPath(byID map[int64]db.Playlist, parentID int64) string {
	var parts []string
	seen := make(map[int64]bool)
	for parentID > 0 && !seen[parentID] {
		seen[parentID] = true
		p, ok := byID[parentID]
		if !ok {
			break
		}
		parts = append([]string{p.Title}, parts...)
		parentID = p.ParentListID
	}
	return strings.Join(parts, " / ")
}

// checkAudio opens the file exactly as audio streaming does, so both agree on
// whether the track's audio is available, and returns its issue or its size.
func checkAudio(t db.Track, stored, resolved string) (*Issue, int64) {
	file, err := regularfile.Open(resolved)
	if err == nil {
		defer file.Close()
		info, statErr := file.Stat()
		if statErr == nil {
			return nil, info.Size()
		}
		err = statErr
	}
	issue := &Issue{
		TrackID:      t.ID,
		Path:         stored,
		FolderPrefix: folderPrefix(stored),
		TrackTitle:   t.Title.String,
		TrackArtist:  t.Artist.String,
	}
	switch {
	case !errors.Is(err, fs.ErrNotExist):
		issue.Type = IssueAudioUnreadable
		issue.Description = fmt.Sprintf("Track ID %d audio could not be opened at %s", t.ID, resolved)
	case mediapath.VolumeNotMounted(resolved):
		issue.Type = IssueVolumeNotMounted
		issue.Volume = mediapath.VolumeName(resolved)
		issue.Description = fmt.Sprintf("Track ID %d is on a volume that is not mounted: %s", t.ID, resolved)
	default:
		issue.Type = IssueMissingOnDisk
		issue.Description = fmt.Sprintf("Track ID %d not found on disk at %s", t.ID, resolved)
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
