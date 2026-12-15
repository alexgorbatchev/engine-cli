package duplicate

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/details"
	"github.com/alexgorbatchev/engine-cli/internal/fingerprint"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/identity"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

type AudioOptions struct {
	IDs           []int64  `json:"ids"`
	Refs          []string `json:"refs"`
	Playlist      string   `json:"playlist"`
	UnscannedOnly bool     `json:"unscanned_only"`
	Generate      bool     `json:"-"`
}
type AudioItem struct {
	ID              int64              `json:"id"`
	SHA256          string             `json:"sha256,omitempty"`
	Cached          bool               `json:"cached"`
	DurationSeconds float64            `json:"duration_seconds,omitempty"`
	Error           *details.ItemError `json:"error,omitempty"`
}
type AudioMatch struct {
	IDs [2]int64 `json:"ids"`
	fingerprint.Match
}
type AudioReport struct {
	Profile              string       `json:"profile"`
	TotalTracks          int          `json:"total_tracks"`
	FingerprintedCount   int          `json:"fingerprinted_count"`
	UnfingerprintedCount int          `json:"unfingerprinted_count"`
	Items                []AudioItem  `json:"items"`
	Groups               []Group      `json:"groups"`
	Matches              []AudioMatch `json:"matches"`
	Pairs                []AudioMatch `json:"pairs,omitempty"`
	// UndoCoverage is reported by a scan that may store fingerprints: one Undo of it
	// restores the fingerprint index as it was, so it removes only the fingerprints
	// this scan added and restores any it replaced.
	UndoCoverage *undocoverage.Coverage `json:"undo_coverage,omitempty"`
}

// AudioGroups reads only unless Generate explicitly requests missing evidence.
// Every candidate pair is retained, while groups require all-to-all agreement.
func AudioGroups(ctx context.Context, d *sql.DB, lib string, o AudioOptions) (*AudioReport, error) {
	if len(o.Refs) > 0 {
		if len(o.IDs) > 0 {
			return nil, fmt.Errorf("choose refs or ids")
		}
		if err := details.ValidateRefs(o.Refs); err != nil {
			return nil, err
		}
		ids, err := identity.ResolveBatch(ctx, d, lib, "track", o.Refs)
		if err != nil {
			return nil, err
		}
		o.IDs = ids
	}
	if len(o.IDs) > 0 {
		if err := details.Validate(o.IDs); err != nil {
			return nil, err
		}
	}
	tracks, err := readTracks(ctx, d)
	if err != nil {
		return nil, err
	}
	if err := attachReferences(ctx, d, tracks); err != nil {
		return nil, err
	}
	attachTrackExtras(ctx, d, lib, tracks)
	memberships, err := readPlaylistMemberships(ctx, d, tracks)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]Track, len(tracks))
	for i, t := range tracks {
		if names, ok := memberships[t.ID]; ok {
			tracks[i].Playlists = names
		}
		byID[t.ID] = tracks[i]
	}
	ids := o.IDs
	if len(ids) == 0 && o.Playlist != "" {
		pl, err := db.FindPlaylist(ctx, d, o.Playlist)
		if err != nil {
			return nil, err
		}
		if pl == nil {
			return nil, &progress.Error{Code: "playlist_not_found", Cause: fmt.Errorf("playlist %q not found", o.Playlist)}
		}
		plTracks, err := db.GetPlaylistTracks(ctx, d, pl.ID)
		if err != nil {
			return nil, err
		}
		for _, pt := range plTracks {
			ids = append(ids, pt.ID)
		}
	}
	if len(ids) == 0 && o.Playlist == "" {
		for _, t := range tracks {
			ids = append(ids, t.ID)
		}
	}
	index, err := fingerprint.Load(lib)
	if err != nil {
		return nil, err
	}
	if o.UnscannedOnly && len(ids) > 0 {
		filtered := make([]int64, 0, len(ids))
		for _, id := range ids {
			t, ok := byID[id]
			if !ok {
				continue
			}
			p := t.Path
			if !filepath.IsAbs(p) {
				p = filepath.Join(lib, filepath.FromSlash(p))
			}
			if h, hErr := fingerprint.FileHash(ctx, p); hErr == nil {
				if a, cached := index[h]; cached && a.Profile == fingerprint.Profile {
					continue
				}
			}
			filtered = append(filtered, id)
		}
		ids = filtered
	}
	r := &AudioReport{
		Profile:     fingerprint.Profile,
		TotalTracks: len(tracks),
		Items:       []AudioItem{},
		Groups:      []Group{},
		Matches:     []AudioMatch{},
	}
	stored := make(map[string]bool, len(index))
	for hash := range index {
		stored[hash] = true
	}
	added, replaced := map[string]bool{}, map[string]bool{}
	available := map[int64]fingerprint.Audio{}
	dirty := false
	ffmpegChecked := false
	for i, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		t, ok := byID[id]
		item := AudioItem{ID: id}
		if !ok {
			item.Error = &details.ItemError{Code: "not_found", Message: "Track is not in this library."}
		} else {
			var a fingerprint.Audio
			item, a, err = audioItemChecked(ctx, lib, t, index, o.Generate, &ffmpegChecked)
			if err != nil {
				return nil, err
			}
			if item.Error == nil {
				available[id] = a
				if a.Duration > 0 {
					item.DurationSeconds = a.Duration
				}
				dirty = dirty || !item.Cached
				if !item.Cached {
					if stored[item.SHA256] {
						replaced[item.SHA256] = true
					} else {
						added[item.SHA256] = true
					}
				}
			}
		}
		r.Items = append(r.Items, item)
		progress.Item(progress.Range(ctx, 0, 80), "fingerprint", i+1, len(ids))
	}
	r.FingerprintedCount = len(available)
	if len(ids) >= len(available) {
		r.UnfingerprintedCount = len(ids) - len(available)
	}
	includePairs := len(o.IDs) > 0 && len(o.IDs) <= 50
	if err := r.groupAudio(ctx, lib, tracks, available, index, includePairs); err != nil {
		return nil, err
	}
	if dirty {
		if err := fingerprint.Save(ctx, lib, index); err != nil {
			return nil, err
		}
	} else if o.Generate {
		history.DiscardIfUnchanged(ctx)
	}
	if o.Generate {
		coverage := undocoverage.Of(
			undocoverage.RemovesAdded(len(added), undocoverage.UnitFingerprint),
			undocoverage.RestoresValues(len(replaced), undocoverage.UnitFingerprint),
		)
		r.UndoCoverage = &coverage
	}
	return r, nil
}

