// Package duplicate finds candidate duplicates and consolidates explicitly selected tracks.
package duplicate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/fingerprint"
	"github.com/alexgorbatchev/engine-cli/internal/identity"
	"github.com/alexgorbatchev/engine-cli/internal/playhistory"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/nateranda/djtools/engine"
)

// Track contains comparison information. Matching metadata is not proof of identical audio.
type Track struct {
	Ref             string   `json:"ref,omitempty"`
	ID              int64    `json:"id"`
	Title           string   `json:"title"`
	Color           string   `json:"color"`
	Artist          string   `json:"artist"`
	Album           string   `json:"album"`
	Filename        string   `json:"filename"`
	Path            string   `json:"path"`
	Folder          string   `json:"folder,omitempty"`
	Length          int64    `json:"length"`
	DurationSeconds float64  `json:"duration_seconds,omitempty"`
	Bitrate         int64    `json:"bitrate"`
	FileBytes       int64    `json:"file_bytes"`
	SHA256          string   `json:"sha256,omitempty"`
	FileType        string   `json:"file_type"`
	BPM             float64  `json:"bpm,omitempty"`
	Key             *int64   `json:"key,omitempty"`
	RatingStars     int      `json:"rating_stars"`
	PlayCount       *int     `json:"play_count,omitempty"`
	LastPlayed      *int64   `json:"last_played,omitempty"`
	TimeLastPlayed  int64    `json:"time_last_played"`
	IsPlayed        bool     `json:"is_played"`
	IsAvailable     bool     `json:"is_available"`
	DateAdded       int64    `json:"date_added,omitempty"`
	HasCues         bool     `json:"has_cues"`
	HasLoops        bool     `json:"has_loops"`
	HasGrid         bool     `json:"has_grid"`
	CueCount        int      `json:"cue_count"`
	LoopCount       int      `json:"loop_count"`
	Playlists       []string `json:"playlists"`
	originID        int64
	originUUID      string
	perfHash        string
	hasPerfRow      bool
}

type Group struct {
	GroupKey              string            `json:"group_key,omitempty"`
	MatchMethod           string            `json:"match_method,omitempty"`
	AudioVerified         *bool             `json:"audio_verified,omitempty"`
	SameLength            bool              `json:"same_length"`
	AlignmentOffsets      []AlignmentOffset `json:"alignment_offsets,omitempty"`
	RecommendedKeepID     *int64            `json:"recommended_keep_id,omitempty"`
	RecommendedReason     string            `json:"recommended_reason,omitempty"`
	RecommendedReasonCode string            `json:"recommended_reason_code,omitempty"`
	ClearCut              bool              `json:"clear_cut"`
	Tracks                []Track           `json:"tracks"`
}

