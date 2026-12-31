package playlist

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

const PlaylistRemovePlanStaleCode = "playlist_remove_plan_stale"

// BatchDeleteOptions configures reviewed batch playlist removal.
type BatchDeleteOptions struct {
	Identifiers []string `json:"identifiers"`
	Exclude     []string `json:"exclude"`
	Force       bool     `json:"force"`
	DryRun      bool     `json:"dry_run"`
	PlanToken   string   `json:"plan_token"`
}

// BatchDeleteItem describes one playlist in a batch removal plan.
type BatchDeleteItem struct {
	ID         int64  `json:"id"`
	Title      string `json:"title"`
	ParentPath string `json:"parent_path,omitempty"`
	TrackCount int    `json:"track_count"`
	HasChild   bool   `json:"has_children"`
	Excluded   bool   `json:"excluded"`
}

// BatchDeletePlan is the dry-run preview for batch playlist.rm.
type BatchDeletePlan struct {
	TotalCount    int                   `json:"total_count"`
	IncludedCount int                   `json:"included_count"`
	ExcludedCount int                   `json:"excluded_count"`
	Items         []BatchDeleteItem     `json:"items"`
	PlanToken     string                `json:"plan_token"`
	UndoCoverage  undocoverage.Coverage `json:"undo_coverage"`
}

// BatchDeleteResult reports batch-removed playlists under one history entry.
type BatchDeleteResult struct {
	Deleted   []BatchDeleteItem `json:"deleted"`
	Count     int               `json:"count"`
	Unchanged bool              `json:"unchanged,omitempty"`
}

// PlanBatchDelete reviews multiple playlist removals without mutating the database.
func PlanBatchDelete(ctx context.Context, database *sql.DB, opts BatchDeleteOptions) (*BatchDeletePlan, error) {
	if database == nil {
		return nil, fmt.Errorf("database cannot be nil")
	}
	if len(opts.Identifiers) == 0 {
		return nil, fmt.Errorf("identifiers must not be empty")
	}

	allPlaylists, err := db.GetAllPlaylists(ctx, database)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]db.Playlist, len(allPlaylists))
	hasChild := make(map[int64]bool, len(allPlaylists))
	for _, p := range allPlaylists {
		byID[p.ID] = p
		if p.ParentListID > 0 {
			hasChild[p.ParentListID] = true
		}
	}

	excluded := make(map[int64]bool, len(opts.Exclude))
	for _, raw := range opts.Exclude {
		if id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); err == nil && id > 0 {
			excluded[id] = true
			continue
		}
		if pl, err := db.FindPlaylist(ctx, database, raw); err == nil && pl != nil {
			excluded[pl.ID] = true
		}
	}

	seen := make(map[int64]bool, len(opts.Identifiers))
	items := make([]BatchDeleteItem, 0, len(opts.Identifiers))
	for _, ident := range opts.Identifiers {
		target, err := db.FindPlaylist(ctx, database, ident)
		if err != nil {
			return nil, fmt.Errorf("finding playlist %q: %w", ident, err)
		}
		if target == nil {
			return nil, &progress.Error{Code: "playlist_not_found", Cause: fmt.Errorf("playlist %q not found", ident)}
		}
		if seen[target.ID] {
			continue
		}
		seen[target.ID] = true
		tracks, err := db.GetPlaylistTracks(ctx, database, target.ID)
		if err != nil {
			return nil, err
		}
		if !opts.Force && (hasChild[target.ID] || len(tracks) > 0) {
			return nil, &progress.Error{
				Code:  "playlist_not_empty",
				Cause: fmt.Errorf("playlist %q (ID %d) is not empty", target.Title, target.ID),
			}
		}
		items = append(items, BatchDeleteItem{
			ID:         target.ID,
			Title:      target.Title,
			ParentPath: parentPath(byID, target.ParentListID),
			TrackCount: len(tracks),
			HasChild:   hasChild[target.ID],
			Excluded:   excluded[target.ID],
		})
	}

	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	plan := &BatchDeletePlan{
		TotalCount: len(items),
		Items:      items,
	}
	for _, it := range items {
		if it.Excluded {
			plan.ExcludedCount++
		} else {
			plan.IncludedCount++
		}
	}
	raw, err := json.Marshal(plan.Items)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	plan.PlanToken = hex.EncodeToString(sum[:])
	plan.UndoCoverage = undocoverage.Of(undocoverage.RestoresRemoved(removedWithDescendants(items, allPlaylists), undocoverage.UnitPlaylist))
	return plan, nil
}

// ApplyBatchDelete verifies the reviewed plan token and deletes all included playlists.
func ApplyBatchDelete(ctx context.Context, database *sql.DB, opts BatchDeleteOptions) (*BatchDeleteResult, error) {
	plan, err := PlanBatchDelete(ctx, database, opts)
	if err != nil {
		return nil, err
	}
	if opts.PlanToken != "" && plan.PlanToken != opts.PlanToken {
		return nil, &progress.Error{
			Code:  PlaylistRemovePlanStaleCode,
			Cause: fmt.Errorf("playlists changed since removal was reviewed"),
		}
	}
	// Removing a folder removes what it holds, so a chosen playlist inside
	// another chosen folder is already gone once that folder is deleted.
	all, err := db.GetAllPlaylists(ctx, database)
	if err != nil {
		return nil, err
	}
	covered := coveredByChosenFolder(plan.Items, all)
	deleted := make([]BatchDeleteItem, 0, plan.IncludedCount)
	for i, item := range plan.Items {
		progress.Item(progress.Range(ctx, 10, 95), "playlist.rm", i+1, len(plan.Items))
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if item.Excluded {
			continue
		}
		if !covered[item.ID] {
			if err := db.DeletePlaylist(ctx, database, item.ID, opts.Force); err != nil {
				return nil, err
			}
		}
		deleted = append(deleted, item)
	}
	return &BatchDeleteResult{
		Deleted:   deleted,
		Count:     len(deleted),
		Unchanged: len(deleted) == 0,
	}, nil
}

func parentPath(byID map[int64]db.Playlist, parentID int64) string {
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

// coveredByChosenFolder reports the playlists that sit inside another included
// playlist, at any depth.
func coveredByChosenFolder(items []BatchDeleteItem, all []db.Playlist) map[int64]bool {
	parents := make(map[int64]int64, len(all))
	for _, p := range all {
		parents[p.ID] = p.ParentListID
	}
	included := make(map[int64]bool, len(items))
	for _, item := range items {
		included[item.ID] = !item.Excluded
	}
	covered := map[int64]bool{}
	for _, item := range items {
		seen := map[int64]bool{item.ID: true}
		for id := parents[item.ID]; id > 0 && !seen[id]; id = parents[id] {
			seen[id] = true
			if included[id] {
				covered[item.ID] = true
				break
			}
		}
	}
	return covered
}

// removedWithDescendants counts the playlists a batch removal deletes: every included
// playlist and, since removing a folder removes what it holds, all of its descendants.
// The collection snapshot brings each of them back with its tracks on Undo.
func removedWithDescendants(items []BatchDeleteItem, all []db.Playlist) int {
	children := make(map[int64][]int64, len(all))
	for _, p := range all {
		children[p.ParentListID] = append(children[p.ParentListID], p.ID)
	}
	removed := map[int64]bool{}
	var walk func(int64)
	walk = func(id int64) {
		if removed[id] {
			return
		}
		removed[id] = true
		for _, child := range children[id] {
			walk(child)
		}
	}
	for _, it := range items {
		if !it.Excluded {
			walk(it.ID)
		}
	}
	return len(removed)
}
