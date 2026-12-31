package track

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/mediapath"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/regularfile"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

const RelocatePlanStaleCode = "relocate_plan_stale"

// RelocateOptions configures prefix relocation or moved-file search review and apply.
type RelocateOptions struct {
	From        string   `json:"from"`
	To          string   `json:"to"`
	SearchRoot  string   `json:"search_root"`
	Identifiers []string `json:"identifiers"`
	Exclude     []string `json:"exclude"`
	Include     []string `json:"include"`
	DryRun      bool     `json:"dry_run"`
	PlanToken   string   `json:"plan_token"`
}

// RelocateItem describes one planned or applied track relocation.
type RelocateItem struct {
	TrackID       int64  `json:"track_id"`
	Title         string `json:"title,omitempty"`
	Artist        string `json:"artist,omitempty"`
	OldPath       string `json:"old_path"`
	NewPath       string `json:"new_path"`
	Status        string `json:"status"`
	Reason        string `json:"reason,omitempty"`
	ExpectedBytes int64  `json:"expected_bytes,omitempty"`
	ActualBytes   int64  `json:"actual_bytes,omitempty"`
	Excluded      bool   `json:"excluded"`
}

// RelocatePlan is the reviewed dry-run result for track.relocate.
type RelocatePlan struct {
	Mode             string                `json:"mode"`
	From             string                `json:"from,omitempty"`
	To               string                `json:"to,omitempty"`
	SearchRoot       string                `json:"search_root,omitempty"`
	MatchedCount     int                   `json:"matched_count"`
	FoundCount       int                   `json:"found_count"`
	NotFoundCount    int                   `json:"not_found_count"`
	SizeDiffersCount int                   `json:"size_differs_count"`
	ApplicableCount  int                   `json:"applicable_count"`
	ExcludedCount    int                   `json:"excluded_count"`
	Items            []RelocateItem        `json:"items"`
	PlanToken        string                `json:"plan_token"`
	UndoCoverage     undocoverage.Coverage `json:"undo_coverage"`
}

// RelocateResult reports the applied relocations.
type RelocateResult struct {
	Updated   int            `json:"updated"`
	TrackIDs  []int64        `json:"track_ids"`
	Unchanged bool           `json:"unchanged,omitempty"`
	Items     []RelocateItem `json:"items,omitempty"`
}

// PlanRelocate computes a read-only relocation plan with disk existence and size checks.
func PlanRelocate(ctx context.Context, database *sql.DB, libDir string, opts RelocateOptions) (*RelocatePlan, error) {
	if database == nil {
		return nil, fmt.Errorf("database cannot be nil")
	}
	searchRoot := strings.TrimSpace(opts.SearchRoot)
	mode := "prefix"
	if searchRoot != "" {
		mode = "search"
	} else {
		if err := db.ValidateRelocatePrefixes(opts.From, opts.To); err != nil {
			return nil, err
		}
	}

	tracks, err := selectRelocateTracks(ctx, database, opts.Identifiers)
	if err != nil {
		return nil, err
	}
	excluded := buildTrackExcludeSet(ctx, database, opts.Exclude)
	included := buildTrackExcludeSet(ctx, database, opts.Include)

	var items []RelocateItem
	if mode == "search" {
		items, err = planSearchRelocate(ctx, libDir, searchRoot, tracks, excluded, included)
		if err != nil {
			return nil, err
		}
	} else {
		items, err = planPrefixRelocate(ctx, libDir, opts.From, opts.To, tracks, excluded, included)
		if err != nil {
			return nil, err
		}
	}

	plan := &RelocatePlan{
		Mode:       mode,
		From:       opts.From,
		To:         opts.To,
		SearchRoot: searchRoot,
		Items:      items,
	}
	if plan.Items == nil {
		plan.Items = []RelocateItem{}
	}
	for _, item := range plan.Items {
		plan.MatchedCount++
		switch item.Status {
		case "found":
			plan.FoundCount++
		case "size_differs":
			plan.SizeDiffersCount++
		default:
			plan.NotFoundCount++
		}
		if item.Excluded {
			plan.ExcludedCount++
		} else if item.NewPath != "" && item.NewPath != item.OldPath {
			plan.ApplicableCount++
		}
	}
	// Relocation changes stored paths only; files stay where they are.
	plan.UndoCoverage = undocoverage.Of(undocoverage.RestoresValues(plan.ApplicableCount, undocoverage.UnitPath))
	token, err := hashRelocatePlan(plan)
	if err != nil {
		return nil, err
	}
	plan.PlanToken = token
	return plan, nil
}

