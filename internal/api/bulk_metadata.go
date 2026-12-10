package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/suggest"
	"github.com/alexgorbatchev/engine-cli/internal/track"
)

// batchMetadataOperation checks selection, artwork and review before Desktop checks, snapshots and history.
func (s *Server) batchMetadataOperation() operation {
	return defineBound("track.batch.update", "collection", nil, func(p batchMetadataParams, bound *boundOperation) {
		edit := track.BatchMetadataEdit(p)
		hydrate := func(ctx context.Context, target *track.BatchMetadataEdit) error {
			if strings.TrimSpace(target.ReportID) == "" || s.state == nil {
				return nil
			}
			saved, err := s.state.GetSuggestionReport(ctx, s.config.LibraryDir, strings.TrimSpace(target.ReportID))
			if errors.Is(err, sql.ErrNoRows) {
				return &progress.Error{Code: "not_found", Cause: fmt.Errorf("cleanup report %q was not found", target.ReportID)}
			}
			if err != nil {
				return err
			}
			var items []suggest.Item
			if err := json.Unmarshal(saved.Items, &items); err != nil {
				return err
			}
			byID := make(map[int64]suggest.Item, len(items))
			byRef := make(map[string]suggest.Item, len(items))
			for _, item := range items {
				byID[item.ID] = item
				if item.Ref != "" {
					byRef[item.Ref] = item
				}
			}
			for i := range target.Tracks {
				if target.Tracks[i].Baseline != nil {
					continue
				}
				var matched suggest.Item
				var found bool
				if id, err := strconv.ParseInt(target.Tracks[i].Identifier, 10, 64); err == nil {
					matched, found = byID[id]
				} else {
					matched, found = byRef[target.Tracks[i].Identifier]
				}
				if !found {
					continue
				}
				baseline := baselineFromSuggestion(matched)
				target.Tracks[i].Baseline = &baseline
			}
			return nil
		}
		bound.before = func(ctx context.Context) error {
			if err := hydrate(ctx, &edit); err != nil {
				return err
			}
			if err := edit.PrepareArtwork(ctx, s.config.ArtworkRunner); err != nil || edit.DryRun {
				return err
			}
			_, err := s.withDatabase(ctx, true, func(d *sql.DB) (any, error) {
				return nil, track.CheckMetadataBatch(ctx, d, edit)
			})
			return err
		}
		bound.run = func(ctx context.Context) (any, error) {
			if err := hydrate(ctx, &edit); err != nil {
				return nil, err
			}
			return s.withDatabase(ctx, edit.DryRun, func(d *sql.DB) (any, error) {
				if edit.DryRun {
					return track.PreviewMetadataBatch(ctx, d, edit)
				}
				result, err := track.EditMetadataBatch(ctx, d, edit)
				if err != nil {
					return nil, err
				}
				if p.RatingStars != nil {
					if err := s.reconcileTagPlaylists(ctx, d); err != nil {
						return nil, err
					}
				}
				return result, nil
			})
		}
	}, nil)
}

func baselineFromSuggestion(item suggest.Item) track.MetadataFields {
	emptyStr := ""
	title := item.Current.Title
	if title == nil {
		title = &emptyStr
	}
	artist := item.Current.Artist
	if artist == nil {
		artist = &emptyStr
	}
	fields := track.MetadataFields{
		Title:  title,
		Artist: artist,
	}
	if item.Suggestion != nil {
		if item.Suggestion.Album != nil {
			album := item.Current.Album
			if album == nil {
				album = &emptyStr
			}
			fields.Album = album
		}
		if item.Suggestion.Genre != nil {
			genre := item.Current.Genre
			if genre == nil {
				genre = &emptyStr
			}
			fields.Genre = genre
		}
		if item.Suggestion.Year != nil {
			var zero int64
			year := item.Current.Year
			if year == nil {
				year = &zero
			}
			fields.Year = year
		}
	}
	return fields
}
