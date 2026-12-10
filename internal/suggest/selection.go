// Package suggest generates read-only metadata cleanup proposals.
package suggest

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/details"
)

// Selection chooses tracks directly, through playlists (optionally including
// descendant sub-playlists), or across the whole library.
// Selectors are library-scoped positive IDs or opaque entity references.
type Selection struct {
	Tracks              []string `json:"tracks"`
	Playlists           []string `json:"playlists"`
	IncludeSubplaylists bool     `json:"include_subplaylists,omitempty"`
	Library             bool     `json:"library,omitempty"`
}

func (s Selection) Validate() error {
	modes := 0
	if len(s.Tracks) > 0 {
		modes++
	}
	if len(s.Playlists) > 0 {
		modes++
	}
	if s.Library {
		modes++
	}
	if modes != 1 {
		return fmt.Errorf("provide tracks, playlists, or library")
	}
	if s.IncludeSubplaylists && len(s.Playlists) == 0 {
		return fmt.Errorf("include_subplaylists requires playlists")
	}
	if s.Library {
		return nil
	}
	selectors, kind := s.Tracks, "track"
	if len(s.Playlists) > 0 {
		selectors, kind = s.Playlists, "playlist"
	}
	if len(selectors) > details.MaxItems {
		return fmt.Errorf("provide at most %d selectors", details.MaxItems)
	}
	for _, selector := range selectors {
		if strings.HasPrefix(selector, "eng:") {
			parts := strings.Split(selector, ":")
			if len(parts) == 4 && parts[1] != "" && parts[2] == kind && parts[3] != "" {
				continue
			}
		} else if id, err := strconv.ParseInt(selector, 10, 64); err == nil && id > 0 {
			continue
		}
		return fmt.Errorf("use positive %s IDs or %s references", kind, kind)
	}
	return nil
}

// selectTracks resolves the entire selection before any LLM call. Missing
// selectors fail the request, and overlapping selections keep first-seen order.
func selectTracks(ctx context.Context, d *sql.DB, s Selection) (*details.Report, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	ids := []int64{}
	seen := map[int64]bool{}
	add := func(id int64) {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if s.Library {
		rows, err := d.QueryContext(ctx, "SELECT id FROM Track ORDER BY id")
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			add(id)
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	for _, selector := range s.Tracks {
		t, err := db.FindTrack(ctx, d, selector)
		if err != nil {
			return nil, err
		}
		if t == nil {
			return nil, fmt.Errorf("track %s is not in this library", selector)
		}
		add(t.ID)
	}
	playlistIDs := []int64{}
	seenPlaylist := map[int64]bool{}
	addPlaylist := func(id int64) {
		if !seenPlaylist[id] {
			seenPlaylist[id] = true
			playlistIDs = append(playlistIDs, id)
		}
	}
	for _, selector := range s.Playlists {
		p, err := db.FindPlaylist(ctx, d, selector)
		if err != nil {
			return nil, err
		}
		if p == nil {
			return nil, fmt.Errorf("playlist %s is not in this library", selector)
		}
		addPlaylist(p.ID)
	}
	if s.IncludeSubplaylists && len(playlistIDs) > 0 {
		expanded, err := expandDescendantPlaylists(ctx, d, playlistIDs)
		if err != nil {
			return nil, err
		}
		playlistIDs = expanded
	}
	for _, pid := range playlistIDs {
		tracks, err := db.GetPlaylistTracks(ctx, d, pid)
		if err != nil {
			return nil, err
		}
		for _, t := range tracks {
			add(t.ID)
		}
	}
	result := &details.Report{Items: []details.Item{}}
	for start := 0; start < len(ids); start += details.MaxItems {
		batch, err := details.Read(ctx, d, nil, "track", ids[start:min(start+details.MaxItems, len(ids))])
		if err != nil {
			return nil, err
		}
		result.Items = append(result.Items, batch.Items...)
	}
	return result, nil
}

// expandDescendantPlaylists appends all descendant playlists under the selected
// roots in breadth-first order without revisiting cycles or duplicates.
func expandDescendantPlaylists(ctx context.Context, d *sql.DB, roots []int64) ([]int64, error) {
	rows, err := d.QueryContext(ctx, "SELECT id, parentListId FROM Playlist ORDER BY id")
	if err != nil {
		return nil, err
	}
	children := map[int64][]int64{}
	for rows.Next() {
		var id, parent int64
		if err := rows.Scan(&id, &parent); err != nil {
			rows.Close()
			return nil, err
		}
		if parent > 0 {
			children[parent] = append(children[parent], id)
		}
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	ordered := make([]int64, 0, len(roots))
	seen := map[int64]bool{}
	queue := append([]int64(nil), roots...)
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if seen[cur] {
			continue
		}
		seen[cur] = true
		ordered = append(ordered, cur)
		queue = append(queue, children[cur]...)
	}
	return ordered, nil
}