func audioItem(ctx context.Context, lib string, t Track, index fingerprint.Index, generate bool) (AudioItem, fingerprint.Audio, error) {
	checked := false
	return audioItemChecked(ctx, lib, t, index, generate, &checked)
}

func audioItemChecked(ctx context.Context, lib string, t Track, index fingerprint.Index, generate bool, ffmpegChecked *bool) (AudioItem, fingerprint.Audio, error) {
	item := AudioItem{ID: t.ID}
	path := t.Path
	if !filepath.IsAbs(path) {
		path = filepath.Join(lib, filepath.FromSlash(path))
	}
	hash, err := fingerprint.FileHash(ctx, path)
	if err != nil {
		if ctx.Err() != nil {
			return item, fingerprint.Audio{}, ctx.Err()
		}
		item.Error = &details.ItemError{Code: "audio_unavailable", Message: progress.PublicError(err)}
		return item, fingerprint.Audio{}, nil
	}
	item.SHA256 = hash
	if a, ok := index[hash]; ok && a.Profile == fingerprint.Profile {
		item.Cached = true
		return item, a, nil
	}
	if !generate {
		item.Error = &details.ItemError{Code: "fingerprint_missing", Message: "Run track duplicate scan to fingerprint this audio."}
		return item, fingerprint.Audio{}, nil
	}
	if !*ffmpegChecked {
		if err := fingerprint.CheckFFmpeg(ctx); err != nil {
			return item, fingerprint.Audio{}, err
		}
		*ffmpegChecked = true
	}
	f, err := fingerprint.Analyze(ctx, path)
	if err != nil {
		if ctx.Err() != nil {
			return item, fingerprint.Audio{}, ctx.Err()
		}
		item.Error = &details.ItemError{Code: "fingerprint_failed", Message: progress.PublicError(err)}
		return item, fingerprint.Audio{}, nil
	}
	if f.SHA256 != hash {
		return item, fingerprint.Audio{}, fmt.Errorf("audio changed during fingerprint scan")
	}
	index[hash] = f.Audio
	return item, f.Audio, nil
}

func (r *AudioReport) groupAudio(ctx context.Context, lib string, tracks []Track, available map[int64]fingerprint.Audio, index fingerprint.Index, includePairs bool) error {
	pairs := map[[2]int64]bool{}
	pairOffsets := map[[2]int64]float64{}
	for i, a := range tracks {
		fa, ok := available[a.ID]
		if !ok {
			continue
		}
		for _, b := range tracks[i+1:] {
			fb, ok := available[b.ID]
			if !ok {
				continue
			}
			m, err := fingerprint.Compare(ctx, fa, fb)
			if err != nil {
				return err
			}
			ids := [2]int64{a.ID, b.ID}
			if includePairs {
				r.Pairs = append(r.Pairs, AudioMatch{IDs: ids, Match: m})
			}
			if m.Duplicate {
				pairs[ids] = true
				pairOffsets[ids] = m.OffsetSeconds
				r.Matches = append(r.Matches, AudioMatch{IDs: ids, Match: m})
			}
		}
		progress.Item(progress.Range(ctx, 80, 99), "duplicate.compare", i+1, len(tracks))
	}
	hashes := make(map[int64]string, len(r.Items))
	for _, item := range r.Items {
		hashes[item.ID] = item.SHA256
	}
	var groups []Group
	for _, t := range tracks {
		fa, ok := available[t.ID]
		if !ok {
			continue
		}
		t.SHA256 = hashes[t.ID]
		if fa.Duration > 0 {
			t.DurationSeconds = fa.Duration
		}
		placed := false
		for i, g := range groups {
			matches := true
			for _, other := range g.Tracks {
				if !pairs[[2]int64{other.ID, t.ID}] {
					matches = false
					break
				}
			}
			if matches {
				groups[i].Tracks = append(groups[i].Tracks, t)
				placed = true
				break
			}
		}
		if !placed {
			groups = append(groups, Group{MatchMethod: "audio", Tracks: []Track{t}})
		}
	}
	for _, g := range groups {
		if len(g.Tracks) > 1 {
			verified := true
			g.AudioVerified = &verified
			g.MatchMethod = "audio"
			var offsets []AlignmentOffset
			for i := 0; i < len(g.Tracks); i++ {
				for j := i + 1; j < len(g.Tracks); j++ {
					ids := [2]int64{g.Tracks[i].ID, g.Tracks[j].ID}
					if off, ok := pairOffsets[ids]; ok {
						offsets = append(offsets, AlignmentOffset{IDs: ids, OffsetSeconds: off})
					}
				}
			}
			g.AlignmentOffsets = offsets
			enrichGroup(ctx, lib, &g, index)
			r.Groups = append(r.Groups, g)
		}
	}
	return nil
}