// ApplyRelocate validates the reviewed plan token and updates included tracks atomically.
func ApplyRelocate(ctx context.Context, database *sql.DB, libDir string, opts RelocateOptions) (*RelocateResult, error) {
	plan, err := PlanRelocate(ctx, database, libDir, opts)
	if err != nil {
		return nil, err
	}
	if opts.PlanToken != "" && plan.PlanToken != opts.PlanToken {
		return nil, &progress.Error{
			Code:  RelocatePlanStaleCode,
			Cause: fmt.Errorf("tracks or files changed since relocation was reviewed"),
		}
	}
	applied := make([]RelocateItem, 0, plan.ApplicableCount)
	trackIDs := make([]int64, 0, plan.ApplicableCount)
	moved := make([]db.Track, 0, plan.ApplicableCount)
	for i, item := range plan.Items {
		progress.Item(progress.Range(ctx, 10, 95), "relocate.tracks", i+1, len(plan.Items))
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if item.Excluded || item.NewPath == "" || item.NewPath == item.OldPath {
			continue
		}
		t, err := db.FindTrack(ctx, database, strconv.FormatInt(item.TrackID, 10))
		if err != nil || t == nil {
			return nil, &progress.Error{Code: RelocatePlanStaleCode, Cause: fmt.Errorf("track %d no longer exists", item.TrackID)}
		}
		t.Path = sql.NullString{String: item.NewPath, Valid: true}
		t.Filename = sql.NullString{String: filepath.Base(strings.ReplaceAll(item.NewPath, `\`, "/")), Valid: true}
		moved = append(moved, *t)
		applied = append(applied, item)
		trackIDs = append(trackIDs, t.ID)
	}
	if err := db.UpdateTrackPaths(ctx, database, moved); err != nil {
		return nil, err
	}
	return &RelocateResult{
		Updated:   len(applied),
		TrackIDs:  trackIDs,
		Unchanged: len(applied) == 0,
		Items:     applied,
	}, nil
}

func selectRelocateTracks(ctx context.Context, database *sql.DB, identifiers []string) ([]db.Track, error) {
	if len(identifiers) == 0 {
		return db.GetAllTracks(ctx, database)
	}
	seen := make(map[int64]bool, len(identifiers))
	result := make([]db.Track, 0, len(identifiers))
	for _, id := range identifiers {
		t, err := db.FindTrack(ctx, database, id)
		if err != nil {
			return nil, err
		}
		if t == nil {
			return nil, &progress.Error{Code: "track_not_found", Cause: fmt.Errorf("track %q not found", id)}
		}
		if !seen[t.ID] {
			seen[t.ID] = true
			result = append(result, *t)
		}
	}
	return result, nil
}

func buildTrackExcludeSet(ctx context.Context, database *sql.DB, exclude []string) map[int64]bool {
	set := make(map[int64]bool, len(exclude))
	for _, raw := range exclude {
		if id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); err == nil && id > 0 {
			set[id] = true
			continue
		}
		if t, err := db.FindTrack(ctx, database, raw); err == nil && t != nil {
			set[t.ID] = true
		}
	}
	return set
}

func planPrefixRelocate(ctx context.Context, libDir, from, to string, tracks []db.Track, excluded, included map[int64]bool) ([]RelocateItem, error) {
	items := make([]RelocateItem, 0)
	for i, t := range tracks {
		progress.Item(progress.Range(ctx, 10, 90), "relocate.plan", i+1, len(tracks))
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		oldPath := t.PathString()
		if oldPath == "" {
			continue
		}
		newPath, _, matched, err := db.RelocatePath(oldPath, from, to)
		if err != nil {
			return nil, fmt.Errorf("relocating track %d: %w", t.ID, err)
		}
		if !matched {
			continue
		}
		status, reason, actualSize := probeCandidate(libDir, newPath, t.FileBytes)
		isExcluded := excluded[t.ID] || (status != "found" && !included[t.ID])
		items = append(items, RelocateItem{
			TrackID:       t.ID,
			Title:         t.Title.String,
			Artist:        t.Artist.String,
			OldPath:       oldPath,
			NewPath:       newPath,
			Status:        status,
			Reason:        reason,
			ExpectedBytes: t.FileBytes.Int64,
			ActualBytes:   actualSize,
			Excluded:      isExcluded,
		})
	}
	return items, nil
}

type indexedAudio struct {
	path string
	size int64
}

func planSearchRelocate(ctx context.Context, libDir, searchRoot string, tracks []db.Track, excluded, included map[int64]bool) ([]RelocateItem, error) {
	absRoot, err := filepath.Abs(searchRoot)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(absRoot)
	if err != nil || !info.IsDir() {
		return nil, &progress.Error{Code: "search_root_unavailable", Cause: fmt.Errorf("search folder %q is not an accessible directory", searchRoot)}
	}
	byName := make(map[string][]indexedAudio)
	err = filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		st, statErr := d.Info()
		if statErr != nil || !st.Mode().IsRegular() {
			return nil
		}
		key := strings.ToLower(d.Name())
		byName[key] = append(byName[key], indexedAudio{path: path, size: st.Size()})
		return nil
	})
	if err != nil {
		return nil, err
	}

	absLib, _ := filepath.Abs(libDir)
	items := make([]RelocateItem, 0)
	for i, t := range tracks {
		progress.Item(progress.Range(ctx, 10, 90), "relocate.search", i+1, len(tracks))
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		oldPath := t.PathString()
		if oldPath == "" {
			continue
		}
		// Only search for tracks whose current file is missing on disk.
		resolved := mediapath.Resolve(libDir, oldPath)
		if f, openErr := regularfile.Open(resolved); openErr == nil {
			_ = f.Close()
			continue
		}
		base := strings.ToLower(filepath.Base(strings.ReplaceAll(oldPath, `\`, "/")))
		candidates := byName[base]
		item := RelocateItem{
			TrackID:       t.ID,
			Title:         t.Title.String,
			Artist:        t.Artist.String,
			OldPath:       oldPath,
			ExpectedBytes: t.FileBytes.Int64,
		}
		switch {
		case len(candidates) == 0:
			item.Status = "not_found"
			item.Reason = "file_not_found"
			item.Excluded = true
		default:
			var exact []indexedAudio
			if t.FileBytes.Valid && t.FileBytes.Int64 > 0 {
				for _, c := range candidates {
					if c.size == t.FileBytes.Int64 {
						exact = append(exact, c)
					}
				}
			}
			switch {
			case len(exact) == 1:
				item.NewPath = storedCandidatePath(absLib, exact[0].path)
				item.ActualBytes = exact[0].size
				item.Status = "found"
				item.Excluded = excluded[t.ID]
			case len(exact) > 1:
				sort.Slice(exact, func(a, b int) bool { return exact[a].path < exact[b].path })
				item.NewPath = storedCandidatePath(absLib, exact[0].path)
				item.ActualBytes = exact[0].size
				item.Status = "ambiguous"
				item.Reason = "multiple_matches"
				item.Excluded = true
			case len(candidates) == 1 && (!t.FileBytes.Valid || t.FileBytes.Int64 <= 0):
				item.NewPath = storedCandidatePath(absLib, candidates[0].path)
				item.ActualBytes = candidates[0].size
				item.Status = "found"
				item.Excluded = excluded[t.ID]
			case len(candidates) == 1:
				item.NewPath = storedCandidatePath(absLib, candidates[0].path)
				item.ActualBytes = candidates[0].size
				item.Status = "size_differs"
				item.Reason = "size_differs"
				item.Excluded = excluded[t.ID] || !included[t.ID]
			default:
				sort.Slice(candidates, func(a, b int) bool { return candidates[a].path < candidates[b].path })
				item.NewPath = storedCandidatePath(absLib, candidates[0].path)
				item.ActualBytes = candidates[0].size
				item.Status = "ambiguous"
				item.Reason = "multiple_matches"
				item.Excluded = true
			}
		}
		items = append(items, item)
	}
	return items, nil
}

func storedCandidatePath(absLib, candidatePath string) string {
	if absLib != "" {
		if rel, err := filepath.Rel(absLib, candidatePath); err == nil && filepath.IsLocal(rel) {
			return filepath.ToSlash(rel)
		}
	}
	return candidatePath
}

func probeCandidate(libDir, newPath string, expectedBytes sql.NullInt64) (string, string, int64) {
	resolved := mediapath.Resolve(libDir, newPath)
	file, err := regularfile.Open(resolved)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "not_found", "file_not_found", 0
		}
		return "not_found", "audio_unreadable", 0
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "not_found", "audio_unreadable", 0
	}
	if expectedBytes.Valid && expectedBytes.Int64 > 0 && expectedBytes.Int64 != info.Size() {
		return "size_differs", "size_differs", info.Size()
	}
	return "found", "", info.Size()
}

func hashRelocatePlan(plan *RelocatePlan) (string, error) {
	raw, err := json.Marshal(struct {
		Mode       string         `json:"mode"`
		From       string         `json:"from"`
		To         string         `json:"to"`
		SearchRoot string         `json:"search_root"`
		Items      []RelocateItem `json:"items"`
	}{
		Mode:       plan.Mode,
		From:       plan.From,
		To:         plan.To,
		SearchRoot: plan.SearchRoot,
		Items:      plan.Items,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
