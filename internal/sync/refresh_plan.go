package sync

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
	"sort"
	"strconv"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/mediapath"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

const RefreshPlanStaleCode = "refresh_plan_stale"

// RefreshExclusion drops a single track-and-field change from a reviewed refresh.
type RefreshExclusion struct {
	TrackID int64  `json:"track_id"`
	Field   string `json:"field"`
}

// RefreshOptions configures reviewed or scoped metadata refresh from disk files.
type RefreshOptions struct {
	Identifiers   []string           `json:"identifiers"`
	Playlist      string             `json:"playlist"`
	Policy        string             `json:"policy"`
	ReplaceFields []string           `json:"replace_fields"`
	Exclude       []RefreshExclusion `json:"exclude"`
	DryRun        bool               `json:"dry_run"`
	PlanToken     string             `json:"plan_token"`
}

// RefreshChange describes one planned field update on one track.
type RefreshChange struct {
	Key       string `json:"key"`
	TrackID   int64  `json:"track_id"`
	Title     string `json:"title,omitempty"`
	Artist    string `json:"artist,omitempty"`
	Field     string `json:"field"`
	Before    string `json:"before"`
	After     string `json:"after"`
	WillClear bool   `json:"will_clear"`
	Excluded  bool   `json:"excluded"`
}

// RefreshPlan is the dry-run preview for library.refresh.
type RefreshPlan struct {
	TotalTracks    int                   `json:"total_tracks"`
	ChangedTracks  int                   `json:"changed_tracks"`
	ChangeCount    int                   `json:"change_count"`
	IncludedCount  int                   `json:"included_count"`
	ExcludedCount  int                   `json:"excluded_count"`
	WillClearCount int                   `json:"will_clear_count"`
	MissingCount   int                   `json:"missing_count"`
	Policy         string                `json:"policy"`
	ReplaceFields  []string              `json:"replace_fields"`
	Items          []RefreshChange       `json:"items"`
	PlanToken      string                `json:"plan_token"`
	UndoCoverage   undocoverage.Coverage `json:"undo_coverage"`
}

// RefreshResult reports applied metadata refreshes and stays compatible with SyncReport.
type RefreshResult struct {
	SyncReport
	TrackIDs       []int64 `json:"track_ids"`
	ChangesApplied int     `json:"changes_applied"`
	Unchanged      bool    `json:"unchanged,omitempty"`
	Partial        bool    `json:"partial,omitempty"`
}

