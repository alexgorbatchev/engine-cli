package track

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"image/jpeg"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/artwork"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

const FileCoverOperation = "track.artwork.write"

// CoverTargetSelector names one target for a reviewed cover write.
type CoverTargetSelector struct {
	Identifier string
	Path       string
	StagingID  string
}

// FileCoverOptions configures cover reviews and writes across collection,
// staged, and loose files.
type FileCoverOptions struct {
	Library                 string
	Runner                  func(context.Context, string, ...string) ([]byte, error)
	ResolveCollectionPath   func(context.Context, string) (string, error)
	ResolveStagedPath       func(context.Context, string) (string, error)
	ResolveStagedID         func(context.Context, string) (string, error)
	TagStaged               func(context.Context, string, string, acquire.TagOptions) error
	RequireCollectionEffect func(context.Context) error
}

type FileCoverTarget struct {
	Identifier      string `json:"identifier"`
	TrackID         int64  `json:"track_id,omitempty"`
	StagingID       string `json:"staging_id,omitempty"`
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
	Tracks              []FileCoverTarget     `json:"tracks"`
	FileReplacements    int                   `json:"file_replacements"`
	LibraryReplacements int                   `json:"library_replacements"`
	Writable            int                   `json:"writable"`
	IncludesCollection  bool                  `json:"includes_collection"`
	ResultWidth         int                   `json:"result_width,omitempty"`
	ResultHeight        int                   `json:"result_height,omitempty"`
	CanApply            bool                  `json:"can_apply"`
	PlanToken           string                `json:"plan_token"`
	UndoCoverage        undocoverage.Coverage `json:"undo_coverage"`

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
	selectors := make([]CoverTargetSelector, len(identifiers))
	for i, id := range identifiers {
		selectors[i] = CoverTargetSelector{Identifier: id}
	}
	return PreviewFileCoversForTargets(ctx, d, selectors, data, shape, FileCoverOptions{Library: opts.Library, Runner: opts.Runner})
}

// PreviewFileCoversForTargets prepares the image once and observes collection,
// staged, or loose audio targets before writing.
func PreviewFileCoversForTargets(ctx context.Context, d *sql.DB, targets []CoverTargetSelector, data []byte, shape artwork.Shape, opts FileCoverOptions) (*FileCoverPlan, error) {
	if len(targets) == 0 {
		return nil, fmt.Errorf("select at least one file")
	}
	if len(targets) > MaxArtworkImports {
		return nil, &progress.Error{Code: "batch_limit_exceeded", Cause: fmt.Errorf("select at most %d files", MaxArtworkImports)}
	}
	client := acquire.Client{Runner: opts.Runner}
	if err := client.RequirePreparedArtwork(ctx); err != nil {
		return nil, err
	}
	library, embedded, err := artwork.PrepareFileCover(ctx, data, shape, artwork.CommandRunner(opts.Runner))
	if err != nil {
		return nil, err
	}
	resultWidth, resultHeight := 0, 0
	if cfg, decErr := jpeg.DecodeConfig(bytes.NewReader(embedded)); decErr == nil {
		resultWidth, resultHeight = cfg.Width, cfg.Height
	}
	plan := &FileCoverPlan{
		Tracks:       make([]FileCoverTarget, 0, len(targets)),
		ResultWidth:  resultWidth,
		ResultHeight: resultHeight,
		library:      library,
		embedded:     embedded,
	}
	libraryCovers := 0
	for i, sel := range targets {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		key := sel.Identifier
		if key == "" {
			key = sel.Path
		}
		if key == "" {
			key = sel.StagingID
		}
		item := FileCoverTarget{Identifier: key, Path: sel.Path, StagingID: sel.StagingID}
		err := item.observeTarget(ctx, d, sel, opts, client, plan.Tracks)
		if err != nil {
			item.Error, item.ErrorCode = err.Error(), progress.ErrorCode(err)
		} else {
			plan.Writable++
			if item.TrackID > 0 {
				plan.IncludesCollection = true
				libraryCovers++
			}
			if item.FileCover {
				plan.FileReplacements++
			}
			if item.LibraryCover {
				plan.LibraryReplacements++
			}
		}
		plan.Tracks = append(plan.Tracks, item)
		progress.Item(ctx, FileCoverOperation, i+1, len(targets))
	}
	// History keeps every written file's original bytes; a collection track's
	// library cover comes back, or goes away when there was none, from the collection
	// snapshot.
	plan.UndoCoverage = undocoverage.Of(append(
		[]undocoverage.Effect{undocoverage.RestoresFileContents(plan.Writable)},
		coverUndoEffects(plan.LibraryReplacements, libraryCovers-plan.LibraryReplacements)...,
	)...)
	plan.CanApply = plan.Writable > 0
	return plan, ctx.Err()
}

