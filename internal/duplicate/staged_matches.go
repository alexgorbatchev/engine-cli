package duplicate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/fingerprint"
)

type stagedTrackRow struct {
	track     Track
	path      string
	fileBytes int64
	sha256    string
}

// StagedMatcher matches staged or incoming audio files against one read of the
// collection, reporting exact byte matches, cached acoustic fingerprint matches,
// and artist/title metadata matches.
type StagedMatcher struct {
	libDir    string
	index     *CollectionIndex
	rows      []stagedTrackRow
	bySHA     map[string][]stagedTrackRow
	bySize    map[int64][]stagedTrackRow
	fpIndex   fingerprint.Index
	fpByTrack map[int64]fingerprint.Audio
}

// NewStagedMatcher loads the collection tracks and cached fingerprint index once
// so repeated item matching stays fast and read-only.
func NewStagedMatcher(ctx context.Context, d *sql.DB, libDir string) (*StagedMatcher, error) {
	rows, err := d.QueryContext(ctx, `SELECT id,COALESCE(title,''),COALESCE(artist,''),COALESCE(album,''),
	COALESCE(length,0),COALESCE(bitrate,0),COALESCE(fileType,''),COALESCE(path,''),COALESCE(fileBytes,0) FROM Track ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := &StagedMatcher{
		libDir:    libDir,
		bySHA:     map[string][]stagedTrackRow{},
		bySize:    map[int64][]stagedTrackRow{},
		fpByTrack: map[int64]fingerprint.Audio{},
	}
	var tracks []Track
	for rows.Next() {
		var row stagedTrackRow
		if err := rows.Scan(&row.track.ID, &row.track.Title, &row.track.Artist, &row.track.Album,
			&row.track.Length, &row.track.Bitrate, &row.track.FileType, &row.path, &row.fileBytes); err != nil {
			return nil, err
		}
		tracks = append(tracks, row.track)
		m.rows = append(m.rows, row)
		if row.fileBytes > 0 {
			m.bySize[row.fileBytes] = append(m.bySize[row.fileBytes], row)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	m.index = &CollectionIndex{tracks: tracks}
	if libDir != "" {
		if fpIdx, err := fingerprint.Load(libDir); err == nil && len(fpIdx) > 0 {
			m.fpIndex = fpIdx
			for i := range m.rows {
				full := resolveCollectionPath(libDir, m.rows[i].path)
				if full == "" {
					continue
				}
				if sha, ok := m.lookupCachedSHA(full); ok {
					m.rows[i].sha256 = sha
					m.bySHA[sha] = append(m.bySHA[sha], m.rows[i])
					m.fpByTrack[m.rows[i].track.ID] = fpIdx[sha]
				}
			}
		}
	}
	return m, nil
}

func (m *StagedMatcher) lookupCachedSHA(fullPath string) (string, bool) {
	if len(m.fpIndex) == 0 {
		return "", false
	}
	info, err := os.Stat(fullPath)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	sha, err := hashFileSHA256(fullPath)
	if err != nil {
		return "", false
	}
	if _, ok := m.fpIndex[sha]; ok {
		return sha, true
	}
	return "", false
}

// Match returns collection matches for one staged file in TrackID order,
// deduplicated by track with the highest confidence kind (exact > fingerprint > metadata).
func (m *StagedMatcher) Match(ctx context.Context, stagedPath, contentHash string, fileSize int64, artist, title string, duration float64) []CollectionMatch {
	if m == nil {
		return nil
	}
	found := map[int64]CollectionMatch{}
	record := func(match CollectionMatch) {
		existing, ok := found[match.TrackID]
		if !ok || matchKindRank(match.Kind) > matchKindRank(existing.Kind) {
			found[match.TrackID] = match
		}
	}

	// 1. Exact content hash matches (cached index + same-size on-disk collection files).
	sha := strings.ToLower(strings.TrimSpace(contentHash))
	if sha == "" && stagedPath != "" {
		if h, err := hashFileSHA256(stagedPath); err == nil {
			sha = h
		}
	}
	if fileSize <= 0 && stagedPath != "" {
		if info, err := os.Stat(stagedPath); err == nil && info.Mode().IsRegular() {
			fileSize = info.Size()
		}
	}
	if sha != "" {
		for _, row := range m.bySHA[sha] {
			cm := collectionMatch(row.track, duration)
			cm.Kind = "exact"
			record(cm)
		}
		if fileSize > 0 {
			for _, row := range m.bySize[fileSize] {
				if _, already := found[row.track.ID]; already {
					continue
				}
				full := resolveCollectionPath(m.libDir, row.path)
				if full == "" {
					continue
				}
				if trackSHA, err := hashFileSHA256(full); err == nil && trackSHA == sha {
					cm := collectionMatch(row.track, duration)
					cm.Kind = "exact"
					record(cm)
				}
			}
		}
	}

	// 2. Cached acoustic fingerprint matches when the staged file hash is already indexed.
	if sha != "" && len(m.fpIndex) > 0 && len(m.fpByTrack) > 0 {
		if stagedAudio, ok := m.fpIndex[sha]; ok {
			for _, row := range m.rows {
				if err := ctx.Err(); err != nil {
					break
				}
				if existing, ok := found[row.track.ID]; ok && existing.Kind == "exact" {
					continue
				}
				targetAudio, ok := m.fpByTrack[row.track.ID]
				if !ok {
					continue
				}
				if res, err := fingerprint.Compare(ctx, stagedAudio, targetAudio); err == nil && res.Duplicate {
					cm := collectionMatch(row.track, duration)
					cm.Kind = "fingerprint"
					record(cm)
				}
			}
		}
	}

	// 3. Metadata matches (with "Artist - Title" fallback when artist tag is blank).
	metaArtist, metaTitle := strings.TrimSpace(artist), strings.TrimSpace(title)
	if metaArtist == "" && metaTitle != "" {
		base := strings.TrimSuffix(metaTitle, filepath.Ext(metaTitle))
		if a, t := SplitArtistTitle(base); a != "" {
			metaArtist, metaTitle = a, t
		}
	}
	for _, cm := range m.index.Match(metaArtist, metaTitle, duration) {
		cm.Kind = "metadata"
		record(cm)
	}

	if len(found) == 0 {
		return nil
	}
	out := make([]CollectionMatch, 0, len(found))
	for _, cm := range found {
		out = append(out, cm)
	}
	slices.SortFunc(out, func(a, b CollectionMatch) int {
		if a.TrackID < b.TrackID {
			return -1
		}
		if a.TrackID > b.TrackID {
			return 1
		}
		return 0
	})
	return out
}

func matchKindRank(kind string) int {
	switch kind {
	case "exact":
		return 3
	case "fingerprint":
		return 2
	case "metadata":
		return 1
	default:
		return 0
	}
}

func resolveCollectionPath(libDir, stored string) string {
	if stored == "" {
		return ""
	}
	if filepath.IsAbs(stored) {
		return stored
	}
	if libDir == "" {
		return ""
	}
	return filepath.Join(libDir, filepath.FromSlash(stored))
}

func hashFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
