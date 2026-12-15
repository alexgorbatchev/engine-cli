package track

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

// MaxTagEdits is the most files one reviewed tag edit plans or writes.
const MaxTagEdits = 200

// TagEditFields lists the embedded fields a reviewed edit can set, in the
// order reviews report them.
var TagEditFields = []string{"title", "artist", "album", "genre", "date", "comment"}

// TagEdit is one file's requested values. A nil field is left alone; an empty
// string clears it. Each file carries its own values, so one Title is never
// written to several files. Exactly one of Identifier, Path, or StagingID
// selects the file. Take names fields whose file value is copied into the
// track's own info instead, such as the file's artist into the track's artist;
// a field is either set in the file or taken from it, never both.
type TagEdit struct {
	Identifier string   `json:"identifier,omitempty"`
	Path       string   `json:"path,omitempty"`
	StagingID  string   `json:"staging_id,omitempty"`
	Title      *string  `json:"title,omitempty"`
	Artist     *string  `json:"artist,omitempty"`
	Album      *string  `json:"album,omitempty"`
	Genre      *string  `json:"genre,omitempty"`
	Date       *string  `json:"date,omitempty"`
	Comment    *string  `json:"comment,omitempty"`
	Take       []string `json:"take,omitempty"`
}

// Key returns the selector identifying this edit in request and plan maps.
func (e TagEdit) Key() string {
	if e.Identifier != "" {
		return e.Identifier
	}
	if e.Path != "" {
		return e.Path
	}
	return e.StagingID
}

func (e TagEdit) value(field string) *string {
	switch field {
	case "title":
		return e.Title
	case "artist":
		return e.Artist
	case "album":
		return e.Album
	case "genre":
		return e.Genre
	case "date":
		return e.Date
	default:
		return e.Comment
	}
}

// TagChange is one field's current file value and the value the write sets.
type TagChange struct {
	Field  string `json:"field"`
	Before string `json:"before"`
	After  string `json:"after"`
}

// TagEditFile is one file's planned changes, or why it cannot be planned.
type TagEditFile struct {
	Identifier string      `json:"identifier"`
	TrackID    int64       `json:"track_id,omitempty"`
	StagingID  string      `json:"staging_id,omitempty"`
	Title      string      `json:"title,omitempty"`
	Path       string      `json:"path,omitempty"`
	Changes    []TagChange `json:"changes"`
	// TrackChanges are the track info values taken from the file, track
	// before and file value after, named by track field.
	TrackChanges []TagChange `json:"track_changes"`
	Error        string      `json:"error,omitempty"`
	ErrorCode    string      `json:"error_code,omitempty"`
	observed     string
	resolvedPath string
	collectionID string
}

// TagEditPlan is Engine's review of a reviewed tag edit: each file's before
// and after values read from the file itself. Applying requires its token.
type TagEditPlan struct {
	Files              []TagEditFile         `json:"files"`
	ChangedFiles       int                   `json:"changed_files"`
	ChangedFields      int                   `json:"changed_fields"`
	ClearedFields      int                   `json:"cleared_fields"`
	ChangedTracks      int                   `json:"changed_tracks"`
	IncludesCollection bool                  `json:"includes_collection"`
	CanApply           bool                  `json:"can_apply"`
	PlanToken          string                `json:"plan_token"`
	UndoCoverage       undocoverage.Coverage `json:"undo_coverage"`
}

// TagEditResult reports an applied edit per file from the plan it applied.
type TagEditResult struct {
	Status    string  `json:"status"`
	Succeeded int     `json:"succeeded"`
	Failed    int     `json:"failed"`
	TrackIDs  []int64 `json:"track_ids"`
	// Files lists, in request order, every file the write tried to change and
	// every track that only took values. TrackChanges holds only saved values.
	Files []TagEditFile `json:"files"`
	// UpdatedTracks counts the tracks whose own info saved file values.
	UpdatedTracks int `json:"updated_tracks"`
	// TrackInfoCommitted is true once the transaction saving the taken values
	// committed, whatever happens to the job afterwards. TrackChanges and
	// UpdatedTracks are filled only then.
	TrackInfoCommitted bool `json:"track_info_committed"`
}

// Err fails the job only when every file failed, so completed files stay undoable.
func (r *TagEditResult) Err() error {
	if r.Failed > 0 && r.Succeeded == 0 && r.UpdatedTracks == 0 {
		return &progress.Error{Code: "batch_failed", Cause: fmt.Errorf("all %d files failed; inspect per-file results", r.Failed)}
	}
	return nil
}

