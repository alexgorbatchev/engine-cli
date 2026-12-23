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
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/staging"
	"github.com/alexgorbatchev/engine-cli/internal/track"
)

const maxMediaBatch = 200

type mediaSelection struct {
	identifier, stagingID, path    string
	identifiers, stagingIDs, paths []string
}

func (p mediaSelection) validate() error {
	families := 0
	for _, count := range []int{len(p.identifier), len(p.stagingID), len(p.path), len(p.identifiers), len(p.stagingIDs), len(p.paths)} {
		if count > 0 {
			families++
		}
	}
	if families != 1 {
		return fmt.Errorf("choose exactly one of identifier, staging_id, path, identifiers, staging_ids, or paths")
	}
	items := p.items()
	if len(items) > maxMediaBatch {
		return fmt.Errorf("select at most %d files", maxMediaBatch)
	}
	for _, item := range items {
		if strings.TrimSpace(item) == "" {
			return fmt.Errorf("media selection contains an empty item")
		}
	}
	return nil
}

func (p mediaSelection) items() []string {
	for _, values := range [][]string{p.identifiers, p.stagingIDs, p.paths} {
		if len(values) > 0 {
			return values
		}
	}
	for _, value := range []string{p.identifier, p.stagingID, p.path} {
		if value != "" {
			return []string{value}
		}
	}
	return nil
}

func (p mediaSelection) field() string {
	if p.stagingID != "" || len(p.stagingIDs) > 0 {
		return "staging_id"
	}
	if p.path != "" || len(p.paths) > 0 {
		return "path"
	}
	return "identifier"
}
func (p mediaSelection) rawPaths() []string {
	if p.field() == "path" {
		return p.items()
	}
	return nil
}
func (p mediaSelection) effect() string {
	switch p.field() {
	case "staging_id":
		return "staging"
	case "path":
		return "filesystem"
	default:
		return "collection"
	}
}
func (p mediaSelection) isBatch() bool {
	return len(p.identifiers) > 0 || len(p.stagingIDs) > 0 || len(p.paths) > 0
}

// MediaBatchResult reports a multi-file media operation in request order. Each entry keeps its selector and any native
// result; a failed entry adds its diagnostic error and stable error_code.
type MediaBatchResult struct {
	Status    string           `json:"status"`
	Succeeded int              `json:"succeeded"`
	Failed    int              `json:"failed"`
	Results   []map[string]any `json:"results"`
}

// Err reports a partial batch as a failure, for callers such as the CLI whose exit status must reflect every file.
func (r *MediaBatchResult) Err() error {
	if r.Failed == 0 {
		return nil
	}
	return &progress.Error{Code: "batch_partial", Cause: fmt.Errorf("%d of %d files failed; inspect per-file results", r.Failed, len(r.Results))}
}

// mediaBatchPhases names each file batch's progress phase after its operation.
var mediaBatchPhases = map[string]string{"inspect": "track.tags.inspect", "update": "track.tags.update", "artwork": "track.artwork.embed"}

// A batch whose files partly fail still succeeds, keeping its siblings' results and undo; only a batch in which every
// file fails fails the operation.
func (s *Server) tagSelection(ctx context.Context, p mediaSelection, action string, opts acquire.TagOptions) (any, error) {
	if !p.isBatch() {
		return s.tagItem(ctx, p.field(), p.items()[0], action, opts)
	}
	return runMediaBatch(ctx, p, mediaBatchPhases[action], false, func(ctx context.Context, field, item string) (any, error) {
		return s.tagItem(ctx, field, item, action, opts)
	})
}

