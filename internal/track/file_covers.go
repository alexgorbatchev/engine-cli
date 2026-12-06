package track

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/artwork"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

const FileCoverOperation = "track.artwork.write"

type FileCoverTarget struct {
	Identifier      string `json:"identifier"`
	TrackID         int64  `json:"track_id,omitempty"`
	Title           string `json:"title,omitempty"`
	Path            string `json:"path,omitempty"`
	FileCover       bool   `json:"file_cover"`
	FileCoverWidth  int    `json:"file_cover_width,omitempty"`
	FileCoverHeight int    `json:"file_cover_height,omitempty"`
	LibraryCover    bool   `json:"library_cover"`
	Error           string `json:"error,omitempty"`
	ErrorCode       string `json:"error_code,omitempty"`

	path     string
	revision string
	info     os.FileInfo
}

type FileCoverPlan struct {
	Tracks              []FileCoverTarget `json:"tracks"`
	FileReplacements    int               `json:"file_replacements"`
	LibraryReplacements int               `json:"library_replacements"`
	Writable            int               `json:"writable"`
	CanApply            bool              `json:"can_apply"`
	PlanToken           string            `json:"plan_token"`

	library  *artwork.Prepared
	embedded []byte
}

type fileCoverWrite struct {
	target   FileCoverTarget
	library  *artwork.Prepared
	embedded []byte
}

type FileCoverResult struct {
	Status    string            `json:"status"`
	TrackIDs  []int64           `json:"track_ids"`
	Files     []FileCoverTarget `json:"files"`
	Succeeded int               `json:"succeeded"`
	Failed    int               `json:"failed"`
	Total     int               `json:"total"`
}

func FileCoverPlanStale() error {
	return &progress.Error{Code: "file_cover_plan_stale", Cause: errors.New("the cover review expired or a target changed; review the cover again")}
}

// PreviewFileCovers prepares the image only once and observes the current file
// and library covers. Targets that cannot be inspected are visible in the review
// and ineligible for the write.
func PreviewFileCovers(ctx context.Context, d *sql.DB, identifiers []string, data []byte, shape artwork.Shape, opts ArtworkImportOptions) (*FileCoverPlan, error) {
	if err := ValidateArtworkImport(identifiers); err != nil {
		return nil, err
	}
	client := acquire.Client{Runner: opts.Runner}
	if err := client.RequirePreparedArtwork(ctx); err != nil {
		return nil, err
	}
	library, embedded, err := artwork.PrepareFileCover(ctx, data, shape, artwork.CommandRunner(opts.Runner))
	if err != nil {
		return nil, err
	}
	plan := &FileCoverPlan{Tracks: make([]FileCoverTarget, 0, len(identifiers)), library: library, embedded: embedded}
	for i, identifier := range identifiers {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		item := FileCoverTarget{Identifier: identifier}
		err := item.observe(ctx, d, opts.Library, client, plan.Tracks)
		if err != nil {
			item.Error, item.ErrorCode = err.Error(), progress.ErrorCode(err)
		} else {
			plan.Writable++
			if item.FileCover {
				plan.FileReplacements++
			}
			if item.LibraryCover {
				plan.LibraryReplacements++
			}
		}
		plan.Tracks = append(plan.Tracks, item)
		progress.Item(ctx, FileCoverOperation, i+1, len(identifiers))
	}
	plan.CanApply = plan.Writable > 0
	return plan, ctx.Err()
}