// TagEditOptions configures reviews and writes.
type TagEditOptions struct {
	Library     string
	AutoInstall bool
	Runner      func(context.Context, string, ...string) ([]byte, error)
	syncDir     func(string) error
	// Optional resolvers for loose paths and staged files.
	ResolveCollectionPath   func(context.Context, string) (string, error)
	ResolveStagedPath       func(context.Context, string) (string, error)
	ResolveStagedID         func(context.Context, string) (string, error)
	TagStaged               func(context.Context, string, string, acquire.TagOptions) error
	RequireCollectionEffect func(context.Context) error
}

// ValidateTagEdits checks the request before any file is read.
func ValidateTagEdits(edits []TagEdit) error {
	if len(edits) == 0 {
		return fmt.Errorf("edits must name at least one file")
	}
	if len(edits) > MaxTagEdits {
		return &progress.Error{Code: "batch_limit_exceeded", Cause: fmt.Errorf("edits accepts at most %d files", MaxTagEdits)}
	}
	seen := map[string]bool{}
	for _, edit := range edits {
		selectors := 0
		if strings.TrimSpace(edit.Identifier) != "" {
			selectors++
		}
		if strings.TrimSpace(edit.Path) != "" {
			selectors++
		}
		if strings.TrimSpace(edit.StagingID) != "" {
			selectors++
		}
		if selectors == 0 {
			return fmt.Errorf("every edit needs an identifier, path, or staging_id")
		}
		if selectors > 1 {
			return fmt.Errorf("every edit needs only one of identifier, path, or staging_id")
		}
		key := edit.Key()
		if seen[key] {
			return fmt.Errorf("file %q is edited twice", key)
		}
		seen[key] = true
		if date := edit.Date; date != nil && *date != "" && !validTagDate(*date) {
			return &progress.Error{Code: "invalid_tag_date", Cause: fmt.Errorf("date %q must be YYYY, YYYY-MM or YYYY-MM-DD", *date)}
		}
		if edit.StagingID != "" && len(edit.Take) > 0 {
			return fmt.Errorf("take is supported only for collection tracks")
		}
		for i, field := range edit.Take {
			if !slices.Contains(TagEditFields, field) {
				return fmt.Errorf("take names unknown field %q", field)
			}
			if slices.Contains(edit.Take[:i], field) {
				return fmt.Errorf("take names %q twice", field)
			}
			if edit.value(field) != nil {
				return fmt.Errorf("file %q both sets and takes %s; choose one", key, field)
			}
		}
	}
	return nil
}

// trackField is the track info column a file field is taken into: the file's
// date becomes the track's year.
func trackField(field string) string {
	if field == "date" {
		return "year"
	}
	return field
}

// trackValue reads a track's own value for a file field, as review text.
func trackValue(t *db.Track, field string) string {
	switch field {
	case "title":
		return t.Title.String
	case "artist":
		return t.Artist.String
	case "album":
		return t.Album.String
	case "genre":
		return t.Genre.String
	case "comment":
		return t.Comment.String
	default:
		if !t.Year.Valid || t.Year.Int64 == 0 {
			return ""
		}
		return strconv.FormatInt(t.Year.Int64, 10)
	}
}

// takenValue is the track info value a file value becomes: the year of a
// YYYY, YYYY-MM or YYYY-MM-DD date, and every other field as it is.
func takenValue(field, value string) (string, error) {
	if field != "date" || value == "" {
		return value, nil
	}
	if !validTagDate(value) {
		return "", &progress.Error{Code: "invalid_tag_date", Cause: fmt.Errorf("the file's date %q is not YYYY, YYYY-MM or YYYY-MM-DD", value)}
	}
	return value[:4], nil
}

func validTagDate(date string) bool {
	for _, layout := range []string{"2006", "2006-01", "2006-01-02"} {
		if len(date) == len(layout) && validDigits(date, layout) {
			return true
		}
	}
	return false
}

func validDigits(value, layout string) bool {
	for i := range layout {
		if (layout[i] == '-') != (value[i] == '-') || (layout[i] != '-' && (value[i] < '0' || value[i] > '9')) {
			return false
		}
	}
	return true
}

