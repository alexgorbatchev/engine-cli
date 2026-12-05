package acquisition

import (
	"context"
	"errors"
	"fmt"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/duplicate"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/staging"
)

type MixDownload struct {
	Track   acquire.MixTrack
	Request TrackRequest
}

type MixDownloadResult struct {
	Index     int                         `json:"index"`
	Title     string                      `json:"title"`
	Artist    string                      `json:"artist"`
	Status    string                      `json:"status"`
	StagedID  string                      `json:"staging_id,omitempty"`
	TrackID   int64                       `json:"track_id,omitempty"`
	ErrorCode string                      `json:"error_code,omitempty"`
	Quality   *acquire.Verification       `json:"quality,omitempty"`
	Matches   []duplicate.CollectionMatch `json:"collection_matches,omitempty"`
	Report    *TrackReport                `json:"-"`
}

type ReviewedMixReport struct {
	Item       *staging.Item       `json:"item,omitempty"`
	Tracks     []MixDownloadResult `json:"tracks"`
	PlaylistID int64               `json:"playlist_id,omitempty"`
}

// DownloadMixSelection stages exactly the reviewed tracks, grouped by mix.
// Child manifests keep the per-track request so Staging can retry failures.
func (s Service) DownloadMixSelection(ctx context.Context, mix *acquire.MixResult, downloads []MixDownload) (*ReviewedMixReport, error) {
	store := staging.New(s.Library)
	item, err := store.Create(ctx, staging.Item{Kind: "mix", Title: mix.Title, SourceURL: mix.SourceURL})
	if err != nil {
		return nil, err
	}
	if _, err := stagedWorkspace(ctx, store, item.ID); err != nil {
		return nil, err
	}
	result := &ReviewedMixReport{Item: item, Tracks: make([]MixDownloadResult, 0, len(downloads))}
	item.Status = "ready"
	ready := 0
	var firstError error
	for position, download := range downloads {
		if ctx.Err() != nil {
			break
		}
		track := download.Track
		request := download.Request
		row := MixDownloadResult{Index: track.Index, Title: track.Title, Artist: track.Artist, Status: "failed"}
		child, err := store.Create(ctx, staging.Item{Kind: "track", ParentID: item.ID, Index: track.Index,
			Title: track.Title, Artist: track.Artist, Query: request.Query, Request: encodeRequest(request)})
		if err == nil {
			row.StagedID = child.ID
			// Fractions use the number of downloads. A mix's positions can have gaps.
			start := 100 * float64(position) / float64(len(downloads))
			end := 100 * float64(position+1) / float64(len(downloads))
			trackCtx := progress.Range(ctx, start, end)
			row.Report, err = s.fetchTrack(trackCtx, store, child, request)
			if row.Report != nil && row.Report.Result != nil {
				row.Quality = row.Report.Result.Verification
			}
			item.Items = append(item.Items, *child)
		}
		if child != nil && child.Status == "ready" {
			row.Status = "staged"
			ready++
		} else {
			item.Status = "failed"
		}
		if err != nil {
			row.ErrorCode = progress.ErrorCode(err)
			if firstError == nil {
				firstError = err
			}
		}
		result.Tracks = append(result.Tracks, row)
		progress.Item(ctx, "mix.download", position+1, len(downloads))
	}
	if ctx.Err() != nil {
		item.Status = "failed"
	}
	if firstError != nil {
		item.Error = progress.PublicError(firstError)
		item.ErrorCode = progress.ErrorCode(firstError)
	}
	if err := store.Update(context.WithoutCancel(ctx), *item); err != nil {
		return result, err
	}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	if ready == 0 {
		return result, errors.Join(firstError, fmt.Errorf("mix did not download any selected tracks"))
	}
	return result, nil
}