func runMediaBatch(ctx context.Context, p mediaSelection, phase string, stopOnReadCancellation bool, runItem func(context.Context, string, string) (any, error)) (*MediaBatchResult, error) {
	items := p.items()
	batch := &MediaBatchResult{Status: "success", Results: make([]map[string]any, 0, len(items))}
	field := p.field()
	for i, item := range items {
		if err := ctx.Err(); err != nil {
			batch.Status = "cancelled"
			return batch, err
		}
		itemCtx := progress.Range(ctx, 10+85*float64(i)/float64(len(items)), 10+85*float64(i+1)/float64(len(items)))
		result, err := runItem(itemCtx, field, item)
		if stopOnReadCancellation && err != nil && ctx.Err() != nil {
			batch.Status = "cancelled"
			return batch, ctx.Err()
		}
		entry := map[string]any{field: item, "result": result}
		if err != nil {
			entry["error"] = err.Error()
			entry["error_code"] = progress.ErrorCode(err)
			batch.Failed++
		} else {
			batch.Succeeded++
		}
		batch.Results = append(batch.Results, entry)
		progress.Item(ctx, phase, i+1, len(items))
		if entry["error_code"] == history.RecoveryRequiredCode {
			batch.Status = "failed"
			if batch.Succeeded > 0 {
				batch.Status = "partial"
			}
			return batch, err
		}
	}
	switch {
	case batch.Failed == len(batch.Results):
		batch.Status = "failed"
		return batch, &progress.Error{Code: "batch_failed", Cause: fmt.Errorf("all %d files failed; inspect per-file results", batch.Failed)}
	case batch.Failed > 0:
		batch.Status = "partial"
	}
	return batch, nil
}

type mediaEffectKey struct{}

// precheckAudioPath classifies existing non-audio paths immediately, and missing
// paths immediately when running the real tool binary (skipping the subprocess).
// When a test supplies a mock ToolRunner, missing paths fall through to the
// runner and are only classified if the runner fails.
func (s *Server) precheckAudioPath(path string) error {
	if _, err := os.Stat(path); err == nil || s.config.ToolRunner == nil {
		return track.ClassifyAudioPath(path)
	}
	return nil
}

// lookupTagSelection runs a read-only online lookup via tag-track --dry-run and
// returns per-field suggestions without modifying any file. A file the lookup
// did not identify keeps only its outcome: Tag Track fills the other fields
// from the file name, which is not a suggestion.
func (s *Server) lookupTagSelection(ctx context.Context, p mediaSelection, opts acquire.TagOptions) (any, error) {
	opts.Lookup = acquire.LookupReplace
	opts.DryRun = true
	runOne := func(ctx context.Context, field, item string) (any, error) {
		path := item
		if field != "path" {
			var err error
			path, err = s.mediaPath(ctx, mediaParams{
				Identifier: mapValue(field, "identifier", item),
				StagingID:  mapValue(field, "staging_id", item),
			})
			if err != nil {
				return nil, err
			}
		} else if err := s.precheckAudioPath(path); err != nil {
			return nil, err
		}
		res, err := s.toolClient().Tags(ctx, "update", path, "", opts)
		if err != nil && field == "path" {
			if classErr := track.ClassifyAudioPath(path); classErr != nil {
				return nil, classErr
			}
		}
		if err == nil && res.Results[0].Metadata != nil && !res.Results[0].Metadata.Identified() {
			res.Results[0].Metadata = &acquire.TagMetadata{Lookup: res.Results[0].Metadata.Lookup}
		}
		return res, err
	}
	if !p.isBatch() {
		return runOne(ctx, p.field(), p.items()[0])
	}
	return runMediaBatch(ctx, p, "track.tags.lookup", true, runOne)
}

