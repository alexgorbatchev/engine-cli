package smartlist

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

type ConversionPlan struct {
	UUID         string                `json:"uuid"`
	Title        string                `json:"title"`
	ParentID     int64                 `json:"parent_id"`
	ParentPath   string                `json:"parent_path"`
	TrackCount   int                   `json:"track_count"`
	Tracks       []ConversionTrack     `json:"tracks"`
	CanApply     bool                  `json:"can_apply"`
	PlanToken    string                `json:"plan_token"`
	UndoCoverage undocoverage.Coverage `json:"undo_coverage"`
}

type ConversionTrack struct {
	ID     int64  `json:"id"`
	Title  string `json:"title"`
	Artist string `json:"artist"`
}

type ConversionTarget struct {
	UUID     string `json:"uuid"`
	Title    string `json:"title"`
	ParentID *int64 `json:"parent_id"`
}

type ConversionOptions struct {
	ConversionTarget
	PlanToken string `json:"plan_token"`
}

type ConversionResult struct {
	UUID       string `json:"uuid"`
	PlaylistID int64  `json:"playlist_id"`
	Title      string `json:"title"`
	TrackCount int    `json:"track_count"`
}

type conversion struct {
	plan      ConversionPlan
	inventory *db.SmartlistInventory
}

// PreviewConversion observes one snapshot, including the destination name and
// membership. Applying always recomputes this plan before the first write.
func PreviewConversion(ctx context.Context, d *sql.DB, libraryFolder string, target ConversionTarget) (*ConversionPlan, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	c, err := planConversion(ctx, tx, libraryFolder, target)
	if err != nil {
		return nil, err
	}
	return &c.plan, nil
}

func planConversion(ctx context.Context, d db.Reader, libraryFolder string, target ConversionTarget) (*conversion, error) {
	name, raw, err := read(ctx, d, target.UUID)
	if err != nil {
		return nil, err
	}
	name, err = title(name)
	if err != nil {
		return nil, err
	}
	inventory, err := db.ReadSmartlistInventoryFrom(ctx, d)
	if err != nil {
		return nil, err
	}
	if len(inventory.Issues) > 0 {
		return nil, failure("smartlist_paths_damaged")
	}
	plan := ConversionPlan{UUID: target.UUID}
	if target.ParentID == nil {
		for _, row := range inventory.Saved {
			if row.UUID == target.UUID {
				plan.ParentPath = row.ParentPath
				break
			}
		}
		for _, row := range inventory.Playlists {
			if row.Path == plan.ParentPath {
				plan.ParentID = row.ID
				break
			}
		}
	} else {
		plan.ParentID = *target.ParentID
		for _, row := range inventory.Playlists {
			if row.ID == plan.ParentID {
				plan.ParentPath = row.Path
				break
			}
		}
		if plan.ParentID != 0 && plan.ParentPath == "" {
			return nil, failure("smartlist_parent_not_found")
		}
	}
	paths := make(map[string]bool, len(inventory.Playlists)+len(inventory.Saved))
	for _, row := range inventory.Playlists {
		// Semicolons in titles can alias paths at another hierarchy depth.
		paths[row.Path] = true
	}
	for _, row := range inventory.Saved {
		if row.ParentPath == plan.ParentPath {
			paths[row.ParentPath+row.Name+";"] = true
		}
	}
	plan.Title = strings.TrimSpace(target.Title)
	if plan.Title == "" {
		plan.Title = conversionName(name, plan.ParentPath, paths)
	} else if paths[plan.ParentPath+plan.Title+";"] {
		return nil, failure("smartlist_conversion_name_conflict")
	}
	ids, err := MatchingIDs(ctx, d, target.UUID, libraryFolder)
	if err != nil {
		return nil, err
	}
	plan.Tracks, err = conversionTracks(ctx, d, ids)
	if err != nil {
		return nil, err
	}
	plan.TrackCount = len(plan.Tracks)
	plan.CanApply = plan.TrackCount > 0
	encoded, err := json.Marshal(struct {
		Plan  ConversionPlan
		Name  string
		Rules string
	}{plan, name, raw})
	if err != nil {
		return nil, err
	}
	plan.PlanToken = fmt.Sprintf("%x", sha256.Sum256(encoded))
	// The conversion creates one static playlist and keeps the smart playlist; the
	// collection snapshot removes the new playlist.
	plan.UndoCoverage = undocoverage.Of(undocoverage.RemovesAdded(1, undocoverage.UnitPlaylist))
	return &conversion{plan: plan, inventory: inventory}, nil
}

func conversionTracks(ctx context.Context, d db.Reader, ids []int64) ([]ConversionTrack, error) {
	encoded, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := d.QueryContext(ctx, `SELECT id, COALESCE(NULLIF(title, ''), filename, ''), COALESCE(artist, '')
		FROM Track WHERE id IN (SELECT value FROM json_each(?)) ORDER BY id`, string(encoded))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tracks := make([]ConversionTrack, 0, len(ids))
	for rows.Next() {
		var track ConversionTrack
		if err := rows.Scan(&track.ID, &track.Title, &track.Artist); err != nil {
			return nil, err
		}
		tracks = append(tracks, track)
	}
	return tracks, rows.Err()
}

func conversionName(name, parentPath string, paths map[string]bool) string {
	for suffix := 1; ; suffix++ {
		candidate := name
		if suffix > 1 {
			candidate = fmt.Sprintf("%s %d", name, suffix)
		}
		if !paths[parentPath+candidate+";"] {
			return candidate
		}
	}
}

func Convert(ctx context.Context, d *sql.DB, libraryFolder string, opts ConversionOptions) (*ConversionResult, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	c, err := planConversion(ctx, tx, libraryFolder, opts.ConversionTarget)
	if err != nil {
		switch progress.ErrorCode(err) {
		case "smartlist_conversion_name_conflict", "smartlist_parent_not_found":
			return nil, failure("smartlist_conversion_changed")
		}
		return nil, err
	}
	if opts.PlanToken == "" || opts.PlanToken != c.plan.PlanToken {
		return nil, failure("smartlist_conversion_changed")
	}
	if !c.plan.CanApply {
		return nil, failure("smartlist_conversion_empty")
	}
	id, err := db.CreatePlaylist(ctx, tx, c.plan.Title, c.plan.ParentID, false)
	if err != nil {
		return nil, err
	}
	// Ordinary insert triggers only maintain the ordinary sibling chain. Move
	// terminal Smartlist links before the new ordinary tail without editing rules.
	for _, row := range c.inventory.Saved {
		if row.ParentPath == c.plan.ParentPath && row.NextPath == "" && row.NextUUID == "" {
			if _, err := tx.ExecContext(ctx, `UPDATE Smartlist SET nextPlaylistPath=?,nextListUuid='' WHERE listUuid=?`, c.plan.ParentPath+c.plan.Title+";", row.UUID); err != nil {
				return nil, err
			}
		}
	}
	for _, track := range c.plan.Tracks {
		if _, err := db.AddTrackToPlaylist(ctx, tx, id, track.ID); err != nil {
			return nil, err
		}
	}
	final, err := db.ReadSmartlistInventoryFrom(ctx, tx)
	if err != nil {
		return nil, err
	}
	if len(final.Issues) > 0 {
		return nil, failure("smartlist_paths_damaged")
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &ConversionResult{UUID: opts.UUID, PlaylistID: id, Title: c.plan.Title, TrackCount: c.plan.TrackCount}, nil
}