// PreviewTagEdits reads each file's current tags and plans only the fields
// whose value changes. It writes nothing and needs no Desktop check.
func PreviewTagEdits(ctx context.Context, d *sql.DB, edits []TagEdit, opts TagEditOptions) (*TagEditPlan, error) {
	if err := ValidateTagEdits(edits); err != nil {
		return nil, err
	}
	plan := &TagEditPlan{Files: make([]TagEditFile, 0, len(edits))}
	client := acquire.Client{Runner: opts.Runner}
	for i, edit := range edits {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		file := TagEditFile{Identifier: edit.Key(), Path: edit.Path, StagingID: edit.StagingID, Changes: []TagChange{}, TrackChanges: []TagChange{}}
		if err := planTagEdit(ctx, d, client, edit, opts, &file); err != nil {
			// A missing tool fails the whole review: no file can be read.
			if code := progress.ErrorCode(err); code == "tool_unavailable" || code == "tool_outdated" || code == "tool_install_failed" {
				return nil, err
			}
			file.Error, file.ErrorCode, file.Changes, file.TrackChanges = err.Error(), progress.ErrorCode(err), []TagChange{}, []TagChange{}
		}
		if len(file.TrackChanges) > 0 {
			plan.ChangedTracks++
			plan.IncludesCollection = true
		}
		if len(file.Changes) > 0 {
			plan.ChangedFiles++
			if file.TrackID > 0 {
				plan.IncludesCollection = true
			}
			plan.ChangedFields += len(file.Changes)
			for _, change := range file.Changes {
				if change.After == "" {
					plan.ClearedFields++
				}
			}
		}
		plan.Files = append(plan.Files, file)
		progress.Item(ctx, "track.tags.edit", i+1, len(edits))
	}
	plan.CanApply = plan.ChangedFiles > 0 || plan.ChangedTracks > 0
	// History keeps each written file's original bytes, and the collection snapshot
	// holds the track info the edit took from the files.
	plan.UndoCoverage = undocoverage.Of(
		undocoverage.RestoresFileContents(plan.ChangedFiles),
		undocoverage.RestoresValues(plan.ChangedTracks, undocoverage.UnitTrack),
	)
	token, err := tagEditToken(plan)
	if err != nil {
		return nil, err
	}
	plan.PlanToken = token
	return plan, nil
}

func planTagEdit(ctx context.Context, d *sql.DB, client acquire.Client, edit TagEdit, opts TagEditOptions, file *TagEditFile) error {
	var t *db.Track
	var path string
	switch {
	case edit.Identifier != "":
		if d == nil {
			return &progress.Error{Code: "library_not_found", Cause: fmt.Errorf("a library is required to edit collection tracks")}
		}
		var err error
		t, err = db.FindTrack(ctx, d, edit.Identifier)
		if err != nil {
			return err
		}
		if t == nil {
			return &progress.Error{Code: "not_found", Cause: fmt.Errorf("track %q not found", edit.Identifier)}
		}
		file.TrackID, file.Title, file.Path, file.collectionID = t.ID, t.Title.String, t.PathString(), edit.Identifier
		path, err = originalUpgradePath(t, opts.Library)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return &progress.Error{Code: "file_not_found", Cause: err}
			}
			return err
		}
	case edit.StagingID != "":
		if opts.ResolveStagedID == nil {
			return fmt.Errorf("staged files cannot be edited in this context")
		}
		var err error
		path, err = opts.ResolveStagedID(ctx, edit.StagingID)
		if err != nil {
			return err
		}
		file.StagingID, file.Path = edit.StagingID, path
	default:
		if err := ClassifyAudioPath(edit.Path); err != nil {
			return err
		}
		realPath, err := filepath.EvalSymlinks(edit.Path)
		if err != nil {
			return err
		}
		absPath, err := filepath.Abs(realPath)
		if err != nil {
			return err
		}
		path = absPath
		file.Path = edit.Path
		if opts.ResolveCollectionPath != nil && d != nil {
			colID, err := opts.ResolveCollectionPath(ctx, path)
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
					file.TrackID, file.Title, file.collectionID = found.ID, found.Title.String, colID
				}
			}
		}
		if t == nil && opts.ResolveStagedPath != nil {
			stagedID, err := opts.ResolveStagedPath(ctx, path)
			if err != nil {
				return err
			}
			if stagedID != "" {
				file.StagingID = stagedID
			}
		}
		if t == nil && len(edit.Take) > 0 {
			return fmt.Errorf("take is supported only for collection tracks")
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	file.resolvedPath = path
	file.observed = fmt.Sprintf("%s:%d:%d", path, info.Size(), info.ModTime().UnixNano())
	result, err := client.Tags(ctx, "inspect", path, "", acquire.TagOptions{AutoInstall: opts.AutoInstall})
	if err != nil {
		return err
	}
	inspection := result.Results[0].Inspection
	if inspection == nil {
		return fmt.Errorf("tag-track returned no inspection")
	}
	if file.Title == "" {
		file.Title = inspection.Title
	}
	current := map[string]string{"title": inspection.Title, "artist": inspection.Artist, "album": inspection.Album, "genre": inspection.Genre, "date": inspection.Date, "comment": inspection.Comment}
	for _, field := range TagEditFields {
		if value := edit.value(field); value != nil && *value != current[field] {
			file.Changes = append(file.Changes, TagChange{Field: field, Before: current[field], After: *value})
		}
	}
	if t != nil {
		for _, field := range TagEditFields {
			if !slices.Contains(edit.Take, field) {
				continue
			}
			after, err := takenValue(field, current[field])
			if err != nil {
				return err
			}
			if before := trackValue(t, field); before != after {
				file.TrackChanges = append(file.TrackChanges, TagChange{Field: trackField(field), Before: before, After: after})
			}
		}
	}
	return nil
}

