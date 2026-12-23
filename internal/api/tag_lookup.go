package api

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/mediapath"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/track"
)

type lookupTagsParams struct {
	TrackIDs        []int64 `json:"track_ids"`
	PlaylistID      int64   `json:"playlist_id"`
	ReplaceExisting bool    `json:"replace_existing"`
}

func (p lookupTagsParams) validate() error {
	if p.PlaylistID < 0 || ((p.PlaylistID > 0) == (len(p.TrackIDs) > 0)) {
		return fmt.Errorf("choose track IDs or one playlist")
	}
	if len(p.TrackIDs) > track.MaxMetadataBatch {
		return fmt.Errorf("choose between 1 and %d tracks", track.MaxMetadataBatch)
	}
	seen := make(map[int64]bool, len(p.TrackIDs))
	for _, id := range p.TrackIDs {
		if id <= 0 || seen[id] {
			return fmt.Errorf("choose each track once using a positive track ID")
		}
		seen[id] = true
	}
	return nil
}

func (lookupTagsParams) operationLimits() map[string]int {
	return itemLimits(track.MaxMetadataBatch, "track_ids")
}

type lookupTagReviewParams track.LookupTagReview

func (p lookupTagReviewParams) validate() error               { return track.LookupTagReview(p).Validate() }
func (p lookupTagReviewParams) operationPreview() bool        { return p.DryRun }
func (p lookupTagReviewParams) operationCollectionRead() bool { return p.DryRun }
func (lookupTagReviewParams) operationLimits() map[string]int {
	return itemLimits(track.MaxMetadataBatch, "picks")
}

type tagLookupRow struct {
	TrackID int64               `json:"track_id"`
	Title   string              `json:"title"`
	Artist  string              `json:"artist"`
	Status  string              `json:"status"`
	Source  string              `json:"source,omitempty"`
	Changes []track.FieldChange `json:"changes"`
}

type tagLookupReport struct {
	Tracks []tagLookupRow `json:"tracks"`
}

type tagLookupTarget struct {
	id    int64
	track *db.Track
}

func (p lookupTagsParams) targets(ctx context.Context, d *sql.DB) ([]tagLookupTarget, error) {
	if p.PlaylistID > 0 {
		playlist, err := db.FindPlaylist(ctx, d, strconv.FormatInt(p.PlaylistID, 10))
		if err != nil {
			return nil, err
		}
		if playlist == nil {
			return nil, &progress.Error{Code: "not_found", Cause: fmt.Errorf("playlist %d is missing", p.PlaylistID)}
		}
		picks, err := db.GetPlaylistTracks(ctx, d, p.PlaylistID)
		if err != nil {
			return nil, err
		}
		// Membership can repeat a track. Review and apply each track once.
		seen := map[int64]bool{}
		targets := make([]tagLookupTarget, 0, len(picks))
		for i := range picks {
			if id := picks[i].ID; !seen[id] {
				targets = append(targets, tagLookupTarget{id, &picks[i]})
				seen[id] = true
			}
		}
		if len(targets) > track.MaxMetadataBatch {
			return nil, &progress.Error{Code: "batch_limit_exceeded", Cause: fmt.Errorf("select at most %d playlist tracks at a time", track.MaxMetadataBatch)}
		}
		return targets, nil
	}
	targets := make([]tagLookupTarget, 0, len(p.TrackIDs))
	for _, id := range p.TrackIDs {
		row, err := db.GetTrackByID(ctx, d, id)
		if err != nil {
			return nil, err
		}
		targets = append(targets, tagLookupTarget{id, row})
	}
	return targets, nil
}

func (s *Server) lookupTagsOperation() operation {
	// External lookup must never run inside the rerunnable collection read.
	return define("track.metadata.lookup", false, nil, func(ctx context.Context, p lookupTagsParams) (any, error) {
		rows, err := history.ReadSmartlistSafe(ctx, s.config.LibraryDir, func(ctx context.Context) ([]tagLookupTarget, error) {
			d, err := db.Open(filepath.Join(s.config.LibraryDir, "Database2", "m.db"), true)
			if err != nil {
				return nil, err
			}
			defer d.Close()
			return p.targets(ctx, d)
		})
		if err != nil {
			return nil, err
		}
		report := &tagLookupReport{Tracks: make([]tagLookupRow, 0, len(rows))}
		client := s.toolClient()
		for i, row := range rows {
			if err := ctx.Err(); err != nil {
				return report, err
			}
			itemCtx := progress.Range(ctx, 100*float64(i)/float64(len(rows)), 100*float64(i+1)/float64(len(rows)))
			report.Tracks = append(report.Tracks, lookupTagRow(itemCtx, client, s.config.LibraryDir, row.id, row.track, p.ReplaceExisting))
			progress.Emit(ctx, progress.Event{
				Type: "progress", Phase: "track.metadata.lookup", Percent: 100 * float64(i+1) / float64(len(rows)),
				Processed: new(i + 1), Total: new(len(rows)),
			})
		}
		return report, ctx.Err()
	})
}