func (target *FileCoverTarget) observe(ctx context.Context, d *sql.DB, library string, client acquire.Client, seen []FileCoverTarget) error {
	t, err := db.FindTrack(ctx, d, target.Identifier)
	if err != nil {
		return err
	}
	if t == nil {
		return &progress.Error{Code: "not_found", Cause: fmt.Errorf("track %q not found", target.Identifier)}
	}
	target.TrackID, target.Title, target.Path = t.ID, t.Title.String, t.PathString()
	target.path, err = originalUpgradePath(t, library)
	if err != nil {
		return err
	}
	// A symlink at the file itself would be unlinked by the atomic publish.
	target.info, err = os.Lstat(target.path)
	if err != nil {
		return err
	}
	if !target.info.Mode().IsRegular() {
		return fmt.Errorf("the audio file is a link or is not a regular file")
	}
	for _, previous := range seen {
		if previous.Error == "" && os.SameFile(previous.info, target.info) {
			return fmt.Errorf("this audio file is already represented by another track in the review")
		}
	}
	target.revision = MetadataRevision(t)
	result, err := client.Tags(ctx, "inspect", target.path, "", acquire.TagOptions{})
	if err != nil {
		return err
	}
	inspection := result.Results[0].Inspection
	if inspection == nil {
		return fmt.Errorf("tag-track returned no inspection")
	}
	if err := target.check(t, target.path); err != nil {
		return err
	}
	target.FileCover = inspection.HasArtwork
	target.FileCoverWidth, target.FileCoverHeight = inspection.ArtworkWidth, inspection.ArtworkHeight
	target.LibraryCover = t.AlbumArtID.Valid && t.AlbumArtID.Int64 > 0
	return nil
}

func (target FileCoverTarget) check(t *db.Track, path string) error {
	if t == nil || path != target.path || MetadataRevision(t) != target.revision {
		return FileCoverPlanStale()
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(target.info, after) || target.info.Mode() != after.Mode() ||
		target.info.Size() != after.Size() || !target.info.ModTime().Equal(after.ModTime()) {
		return FileCoverPlanStale()
	}
	return nil
}

// Check refuses a changed target before a snapshot or any file write.
func (p *FileCoverPlan) Check(ctx context.Context, d *sql.DB) error {
	for _, item := range p.Tracks {
		if item.Error != "" {
			continue
		}
		t, err := db.ReadTrackByID(ctx, d, item.TrackID)
		if err != nil {
			return err
		}
		if err := item.check(t, item.path); err != nil {
			return err
		}
	}
	return nil
}

// Apply writes the exact prepared image to the reviewed targets. The caller's
// history transaction groups all completed files and library covers for Undo.
func (p *FileCoverPlan) Apply(ctx context.Context, d *sql.DB, opts ArtworkImportOptions) (*FileCoverResult, error) {
	if err := p.Check(ctx, d); err != nil {
		return nil, err
	}
	result := &FileCoverResult{Status: "success", Total: p.Writable, TrackIDs: []int64{}, Files: []FileCoverTarget{}}
	progress.FileWrite(ctx, FileCoverOperation, 0, p.Writable, 0)
	for _, item := range p.Tracks {
		if item.Error != "" {
			continue
		}
		finish, err := startTagEditFile(ctx)
		if err != nil {
			result.Status = "cancelled"
			return result, err
		}
		_, err = UpdateFileTags(ctx, d, opts.Library, strconv.FormatInt(item.TrackID, 10), FileTagOptions{
			ArtworkOnly: true, Runner: opts.Runner, cover: &fileCoverWrite{target: item, library: p.library, embedded: p.embedded},
		})
		finish()
		if err == nil {
			result.Succeeded++
			result.TrackIDs = append(result.TrackIDs, item.TrackID)
		} else {
			result.Failed++
			item.Error, item.ErrorCode = err.Error(), progress.ErrorCode(err)
		}
		result.Files = append(result.Files, item)
		progress.FileWrite(ctx, FileCoverOperation, len(result.Files), p.Writable, result.Succeeded)
		if item.ErrorCode == history.RecoveryRequiredCode {
			result.Status = "failed"
			if result.Succeeded > 0 {
				result.Status = "partial"
			}
			return result, err
		}
	}
	if err := ctx.Err(); err != nil {
		result.Status = "cancelled"
		return result, err
	}
	if result.Failed > 0 {
		result.Status = "partial"
		if result.Succeeded == 0 {
			result.Status = "failed"
			return result, &progress.Error{Code: "batch_failed", Cause: fmt.Errorf("all %d files failed; inspect per-file results", result.Failed)}
		}
	}
	return result, nil
}