// PlanRefresh inspects on-disk audio files without writing to the database and
// returns per-track, per-field diffs with a bound plan_token.
func PlanRefresh(ctx context.Context, database *sql.DB, musicBaseDir string, opts RefreshOptions, runnerOpt ...CommandRunner) (*RefreshPlan, error) {
	progress.Stage(ctx, "refresh.plan", 10)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if database == nil {
		return nil, fmt.Errorf("database cannot be nil")
	}
	if musicBaseDir == "" {
		return nil, fmt.Errorf("empty music base directory")
	}
	runner := defaultRunner
	if len(runnerOpt) > 0 && runnerOpt[0] != nil {
		runner = runnerOpt[0]
	}

	policy := opts.Policy
	if policy == "" {
		policy = "fill_empty"
	}
	if policy != "fill_empty" && policy != "replace" {
		return nil, &progress.Error{Code: "invalid_parameters", Cause: fmt.Errorf("policy must be fill_empty or replace")}
	}
	replaceSet := make(map[string]bool, len(opts.ReplaceFields))
	normalizedReplace := make([]string, 0, len(opts.ReplaceFields))
	for _, f := range opts.ReplaceFields {
		field := strings.ToLower(strings.TrimSpace(f))
		if field == "" || replaceSet[field] {
			continue
		}
		replaceSet[field] = true
		normalizedReplace = append(normalizedReplace, field)
	}
	sort.Strings(normalizedReplace)

	excluded := make(map[string]bool, len(opts.Exclude))
	for _, ex := range opts.Exclude {
		key := refreshChangeKey(ex.TrackID, strings.ToLower(strings.TrimSpace(ex.Field)))
		excluded[key] = true
	}

	tracks, err := resolveRefreshTracks(ctx, database, opts.Identifiers, opts.Playlist)
	if err != nil {
		return nil, err
	}

	items := make([]RefreshChange, 0)
	missingCount := 0

	for i, t := range tracks {
		progress.Item(progress.Range(ctx, 10, 90), "refresh.tracks", i+1, len(tracks))
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pathStr := t.PathString()
		if pathStr == "" {
			missingCount++
			continue
		}
		fullPath := mediapath.Resolve(musicBaseDir, pathStr)
		info, statErr := os.Stat(fullPath)
		if statErr != nil {
			if errors.Is(statErr, fs.ErrNotExist) {
				missingCount++
				continue
			}
			return nil, refreshFailure(ctx, "library_refresh_stat_failed", statErr)
		}

		// File size always updates when different.
		if t.FileBytes.Int64 != info.Size() {
			key := refreshChangeKey(t.ID, "file_bytes")
			items = append(items, RefreshChange{
				Key:      key,
				TrackID:  t.ID,
				Title:    t.Title.String,
				Artist:   t.Artist.String,
				Field:    "file_bytes",
				Before:   strconv.FormatInt(t.FileBytes.Int64, 10),
				After:    strconv.FormatInt(info.Size(), 10),
				Excluded: excluded[key],
			})
		}

		probeOut, errProbe := runner(ctx, "ffprobe",
			"-v", "error",
			"-show_entries", "format_tags=title,artist,album,genre,date,year",
			"-of", "json",
			fullPath,
		)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if errProbe != nil || len(probeOut) == 0 {
			continue
		}
		var pData struct {
			Format struct {
				Tags struct {
					Title  string `json:"title"`
					Artist string `json:"artist"`
					Album  string `json:"album"`
					Genre  string `json:"genre"`
					Date   string `json:"date"`
					Year   string `json:"year"`
				} `json:"tags"`
			} `json:"format"`
		}
		if json.Unmarshal(probeOut, &pData) != nil {
			continue
		}
		tags := pData.Format.Tags
		yearVal := ""
		dateStr := tags.Date
		if dateStr == "" {
			dateStr = tags.Year
		}
		if len(dateStr) >= 4 {
			if y, errY := strconv.Atoi(dateStr[:4]); errY == nil && y > 0 {
				yearVal = strconv.Itoa(y)
			}
		}
		currentYear := ""
		if t.Year.Valid && t.Year.Int64 > 0 {
			currentYear = strconv.FormatInt(t.Year.Int64, 10)
		}

		candidates := []struct {
			field  string
			before string
			after  string
		}{
			{"title", t.Title.String, strings.TrimSpace(tags.Title)},
			{"artist", t.Artist.String, strings.TrimSpace(tags.Artist)},
			{"album", t.Album.String, strings.TrimSpace(tags.Album)},
			{"genre", t.Genre.String, strings.TrimSpace(tags.Genre)},
			{"year", currentYear, yearVal},
		}

		for _, c := range candidates {
			canReplace := policy == "replace" || replaceSet[c.field]
			if c.before == c.after {
				continue
			}
			if c.before != "" && !canReplace {
				continue
			}
			// Under fill_empty, never clear a field; under replace/opt-in field, an empty file tag clears it.
			if c.after == "" && !canReplace {
				continue
			}
			key := refreshChangeKey(t.ID, c.field)
			items = append(items, RefreshChange{
				Key:       key,
				TrackID:   t.ID,
				Title:     t.Title.String,
				Artist:    t.Artist.String,
				Field:     c.field,
				Before:    c.before,
				After:     c.after,
				WillClear: c.before != "" && c.after == "",
				Excluded:  excluded[key],
			})
		}
	}

	// Sort WillClear items first, then by track_id and field for deterministic review and token stability.
	sort.Slice(items, func(i, j int) bool {
		if items[i].WillClear != items[j].WillClear {
			return items[i].WillClear
		}
		if items[i].TrackID != items[j].TrackID {
			return items[i].TrackID < items[j].TrackID
		}
		return items[i].Field < items[j].Field
	})

	changedTrackSet := make(map[int64]bool)
	includedCount := 0
	excludedCount := 0
	willClearCount := 0
	for _, item := range items {
		if item.Excluded {
			excludedCount++
			continue
		}
		includedCount++
		changedTrackSet[item.TrackID] = true
		if item.WillClear {
			willClearCount++
		}
	}

	plan := &RefreshPlan{
		TotalTracks:    len(tracks),
		ChangedTracks:  len(changedTrackSet),
		ChangeCount:    len(items),
		IncludedCount:  includedCount,
		ExcludedCount:  excludedCount,
		WillClearCount: willClearCount,
		MissingCount:   missingCount,
		Policy:         policy,
		ReplaceFields:  normalizedReplace,
		Items:          items,
	}
	plan.UndoCoverage = undocoverage.Of(undocoverage.RestoresValues(plan.ChangedTracks, undocoverage.UnitTrack))
	token, err := hashRefreshPlan(plan)
	if err != nil {
		return nil, err
	}
	plan.PlanToken = token
	return plan, nil
}