// Both database connections and transactions support consistent comparison reads.
type reader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func readTracks(ctx context.Context, d reader) ([]Track, error) {
	rows, err := d.QueryContext(ctx, `SELECT t.id,COALESCE(t.title,''),COALESCE(t.artist,''),COALESCE(t.album,''),
	COALESCE(t.filename,''),COALESCE(t.path,''),COALESCE(t.length,0),COALESCE(t.bitrate,0),
	COALESCE(t.fileBytes,0),COALESCE(t.fileType,''),COALESCE(t.timeLastPlayed,0),COALESCE(t.isPlayed,0),
	COALESCE(t.bpmAnalyzed,0),COALESCE(t.bpm,0),t.key,COALESCE(t.rating,0),COALESCE(t.isAvailable,1),COALESCE(t.dateAdded,0),
	p.trackId IS NOT NULL,p.beatData,p.quickCues,p.loops,p.trackData,
	COALESCE(t.originTrackId,0),COALESCE(t.originDatabaseUuid,'')
	FROM Track t LEFT JOIN PerformanceData p ON p.trackId=t.id ORDER BY t.id`)
	if err != nil {
		return nil, fmt.Errorf("reading duplicate candidates: %w", err)
	}
	defer rows.Close()
	var tracks []Track
	for rows.Next() {
		t := Track{Playlists: []string{}}
		var bpmAnalyzed float64
		var bpmInt int64
		var keyVal sql.NullInt64
		var rating int
		var beatData, quickCues, loops, trackData []byte
		if err := rows.Scan(
			&t.ID, &t.Title, &t.Artist, &t.Album, &t.Filename, &t.Path, &t.Length, &t.Bitrate,
			&t.FileBytes, &t.FileType, &t.TimeLastPlayed, &t.IsPlayed,
			&bpmAnalyzed, &bpmInt, &keyVal, &rating, &t.IsAvailable, &t.DateAdded,
			&t.hasPerfRow, &beatData, &quickCues, &loops, &trackData,
			&t.originID, &t.originUUID,
		); err != nil {
			return nil, err
		}
		if bpmAnalyzed > 0 {
			t.BPM = bpmAnalyzed
		} else if bpmInt > 0 {
			t.BPM = float64(bpmInt)
		}
		if keyVal.Valid {
			k := keyVal.Int64
			t.Key = &k
		}
		if rating > 0 {
			t.RatingStars = rating / 20
			if t.RatingStars > 5 {
				t.RatingStars = 5
			}
		}
		if t.Length > 0 {
			t.DurationSeconds = float64(t.Length)
		}
		t.HasCues = len(quickCues) > 0
		t.HasLoops = len(loops) > 0
		t.HasGrid = len(beatData) > 0
		if t.HasCues || t.HasLoops || t.HasGrid {
			if decoded, err := engine.DecodeSavedPerformance(beatData, quickCues, loops); err == nil {
				t.CueCount = len(decoded.HotCues)
				t.LoopCount = len(decoded.Loops)
				if t.CueCount > 0 {
					t.HasCues = true
				}
				if t.LoopCount > 0 {
					t.HasLoops = true
				}
			}
		}
		t.perfHash = hashPerformance(t.hasPerfRow, beatData, quickCues, loops, trackData)
		tracks = append(tracks, t)
	}
	return tracks, rows.Err()
}