func (s *Server) tagItem(ctx context.Context, field, item, action string, opts acquire.TagOptions) (any, error) {
	client := s.toolClient()
	if action == "inspect" {
		path := item
		var err error
		if field != "path" {
			path, err = s.mediaPath(ctx, mediaParams{Identifier: mapValue(field, "identifier", item), StagingID: mapValue(field, "staging_id", item)})
		} else if err = s.precheckAudioPath(path); err != nil {
			return nil, err
		}
		if err != nil {
			return nil, err
		}
		res, err := client.Tags(ctx, action, path, "", opts)
		if err != nil {
			if field == "path" {
				if classErr := track.ClassifyAudioPath(path); classErr != nil {
					return nil, classErr
				}
			}
			return res, err
		}
		if field == "path" && res != nil && len(res.Results) > 0 && res.Results[0].Inspection != nil {
			if colID, colErr := s.collectionPath(ctx, path); colErr == nil && colID != "" {
				if idVal, parseErr := strconv.ParseInt(colID, 10, 64); parseErr == nil {
					res.Results[0].Inspection.TrackID = idVal
					if title, tErr := s.collectionTrackTitle(ctx, idVal); tErr == nil {
						res.Results[0].Inspection.TrackTitle = title
					}
				}
			}
		}
		return res, nil
	}
	if field == "path" {
		path, err := filepath.EvalSymlinks(item)
		if err != nil {
			return nil, err
		}
		path, err = filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		// Applying tag edits already runs under RunPrepared's history owner.
		// Previews have no exclusive owner and need a coherent observation.
		lookup := s.collectionPathOwned
		if opts.DryRun {
			lookup = s.collectionPath
		}
		identifier, err := lookup(ctx, path)
		if err != nil {
			return nil, err
		}
		if identifier != "" {
			if !opts.DryRun && ctx.Value(mediaEffectKey{}) != "collection" {
				return nil, fmt.Errorf("file now belongs to the collection; retry with a fresh safety check")
			}
			field, item = "identifier", identifier
		} else {
			id, err := s.stagedPath(ctx, path)
			if err != nil {
				return nil, err
			}
			if id != "" {
				field, item = "staging_id", id
			} else {
				return track.UpdateUnmanagedFileTags(ctx, path, track.FileTagOptions{Options: opts, ArtworkOnly: action == "artwork", Runner: s.config.ToolRunner})
			}
		}
	}
	if field == "staging_id" {
		return s.acquisitionService().TagStaged(ctx, item, action, opts)
	}
	return s.database(ctx, func(d *sql.DB) (any, error) {
		return track.UpdateFileTags(ctx, d, s.config.LibraryDir, item, track.FileTagOptions{Options: opts, ArtworkOnly: action == "artwork", Runner: s.config.ToolRunner})
	})
}

func mapValue(field, want, value string) string {
	if field == want {
		return value
	}
	return ""
}

// Path aliases (symlinks and hard links) cannot bypass collection protection.
func (s *Server) collectionPath(ctx context.Context, path string) (string, error) {
	return history.ReadSmartlistSafe(ctx, s.config.LibraryDir, func(ctx context.Context) (string, error) {
		return s.collectionPathOwned(ctx, path)
	})
}

// collectionPathOwned reads within a coherent observation or exclusive mutation owner.
func (s *Server) collectionPathOwned(ctx context.Context, path string) (string, error) {
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return "", nil
	} // A missing input is an individual file error.
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(s.config.LibraryDir, "Database2", "m.db")); os.IsNotExist(err) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	value, err := s.database(ctx, func(d *sql.DB) (any, error) {
		rows, err := d.QueryContext(ctx, "SELECT id,path FROM Track")
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var stored sql.NullString
			if err := rows.Scan(&id, &stored); err != nil {
				return nil, err
			}
			candidate := stored.String
			if !filepath.IsAbs(candidate) {
				candidate = filepath.Join(s.config.LibraryDir, candidate)
			}
			other, err := os.Stat(candidate)
			if err == nil && os.SameFile(info, other) {
				return strconv.FormatInt(id, 10), nil
			}
		}
		return "", rows.Err()
	})
	if err != nil {
		return "", err
	}
	return value.(string), nil
}

func (s *Server) stagedPath(ctx context.Context, path string) (string, error) {
	store := staging.New(s.config.LibraryDir)
	items, err := store.Acquired(ctx)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	for _, item := range items {
		if item.AudioPath == "" {
			continue
		}
		candidate, err := store.Resolve(ctx, item.ID)
		if err != nil {
			return "", err
		}
		other, err := os.Stat(candidate)
		if err == nil && os.SameFile(info, other) {
			return item.ID, nil
		}
	}
	return "", nil
}

func (s *Server) collectionTrackTitle(ctx context.Context, trackID int64) (string, error) {
	val, err := history.ReadSmartlistSafe(ctx, s.config.LibraryDir, func(ctx context.Context) (string, error) {
		found, err := s.withDatabase(ctx, true, func(d *sql.DB) (any, error) {
			t, err := db.ReadTrackByID(ctx, d, trackID)
			if err != nil || t == nil {
				return "", err
			}
			return t.Title.String, nil
		})
		if err != nil {
			return "", err
		}
		return found.(string), nil
	})
	return val, err
}

func (s *Server) mediaPathsEffect(ctx context.Context, paths []string) (string, error) {
	for _, path := range paths {
		id, err := s.collectionPath(ctx, path)
		if err != nil {
			return "", err
		}
		if id != "" {
			return "collection", nil
		}
	}
	return "filesystem", nil
}
