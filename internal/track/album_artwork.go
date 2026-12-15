package track

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/artworkcache"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/identity"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/sync"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

// AlbumArtworkPlan lists the tracks Engine can associate with the source's album.
// Tracks with the same title but no verified album artist are counted separately.
type AlbumArtworkPlan struct {
	BatchEditPlan
	Album            string `json:"album"`
	AlbumArtist      string `json:"album_artist"`
	UnverifiedTracks int    `json:"unverified_tracks"`
}

type albumCover struct {
	ID       int64
	Source   any
	DataHash [sha256.Size]byte
}

// ReviewAlbumArtwork finds the exact album and reviews links to an existing
// cover. It never writes the cover, cache, or files used to read album artist.
func ReviewAlbumArtwork(ctx context.Context, d *sql.DB, sourceID int64, runner sync.CommandRunner) (*AlbumArtworkPlan, error) {
	if runner == nil {
		runner = defaultUpgradeRunner
	}
	root, err := identity.LibraryPath(ctx, d)
	if err != nil {
		return nil, err
	}
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	plan, _, err := planAlbumArtwork(ctx, tx, root, sourceID, runner)
	return plan, err
}

// ApplyAlbumArtwork checks the current album and cover inside the collection
// transaction, then links the matching tracks to the same native artwork row.
func ApplyAlbumArtwork(ctx context.Context, d *sql.DB, sourceID int64, token string, runner sync.CommandRunner) (*BatchEditResult, error) {
	if token == "" {
		return nil, fmt.Errorf("review the album before applying its cover")
	}
	if runner == nil {
		runner = defaultUpgradeRunner
	}
	root, err := identity.LibraryPath(ctx, d)
	if err != nil {
		return nil, err
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	plan, cover, err := planAlbumArtwork(ctx, tx, root, sourceID, runner)
	if err != nil {
		return nil, err
	}
	if err := CheckAlbumArtworkPlan(plan, token); err != nil {
		return nil, err
	}
	edits := artworkBatchColumns(cover.ID, fmt.Sprintf("image://planck/%d", cover.ID), cover.Source)
	result, err := applyMetadataRows(ctx, tx, &plan.BatchEditPlan, func(int64) []fieldEdit { return edits })
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

func CheckAlbumArtworkPlan(plan *AlbumArtworkPlan, token string) error {
	if token == "" || token != plan.PlanToken {
		return batchEditError("album_artwork_plan_stale", "review the current album and cover before applying")
	}
	if !plan.CanApply {
		return batchEditError("album_artwork_unchanged", "no verified album tracks need this cover")
	}
	return nil
}

func planAlbumArtwork(ctx context.Context, tx *sql.Tx, root string, sourceID int64, runner sync.CommandRunner) (*AlbumArtworkPlan, albumCover, error) {
	source, err := db.ReadTrackByID(ctx, tx, sourceID)
	if err != nil {
		return nil, albumCover{}, err
	}
	if source == nil {
		return nil, albumCover{}, batchEditError("not_found", "the source track is no longer in this library")
	}
	album := strings.TrimSpace(source.Album.String)
	if album == "" {
		return nil, albumCover{}, batchEditError("album_artwork_missing_album", "the source track has no album")
	}
	cover, err := readAlbumCover(ctx, tx, root, source)
	if err != nil {
		return nil, albumCover{}, err
	}
	artist := embeddedAlbumArtist(ctx, runner, root, source)
	if err := ctx.Err(); err != nil {
		return nil, albumCover{}, err
	}
	if artist == "" {
		return nil, albumCover{}, batchEditError("album_artwork_missing_artist", "the source audio has no verified album artist")
	}
	candidates, err := albumCoverCandidates(ctx, tx, album, sourceID)
	if err != nil {
		return nil, albumCover{}, err
	}
	plan := &AlbumArtworkPlan{
		BatchEditPlan: BatchEditPlan{Tracks: []TrackEdit{}, Unresolved: []UnresolvedTrack{}},
		Album:         album, AlbumArtist: artist,
	}
	evidence := []batchEvidence{}
	for i, candidate := range candidates {
		match := embeddedAlbumArtist(ctx, runner, root, &candidate)
		if err := ctx.Err(); err != nil {
			return nil, albumCover{}, err
		}
		progress.Item(ctx, "track.artwork.apply-album", i+1, len(candidates))
		if match == "" {
			plan.UnverifiedTracks++
			continue
		}
		if !strings.EqualFold(match, artist) {
			continue
		}
		ev, title, err := readBatchTrack(ctx, tx, candidate.ID, []fieldEdit{{Field: "artwork"}})
		if err != nil {
			return nil, albumCover{}, err
		}
		evidence = append(evidence, ev)
		row := TrackEdit{TrackID: candidate.ID, Title: title, Changes: []FieldChange{}}
		if !cover.matches(ev.Artwork) {
			row.Changes = append(row.Changes, FieldChange{Field: "artwork", Before: ev.Before[0], After: true})
			plan.ChangedTracks++
		}
		plan.Tracks = append(plan.Tracks, row)
	}
	plan.SelectedTracks, plan.ChangedFields = len(plan.Tracks), plan.ChangedTracks
	plan.CanApply = plan.ChangedTracks > 0
	plan.UndoCoverage = undocoverage.Of(undocoverage.RestoresValues(plan.ChangedTracks, undocoverage.UnitCover))
	var uuid string
	if err := tx.QueryRowContext(ctx, "SELECT uuid FROM Information WHERE id=1").Scan(&uuid); err != nil {
		return nil, albumCover{}, err
	}
	encoded, err := json.Marshal(struct {
		UUID, Root, Album, Artist string
		SourceID                  int64
		Cover                     albumCover
		Tracks                    []batchEvidence
		Unverified                int
	}{uuid, root, album, artist, sourceID, cover, evidence, plan.UnverifiedTracks})
	if err != nil {
		return nil, albumCover{}, err
	}
	hash := sha256.Sum256(encoded)
	plan.PlanToken = hex.EncodeToString(hash[:])
	return plan, cover, nil
}

func readAlbumCover(ctx context.Context, tx *sql.Tx, root string, source *db.Track) (albumCover, error) {
	cover := albumCover{ID: source.AlbumArtID.Int64}
	var thumbnail, cacheHash []byte
	err := tx.QueryRowContext(ctx, `SELECT a.albumArt,a.hash,t.albumArtSourceHash
        FROM AlbumArt a JOIN Track t ON t.albumArtId=a.id WHERE t.id=? AND a.id>0`, source.ID).
		Scan(&thumbnail, &cacheHash, &cover.Source)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return albumCover{}, err
	}
	data := thumbnail
	if err == nil {
		full, cacheErr := artworkcache.Read(root, cacheHash, []byte(source.AlbumArtSourceHash.String))
		if len(full) > 0 {
			data = full
		} else if cacheErr != nil && len(data) == 0 {
			return albumCover{}, cacheErr
		}
	}
	switch http.DetectContentType(data) {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		cover.DataHash = sha256.Sum256(data)
		return cover, nil
	default:
		return albumCover{}, batchEditError("album_artwork_missing_cover", "the source track has no stored library cover")
	}
}

func (c albumCover) matches(current *batchArtworkEvidence) bool {
	if current.ID.Int64 != c.ID || current.URI.String != fmt.Sprintf("image://planck/%d", c.ID) {
		return false
	}
	switch source := c.Source.(type) {
	case nil:
		return !current.Source.Valid
	case string:
		return current.Source.Valid && current.Source.String == source
	case []byte:
		return current.Source.Valid && bytes.Equal([]byte(current.Source.String), source)
	default:
		return false
	}
}

func albumCoverCandidates(ctx context.Context, tx *sql.Tx, album string, sourceID int64) ([]db.Track, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,path FROM Track WHERE trim(album)=? COLLATE NOCASE AND id<>?
		ORDER BY id LIMIT ?`, album, sourceID, MaxMetadataBatch+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var candidates []db.Track
	for rows.Next() {
		var track db.Track
		if err := rows.Scan(&track.ID, &track.Path); err != nil {
			return nil, err
		}
		candidates = append(candidates, track)
	}
	if len(candidates) > MaxMetadataBatch {
		return nil, batchEditError("album_artwork_too_many_tracks", "more than 500 library tracks have this album title")
	}
	return candidates, rows.Err()
}

func embeddedAlbumArtist(ctx context.Context, runner sync.CommandRunner, root string, track *db.Track) string {
	path, err := originalUpgradePath(track, root)
	if err != nil {
		return ""
	}
	probe, err := probeUpgrade(ctx, runner, path)
	if err != nil {
		return ""
	}
	var values []string
	for key, raw := range probe.Format.Tags {
		switch strings.ToLower(key) {
		case "album_artist", "albumartist":
			if value := strings.TrimSpace(raw); value != "" {
				values = append(values, value)
			}
		}
	}
	if len(values) == 0 {
		return ""
	}
	slices.Sort(values)
	if slices.ContainsFunc(values, func(value string) bool { return !strings.EqualFold(value, values[0]) }) {
		return ""
	}
	return values[0]
}