func hashPerformance(hasRow bool, blobs ...[]byte) string {
	h := sha256.New()
	if hasRow {
		h.Write([]byte{1})
	} else {
		h.Write([]byte{0})
	}
	for _, b := range blobs {
		if b == nil {
			h.Write([]byte{0})
		} else {
			h.Write([]byte{1})
			h.Write(b)
		}
		h.Write([]byte{0xff})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func validateMode(mode string) error {
	switch mode {
	case "all", "metadata", "filename-len":
		return nil
	}
	return fmt.Errorf("unknown duplicate type %q; use all, metadata, or filename-len", mode)
}

// List returns deterministic, non-overlapping connected groups of candidates.
func List(ctx context.Context, d *sql.DB, mode string) ([]Group, error) {
	if err := validateMode(mode); err != nil {
		return nil, err
	}
	tracks, err := readTracks(ctx, d)
	if err != nil {
		return nil, err
	}
	if err := attachReferences(ctx, d, tracks); err != nil {
		return nil, err
	}
	lib, err := identity.LibraryPath(ctx, d)
	if err != nil {
		return nil, err
	}
	attachTrackExtras(ctx, d, lib, tracks)
	groups := groupTracks(tracks, mode)
	if len(groups) == 0 {
		return groups, nil
	}
	var grouped []Track
	for _, g := range groups {
		grouped = append(grouped, g.Tracks...)
	}
	memberships, err := readPlaylistMemberships(ctx, d, grouped)
	if err != nil {
		return nil, err
	}
	index, _ := fingerprint.Load(lib)
	for i := range groups {
		for j := range groups[i].Tracks {
			track := &groups[i].Tracks[j]
			if names, ok := memberships[track.ID]; ok {
				track.Playlists = names
			}
		}
		enrichGroup(ctx, lib, &groups[i], index)
		progress.Item(ctx, "track.duplicate.list", i+1, len(groups))
	}
	return groups, nil
}

func attachTrackExtras(ctx context.Context, d db.Querier, lib string, tracks []Track) {
	counts, _ := playhistory.TrackCounts(ctx, lib, d)
	for i := range tracks {
		tracks[i].Folder = relativeFolder(lib, tracks[i].Path)
		if counts != nil {
			if p, ok := counts[tracks[i].ID]; ok {
				c := p.Count
				tracks[i].PlayCount = &c
				if p.LastPlayed > 0 {
					lp := p.LastPlayed
					tracks[i].LastPlayed = &lp
				}
			} else {
				zero := 0
				tracks[i].PlayCount = &zero
			}
		}
		if tracks[i].LastPlayed == nil && tracks[i].TimeLastPlayed > 0 {
			lp := tracks[i].TimeLastPlayed
			tracks[i].LastPlayed = &lp
		}
	}
}

func enrichGroup(ctx context.Context, lib string, g *Group, index fingerprint.Index) {
	ids := make([]int64, len(g.Tracks))
	for i, t := range g.Tracks {
		ids[i] = t.ID
	}
	g.GroupKey = canonicalGroupKey(ids)

	// Check cached fingerprints (read-only) for decoded duration, audio agreement, and alignment offsets.
	if len(index) > 0 && lib != "" {
		cached := make(map[int64]fingerprint.Audio, len(g.Tracks))
		for i := range g.Tracks {
			p := g.Tracks[i].Path
			if !filepath.IsAbs(p) {
				p = filepath.Join(lib, filepath.FromSlash(p))
			}
			hash := g.Tracks[i].SHA256
			if hash == "" {
				var err error
				hash, err = fingerprint.FileHash(ctx, p)
				if err != nil {
					continue
				}
			}
			g.Tracks[i].SHA256 = hash
			if a, ok := index[hash]; ok && a.Profile == fingerprint.Profile {
				cached[g.Tracks[i].ID] = a
				if a.Duration > 0 {
					g.Tracks[i].DurationSeconds = a.Duration
				}
			}
		}
		if len(cached) == len(g.Tracks) && len(g.Tracks) >= 2 {
			allAgree := true
			var offsets []AlignmentOffset
			for i := 0; i < len(g.Tracks); i++ {
				for j := i + 1; j < len(g.Tracks); j++ {
					m, err := fingerprint.Compare(ctx, cached[g.Tracks[i].ID], cached[g.Tracks[j].ID])
					if err != nil || !m.Duplicate {
						allAgree = false
						continue
					}
					offsets = append(offsets, AlignmentOffset{
						IDs:           [2]int64{g.Tracks[i].ID, g.Tracks[j].ID},
						OffsetSeconds: m.OffsetSeconds,
					})
				}
			}
			g.AudioVerified = &allAgree
			if len(offsets) > 0 {
				g.AlignmentOffsets = offsets
			}
			if allAgree && g.MatchMethod != "audio" {
				g.MatchMethod = "audio"
			}
		}
	}

	g.SameLength = groupSameLength(g.Tracks)
	g.RecommendedKeepID, g.RecommendedReason, g.RecommendedReasonCode = recommendBestCopy(g.Tracks)
	audioOK := g.AudioVerified == nil || *g.AudioVerified
	g.ClearCut = g.RecommendedKeepID != nil && audioOK && ((g.AudioVerified != nil && *g.AudioVerified) || g.SameLength)
}

func normalized(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func groupTracks(tracks []Track, mode string) []Group {
	// A track can connect a metadata group and a filename group. Union their
	// roots so it is reported once, even when several matching rules overlap.
	parents := make([]int, len(tracks))
	for i := range parents {
		parents[i] = i
	}
	root := func(i int) int {
		for parents[i] != i {
			parents[i] = parents[parents[i]]
			i = parents[i]
		}
		return i
	}
	type key struct {
		kind, first, second string
		length              int64
	}
	seen := make(map[key]int)
	matchedFilename := make(map[int]bool)
	matchedMetadata := make(map[int]bool)
	for i, t := range tracks {
		var keys []key
		if a, b := normalized(t.Artist), normalized(t.Title); mode != "filename-len" && a != "" && b != "" {
			keys = append(keys, key{kind: "metadata", first: a, second: b})
		}
		if f := normalized(t.Filename); mode != "metadata" && f != "" && t.Length > 0 {
			keys = append(keys, key{kind: "filename", first: f, length: t.Length})
		}
		for _, k := range keys {
			if prev, ok := seen[k]; ok {
				ri, rp := root(i), root(prev)
				parents[ri] = rp
				if k.kind == "filename" {
					matchedFilename[i] = true
					matchedFilename[prev] = true
				} else {
					matchedMetadata[i] = true
					matchedMetadata[prev] = true
				}
			} else {
				seen[k] = i
			}
		}
	}
	byRoot := make(map[int][]Track)
	rootFilename := make(map[int]bool)
	rootMetadata := make(map[int]bool)
	for i, t := range tracks {
		r := root(i)
		byRoot[r] = append(byRoot[r], t)
		if matchedFilename[i] {
			rootFilename[r] = true
		}
		if matchedMetadata[i] {
			rootMetadata[r] = true
		}
	}
	groups := make([]Group, 0)
	for r, ts := range byRoot {
		if len(ts) > 1 {
			method := "metadata"
			if rootFilename[r] && !rootMetadata[r] {
				method = "filename_length"
			} else if rootFilename[r] && mode == "filename-len" {
				method = "filename_length"
			} else if rootFilename[r] {
				method = "filename_length"
			}
			groups = append(groups, Group{MatchMethod: method, Tracks: ts})
		}
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].Tracks[0].ID < groups[j].Tracks[0].ID })
	return groups
}

func lookup(tracks []Track, id int64) (Track, error) {
	for _, t := range tracks {
		if t.ID == id {
			return t, nil
		}
	}
	return Track{}, fmt.Errorf("track ID %d not found in collection", id)
}

// Inspect includes playlists resolved through the track's persistent origin identity.
func Inspect(ctx context.Context, d *sql.DB, id int64) (*Track, error) {
	tracks, err := readTracks(ctx, d)
	if err != nil {
		return nil, err
	}
	t, err := lookup(tracks, id)
	if err != nil {
		return nil, err
	}
	selected := []Track{t}
	if err := attachReferences(ctx, d, selected); err != nil {
		return nil, err
	}
	lib, err := identity.LibraryPath(ctx, d)
	if err != nil {
		return nil, err
	}
	attachTrackExtras(ctx, d, lib, selected)
	t = selected[0]
	memberships, err := readPlaylistMemberships(ctx, d, selected)
	if err != nil {
		return nil, err
	}
	if names, ok := memberships[t.ID]; ok {
		t.Playlists = names
	}
	p := t.Path
	if !filepath.IsAbs(p) {
		p = filepath.Join(lib, filepath.FromSlash(p))
	}
	if hash, err := fingerprint.FileHash(ctx, p); err == nil {
		t.SHA256 = hash
		if index, err := fingerprint.Load(lib); err == nil {
			if a, ok := index[hash]; ok && a.Profile == fingerprint.Profile && a.Duration > 0 {
				t.DurationSeconds = a.Duration
			}
		}
	} else if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return &t, nil
}

// readPlaylistMemberships names the playlists that directly contain each track.
func readPlaylistMemberships(ctx context.Context, d reader, tracks []Track) (map[int64][]string, error) {
	ids := make([]int64, len(tracks))
	for i, t := range tracks {
		ids[i] = t.ID
	}
	memberships, err := db.PlaylistMemberships(ctx, d, ids)
	if err != nil {
		return nil, fmt.Errorf("reading duplicate playlist memberships: %w", err)
	}
	names := make(map[int64][]string, len(memberships))
	for id, playlists := range memberships {
		for _, p := range playlists {
			names[id] = append(names[id], p.Title)
		}
	}
	return names, nil
}