func lookupTagRow(ctx context.Context, client acquire.Client, library string, id int64, trackRow *db.Track, replace bool) tagLookupRow {
	row := tagLookupRow{TrackID: id, Status: "track_missing", Changes: []track.FieldChange{}}
	if trackRow == nil {
		return row
	}
	row.Title, row.Artist = trackRow.Title.String, trackRow.Artist.String
	if row.Title == "" {
		row.Title = trackRow.FilenameString()
	}
	if !replace && strings.TrimSpace(trackRow.Album.String) != "" && strings.TrimSpace(trackRow.Genre.String) != "" && trackRow.Year.Int64 != 0 {
		row.Status = "already_filled"
		return row
	}
	row.Status = "no_match"
	if lookupTagName(trackRow.Title.String) == "" || lookupTagName(trackRow.Artist.String) == "" {
		return row
	}
	path := mediapath.Resolve(library, trackRow.PathString())
	if file, err := os.Stat(path); err != nil || !file.Mode().IsRegular() {
		row.Status = "file_unavailable"
		return row
	}
	result, err := client.Tags(ctx, "update", path, "", acquire.TagOptions{Lookup: acquire.LookupReplace, DryRun: true})
	if err != nil {
		row.Status = "lookup_failed"
		return row
	}
	metadata := result.Results[0].Metadata
	if metadata != nil && metadata.Lookup == acquire.LookupFailed {
		row.Status = "lookup_failed"
		return row
	}
	if !metadata.Identified() || strings.TrimSpace(metadata.Source) == "" ||
		lookupTagName(metadata.Title) != lookupTagName(trackRow.Title.String) || lookupTagName(metadata.Artist) != lookupTagName(trackRow.Artist.String) {
		return row
	}
	row.Source = metadata.Source
	addText := func(field, before, proposed string) {
		if proposed = strings.TrimSpace(proposed); proposed == "" || before == proposed || (strings.TrimSpace(before) != "" && !replace) {
			return
		}
		var old any
		if before != "" {
			old = before
		}
		row.Changes = append(row.Changes, track.FieldChange{Field: field, Before: old, After: proposed})
	}
	addText("album", trackRow.Album.String, metadata.Album)
	addText("genre", trackRow.Genre.String, metadata.Genre)
	year, err := strconv.ParseInt(strings.TrimSpace(metadata.ReleaseYear), 10, 64)
	before := trackRow.Year.Int64
	if err == nil && year > 0 && year <= 9999 && before != year && (before == 0 || replace) {
		var old any
		if before != 0 {
			old = before
		}
		row.Changes = append(row.Changes, track.FieldChange{Field: "year", Before: old, After: year})
	}
	row.Status = "no_new_values"
	if len(row.Changes) > 0 {
		row.Status = "matched"
	}
	return row
}

func lookupTagName(value string) string {
	return strings.ToLower(strings.Join(strings.Fields(value), " "))
}

func (s *Server) applyLookupTagsOperation() operation {
	before := func(ctx context.Context, p lookupTagReviewParams, _ *boundOperation) error {
		if p.DryRun {
			return nil
		}
		_, err := s.database(ctx, func(d *sql.DB) (any, error) {
			return track.ReviewLookupTags(ctx, d, track.LookupTagReview(p))
		})
		return err
	}
	return defineChecked("track.metadata.lookup-apply", "collection", []string{"picks"}, before, func(ctx context.Context, p lookupTagReviewParams) (any, error) {
		return s.database(ctx, func(d *sql.DB) (any, error) {
			if p.DryRun {
				return track.ReviewLookupTags(ctx, d, track.LookupTagReview(p))
			}
			return track.ApplyLookupTags(ctx, d, track.LookupTagReview(p))
		})
	})
}