// ApplyRefresh verifies the reviewed plan token and applies included track field updates,
// stopping cleanly between tracks on cancellation.
func ApplyRefresh(ctx context.Context, database *sql.DB, musicBaseDir string, opts RefreshOptions, runnerOpt ...CommandRunner) (*RefreshResult, error) {
	plan, err := PlanRefresh(ctx, database, musicBaseDir, opts, runnerOpt...)
	if err != nil {
		return nil, err
	}
	if opts.PlanToken != "" && plan.PlanToken != opts.PlanToken {
		return nil, &progress.Error{
			Code:  RefreshPlanStaleCode,
			Cause: fmt.Errorf("tracks or files changed since refresh was reviewed"),
		}
	}

	byTrack := make(map[int64][]RefreshChange)
	trackOrder := make([]int64, 0)
	for _, item := range plan.Items {
		if item.Excluded {
			continue
		}
		if _, exists := byTrack[item.TrackID]; !exists {
			trackOrder = append(trackOrder, item.TrackID)
		}
		byTrack[item.TrackID] = append(byTrack[item.TrackID], item)
	}

	result := &RefreshResult{
		SyncReport: SyncReport{
			TotalDBTracks: plan.TotalTracks,
			MissingCount:  plan.MissingCount,
		},
		TrackIDs: make([]int64, 0, len(trackOrder)),
	}

	for i, trackID := range trackOrder {
		progress.Item(progress.Range(ctx, 10, 95), "refresh.apply", i+1, len(trackOrder))
		if err := ctx.Err(); err != nil {
			result.Partial = len(result.TrackIDs) > 0
			return result, err
		}
		t, err := db.FindTrack(ctx, database, strconv.FormatInt(trackID, 10))
		if err != nil || t == nil {
			return result, &progress.Error{Code: RefreshPlanStaleCode, Cause: fmt.Errorf("track %d no longer exists", trackID)}
		}
		changes := byTrack[trackID]
		for _, ch := range changes {
			applyRefreshField(t, ch.Field, ch.After)
		}
		if err := db.UpdateTrackMetadata(ctx, database, t); err != nil {
			result.Partial = len(result.TrackIDs) > 0
			return result, refreshFailure(ctx, "library_refresh_write_failed", err)
		}
		result.UpdatedCount++
		result.ChangesApplied += len(changes)
		result.TrackIDs = append(result.TrackIDs, trackID)
	}
	result.Unchanged = result.UpdatedCount == 0
	return result, nil
}

func applyRefreshField(t *db.Track, field, value string) {
	switch field {
	case "file_bytes":
		if size, err := strconv.ParseInt(value, 10, 64); err == nil {
			t.FileBytes = sql.NullInt64{Int64: size, Valid: true}
		}
	case "title":
		t.Title = sql.NullString{String: value, Valid: value != ""}
	case "artist":
		t.Artist = sql.NullString{String: value, Valid: value != ""}
	case "album":
		t.Album = sql.NullString{String: value, Valid: value != ""}
	case "genre":
		t.Genre = sql.NullString{String: value, Valid: value != ""}
	case "year":
		if value == "" {
			t.Year = sql.NullInt64{Valid: false}
		} else if y, err := strconv.ParseInt(value, 10, 64); err == nil {
			t.Year = sql.NullInt64{Int64: y, Valid: true}
		}
	}
}

func resolveRefreshTracks(ctx context.Context, database *sql.DB, identifiers []string, playlistID string) ([]db.Track, error) {
	if len(identifiers) > 0 {
		seen := make(map[int64]bool, len(identifiers))
		out := make([]db.Track, 0, len(identifiers))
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
				out = append(out, *t)
			}
		}
		return out, nil
	}
	if strings.TrimSpace(playlistID) != "" {
		pl, err := db.FindPlaylist(ctx, database, playlistID)
		if err != nil {
			return nil, err
		}
		if pl == nil {
			return nil, &progress.Error{Code: "playlist_not_found", Cause: fmt.Errorf("playlist %q not found", playlistID)}
		}
		return db.GetPlaylistTracks(ctx, database, pl.ID)
	}
	return db.GetAllTracks(ctx, database)
}

func refreshChangeKey(trackID int64, field string) string {
	return fmt.Sprintf("%d:%s", trackID, field)
}

func hashRefreshPlan(plan *RefreshPlan) (string, error) {
	raw, err := json.Marshal(struct {
		Policy        string          `json:"policy"`
		ReplaceFields []string        `json:"replace_fields"`
		Items         []RefreshChange `json:"items"`
	}{
		Policy:        plan.Policy,
		ReplaceFields: plan.ReplaceFields,
		Items:         plan.Items,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