// tagEditToken binds the plan to its values and to the files as they were
// read, so a file that changes after review makes the write refuse.
func tagEditToken(plan *TagEditPlan) (string, error) {
	type bound struct {
		Identifier   string      `json:"identifier"`
		Observed     string      `json:"observed"`
		Changes      []TagChange `json:"changes"`
		TrackChanges []TagChange `json:"track_changes"`
	}
	files := make([]bound, len(plan.Files))
	for i, file := range plan.Files {
		files[i] = bound{file.Identifier, file.observed, file.Changes, file.TrackChanges}
	}
	data, err := json.Marshal(files)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// CheckTagEdits refuses a stale or empty review before Desktop checks,
// snapshots and history are enrolled.
func CheckTagEdits(ctx context.Context, d *sql.DB, edits []TagEdit, token string, opts TagEditOptions) error {
	plan, err := PreviewTagEdits(ctx, d, edits, opts)
	if err != nil {
		return err
	}
	return checkTagEditPlan(plan, token)
}

func checkTagEditPlan(plan *TagEditPlan, token string) error {
	if token == "" {
		return fmt.Errorf("plan_token is required; review the edit with dry_run first")
	}
	if token != plan.PlanToken {
		return &progress.Error{Code: "file_tags_plan_stale", Cause: errors.New("the files changed since review; review the edit again")}
	}
	if !plan.CanApply {
		return &progress.Error{Code: "file_tags_unchanged", Cause: errors.New("the files already have these values")}
	}
	return nil
}

// ApplyTagEdits plans again, refuses a token that no longer matches, and
// writes each changed file in place with only its changed fields and no
// online lookup. Ordinary file failures leave the remaining writes eligible.
// An incomplete publication stops the batch so recovery can restore consistency.
func ApplyTagEdits(ctx context.Context, d *sql.DB, edits []TagEdit, token string, opts TagEditOptions) (*TagEditResult, error) {
	plan, err := PreviewTagEdits(ctx, d, edits, opts)
	if err != nil {
		return nil, err
	}
	if err := checkTagEditPlan(plan, token); err != nil {
		return nil, err
	}
	result := &TagEditResult{Status: "success", TrackIDs: []int64{}, Files: []TagEditFile{}}
	changed := 0
	for _, file := range plan.Files {
		if len(file.Changes) > 0 {
			changed++
		}
	}
	done := 0
	for _, file := range plan.Files {
		if len(file.Changes) == 0 {
			continue
		}
		// Taken values are reported once they are saved, after the file writes.
		file.TrackChanges = []TagChange{}
		options := acquire.TagOptions{Lookup: acquire.LookupNone, AutoInstall: opts.AutoInstall}
		for _, change := range file.Changes {
			value := change.After
			switch change.Field {
			case "title":
				options.Title = &value
			case "artist":
				options.Artist = &value
			case "album":
				options.Album = &value
			case "genre":
				options.Genre = &value
			case "date":
				options.Date = &value
			case "comment":
				options.Comment = &value
			}
		}
		itemCtx := progress.Range(ctx, 10+85*float64(done)/float64(changed), 10+85*float64(done+1)/float64(changed))
		finish, err := startTagEditFile(ctx)
		if err != nil {
			result.Status = "cancelled"
			return result, err
		}
		switch {
		case file.TrackID > 0 && d != nil:
			if opts.RequireCollectionEffect != nil {
				err = opts.RequireCollectionEffect(ctx)
			}
			if err == nil {
				targetID := file.collectionID
				if targetID == "" {
					targetID = strconv.FormatInt(file.TrackID, 10)
				}
				_, err = UpdateFileTags(itemCtx, d, opts.Library, targetID, FileTagOptions{Options: options, Runner: opts.Runner, syncDir: opts.syncDir})
			}
		case file.StagingID != "":
			if opts.TagStaged == nil {
				err = fmt.Errorf("staged files cannot be written in this context")
			} else {
				err = opts.TagStaged(itemCtx, file.StagingID, "update", options)
			}
		default:
			_, err = UpdateUnmanagedFileTags(itemCtx, file.resolvedPath, FileTagOptions{Options: options, Runner: opts.Runner, syncDir: opts.syncDir})
		}
		finish()
		if err != nil {
			file.Error, file.ErrorCode = err.Error(), progress.ErrorCode(err)
			result.Failed++
		} else {
			result.Succeeded++
			if file.TrackID > 0 {
				result.TrackIDs = append(result.TrackIDs, file.TrackID)
			}
		}
		result.Files = append(result.Files, file)
		done++
		progress.FileWrite(ctx, "track.tags.edit", done, changed, result.Succeeded)
		if file.ErrorCode == history.RecoveryRequiredCode {
			result.Status = "failed"
			if result.Succeeded > 0 {
				result.Status = "partial"
			}
			return result, err
		}
	}
	var saveErr error
	if d != nil && plan.ChangedTracks > 0 {
		saveErr = takeTrackValues(ctx, d, plan, result)
	}
	switch {
	case saveErr != nil && ctx.Err() != nil:
		result.Status = "cancelled"
	case saveErr != nil || result.Failed > 0:
		result.Status = "partial"
		if result.Succeeded == 0 && result.UpdatedTracks == 0 {
			result.Status = "failed"
		}
	}
	if saveErr != nil {
		return result, saveErr
	}
	return result, result.Err()
}

// takeTrackValues writes the reviewed track info values taken from files, in
// one transaction after the file writes, skipping files whose write failed.
// The result reports them only once that transaction commits.
func takeTrackValues(ctx context.Context, d *sql.DB, plan *TagEditPlan, result *TagEditResult) error {
	failed := map[string]bool{}
	for _, file := range result.Files {
		if file.ErrorCode != "" || file.Error != "" {
			failed[file.Identifier] = true
		}
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	saved := map[string]bool{}
	for _, file := range plan.Files {
		if len(file.TrackChanges) == 0 || failed[file.Identifier] {
			continue
		}
		update := metadataUpdate{ID: file.TrackID}
		for _, change := range file.TrackChanges {
			update.Columns = append(update.Columns, change.Field+" = ?")
			if change.Field == "year" {
				year := int64(0)
				if change.After != "" {
					year, _ = strconv.ParseInt(change.After, 10, 64)
				}
				update.Values = append(update.Values, year)
			} else {
				update.Values = append(update.Values, change.After)
			}
		}
		if err := saveMetadata(ctx, tx, update); err != nil {
			return err
		}
		saved[file.Identifier] = true
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	result.TrackInfoCommitted = true
	result.reportSaved(plan, saved)
	return nil
}

// reportSaved adds the saved track info to the files the write reached, and
// the tracks that only took values among them in request order.
func (r *TagEditResult) reportSaved(plan *TagEditPlan, saved map[string]bool) {
	files := make([]TagEditFile, 0, len(plan.Files))
	for _, file := range plan.Files {
		reached := slices.IndexFunc(r.Files, func(f TagEditFile) bool { return f.Identifier == file.Identifier })
		switch {
		case saved[file.Identifier]:
			r.UpdatedTracks++
			if !slices.Contains(r.TrackIDs, file.TrackID) {
				r.TrackIDs = append(r.TrackIDs, file.TrackID)
			}
			files = append(files, file)
		case reached >= 0:
			files = append(files, r.Files[reached])
		}
	}
	r.Files = files
}