func (target *FileCoverTarget) observeTarget(ctx context.Context, d *sql.DB, sel CoverTargetSelector, opts FileCoverOptions, client acquire.Client, seen []FileCoverTarget) error {
	var t *db.Track
	switch {
	case strings.TrimSpace(sel.Identifier) != "":
		if d == nil {
			return &progress.Error{Code: "library_not_found", Cause: fmt.Errorf("a library is required to write covers for collection tracks")}
		}
		var err error
		t, err = db.FindTrack(ctx, d, sel.Identifier)
		if err != nil {
			return err
		}
		if t == nil {
			return &progress.Error{Code: "not_found", Cause: fmt.Errorf("track %q not found", sel.Identifier)}
		}
		target.TrackID, target.Title, target.Path = t.ID, t.Title.String, t.PathString()
		target.path, err = originalUpgradePath(t, opts.Library)
		if err != nil {
			return err
		}
	case strings.TrimSpace(sel.StagingID) != "":
		if opts.ResolveStagedID == nil {
			return fmt.Errorf("staged files cannot be written in this context")
		}
		var err error
		target.path, err = opts.ResolveStagedID(ctx, sel.StagingID)
		if err != nil {
			return err
		}
		target.StagingID, target.Path = sel.StagingID, target.path
	default:
		if err := ClassifyAudioPath(sel.Path); err != nil {
			return err
		}
		realPath, err := filepath.EvalSymlinks(sel.Path)
		if err != nil {
			return err
		}
		absPath, err := filepath.Abs(realPath)
		if err != nil {
			return err
		}
		target.path = absPath
		target.Path = sel.Path
		if opts.ResolveCollectionPath != nil && d != nil {
			colID, err := opts.ResolveCollectionPath(ctx, absPath)
			if err != nil {
				return err
			}
			if colID != "" {
				found, err := db.FindTrack(ctx, d, colID)
				if err != nil {
					return err
				}
				if found != nil {
					t = found
					target.TrackID, target.Title = found.ID, found.Title.String
					// The write reaches a collection file by the library's path to
					// it, so review it by that path. The chosen path can spell the
					// same file differently when a directory on the way is a link.
					target.path, err = originalUpgradePath(found, opts.Library)
					if err != nil {
						return err
					}
				}
			}
		}
		if t == nil && opts.ResolveStagedPath != nil {
			stagedID, err := opts.ResolveStagedPath(ctx, absPath)
			if err != nil {
				return err
			}
			if stagedID != "" {
				target.StagingID = stagedID
			}
		}
	}
	// A symlink at the file itself would be unlinked by the atomic publish.
	var err error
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
	if t != nil {
		target.revision = MetadataRevision(t)
	}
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
	if target.Title == "" {
		target.Title = inspection.Title
	}
	target.FileCover = inspection.HasArtwork
	target.FileCoverWidth, target.FileCoverHeight = inspection.ArtworkWidth, inspection.ArtworkHeight
	target.LibraryCover = t != nil && t.AlbumArtID.Valid && t.AlbumArtID.Int64 > 0
	return nil
}

func (target FileCoverTarget) check(t *db.Track, path string) error {
	if path != target.path {
		return FileCoverPlanStale()
	}
	if target.TrackID > 0 {
		if t == nil || MetadataRevision(t) != target.revision {
			return FileCoverPlanStale()
		}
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
		var t *db.Track
		if item.TrackID > 0 {
			if d == nil {
				return FileCoverPlanStale()
			}
			var err error
			t, err = db.ReadTrackByID(ctx, d, item.TrackID)
			if err != nil {
				return err
			}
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
	return p.ApplyWithOptions(ctx, d, FileCoverOptions{Library: opts.Library, Runner: opts.Runner})
}

// ApplyWithOptions writes the reviewed cover image to collection, staged, or loose targets.
func (p *FileCoverPlan) ApplyWithOptions(ctx context.Context, d *sql.DB, opts FileCoverOptions) (*FileCoverResult, error) {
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
		switch {
		case item.TrackID > 0 && d != nil:
			if opts.RequireCollectionEffect != nil {
				err = opts.RequireCollectionEffect(ctx)
			}
			if err == nil {
				_, err = UpdateFileTags(ctx, d, opts.Library, strconv.FormatInt(item.TrackID, 10), FileTagOptions{
					ArtworkOnly: true, Runner: opts.Runner, cover: &fileCoverWrite{target: item, library: p.library, embedded: p.embedded},
				})
			}
		case item.StagingID != "":
			if opts.TagStaged == nil {
				err = fmt.Errorf("staged files cannot be written in this context")
			} else {
				var work string
				work, err = os.MkdirTemp("", "engine-cover-staged-")
				if err == nil {
					imagePath := filepath.Join(work, "prepared-cover.jpg")
					if err = os.WriteFile(imagePath, p.embedded, 0600); err == nil {
						err = opts.TagStaged(ctx, item.StagingID, "artwork", acquire.TagOptions{Artwork: imagePath, PreparedArtwork: true})
					}
					_ = os.RemoveAll(work)
				}
			}
		default:
			_, err = UpdateUnmanagedFileTags(ctx, item.path, FileTagOptions{
				ArtworkOnly: true, Runner: opts.Runner, cover: &fileCoverWrite{target: item, library: p.library, embedded: p.embedded},
			})
		}
		finish()
		if err == nil {
			result.Succeeded++
			if item.TrackID > 0 {
				result.TrackIDs = append(result.TrackIDs, item.TrackID)
			}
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
