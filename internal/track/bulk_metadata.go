package track

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/artwork"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/identity"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
	"github.com/nateranda/djtools/musicalkey"
)

const MaxMetadataBatch = 500

// BatchTrackEdit supplies per-track metadata values inside a batch edit.
type BatchTrackEdit struct {
	Identifier string          `json:"identifier"`
	Fields     MetadataFields  `json:"fields"`
	Baseline   *MetadataFields `json:"baseline,omitempty"`
}

// BatchMetadataEdit applies the supplied values to every selected track atomically. DryRun reviews the per-track
// changes without writing; PlanToken binds an apply to that exact review. Changes to artwork always require review.
type BatchMetadataEdit struct {
	Identifiers []string `json:"identifiers"`
	MetadataFields
	Tracks            []BatchTrackEdit `json:"tracks,omitempty"`
	ReportID          string           `json:"report_id,omitempty"`
	Exclude           []string         `json:"exclude,omitempty"`
	DryRun            bool             `json:"dry_run"`
	PlanToken         string           `json:"plan_token"`
	ExpectedRevisions map[int64]string `json:"expected_revisions"`
	ArtworkImage      []byte           `json:"artwork_image"`
	ClearArtwork      bool             `json:"clear_artwork"`
	preparedArtwork   *artwork.Prepared
}

// FieldChange is one field's value before and after an edit. Values are JSON scalars; null means the field is empty
// (no text, year 0, unrated, or no key), so clearing an empty field is no change.
type FieldChange struct {
	Field  string `json:"field"`
	Before any    `json:"before"`
	After  any    `json:"after"`
}

// TrackEdit lists one selected track's changed fields; unchanged tracks have none. Title is the display title read
// before the edit: the track's title, or its filename without an extension.
type TrackEdit struct {
	TrackID         int64         `json:"track_id"`
	Title           string        `json:"title"`
	Changes         []FieldChange `json:"changes"`
	Excluded        bool          `json:"excluded,omitempty"`
	SuggestionState string        `json:"suggestion_state,omitempty"`
	EditedFields    []FieldChange `json:"edited_fields,omitempty"`
}

// UnresolvedTrack is a selector that names no track in the library.
type UnresolvedTrack struct {
	Identifier string `json:"identifier"`
	ErrorCode  string `json:"error_code"`
}

// BatchEditPlan reviews a batch edit. It can apply only when every selector resolves and some field changes.
type BatchEditPlan struct {
	Tracks         []TrackEdit           `json:"tracks"`
	Unresolved     []UnresolvedTrack     `json:"unresolved"`
	SelectedTracks int                   `json:"selected_tracks"`
	ChangedTracks  int                   `json:"changed_tracks"`
	ChangedFields  int                   `json:"changed_fields"`
	ClearedFields  int                   `json:"cleared_fields,omitempty"`
	CanApply       bool                  `json:"can_apply"`
	PlanToken      string                `json:"plan_token"`
	UndoCoverage   undocoverage.Coverage `json:"undo_coverage"`
}

// BatchEditResult reports the committed edit from the plan it applied: the tracks it changed and, per track, each
// field's value before and after.
type BatchEditResult struct {
	TrackIDs      []int64     `json:"track_ids"`
	ChangedFields int         `json:"changed_fields"`
	Tracks        []TrackEdit `json:"tracks"`
}

func (e BatchMetadataEdit) Validate() error {
	if (len(e.Identifiers) == 0 && len(e.Tracks) == 0) || len(e.Identifiers) > MaxMetadataBatch || len(e.Tracks) > MaxMetadataBatch {
		return fmt.Errorf("choose between 1 and %d tracks", MaxMetadataBatch)
	}
	for _, identifier := range e.Identifiers {
		if strings.TrimSpace(identifier) == "" {
			return fmt.Errorf("choose a track for every identifier")
		}
	}
	if err := e.MetadataFields.validate(); err != nil {
		return err
	}
	for _, item := range e.Tracks {
		if strings.TrimSpace(item.Identifier) == "" {
			return fmt.Errorf("choose a track for every per-track edit")
		}
		if err := item.Fields.validate(); err != nil {
			return err
		}
		if len(item.Fields.edits()) == 0 {
			return fmt.Errorf("choose at least one field for each per-track edit")
		}
		if item.Baseline != nil {
			if err := item.Baseline.validate(); err != nil {
				return err
			}
		}
	}
	for _, excluded := range e.Exclude {
		if strings.TrimSpace(excluded) == "" {
			return fmt.Errorf("choose a track for every excluded identifier")
		}
	}
	if e.ArtworkImage != nil && (len(e.ArtworkImage) == 0 || len(e.ArtworkImage) > artwork.MaxUploadBytes) {
		return fmt.Errorf("choose an image no larger than 8 MiB")
	}
	if e.ClearArtwork && e.ArtworkImage != nil {
		return fmt.Errorf("choose either an artwork image or clear artwork")
	}
	changesArtwork := e.ArtworkImage != nil || e.ClearArtwork
	hasShared := len(e.MetadataFields.edits()) > 0 || changesArtwork
	if !hasShared && len(e.Tracks) == 0 {
		return fmt.Errorf("choose at least one field to update")
	}
	if len(e.Identifiers) == 0 && hasShared {
		return fmt.Errorf("choose tracks for shared field changes")
	}
	if changesArtwork && !e.DryRun && e.PlanToken == "" {
		return fmt.Errorf("review changes to artwork before applying them")
	}
	if e.DryRun && e.PlanToken != "" {
		return fmt.Errorf("review without a plan token, then apply with it")
	}
	return nil
}

// PrepareArtwork normalizes the upload ahead of previews and write enrollment, without modifying the library.
func (e *BatchMetadataEdit) PrepareArtwork(ctx context.Context, runner artwork.CommandRunner) error {
	if e.ArtworkImage == nil {
		return nil
	}
	prepared, err := artwork.Prepare(ctx, e.ArtworkImage, runner)
	if err != nil {
		return batchEditError("invalid_artwork", err.Error())
	}
	e.preparedArtwork = prepared
	return nil
}

// fieldEdit is one requested value: After is the reviewed value (nil when it empties the field), Store the column
// value written.
type fieldEdit struct {
	Field, Column string
	After, Store  any
}

// emptyText reports empty optional text as nil, so null and "" compare equal.
func emptyText(value sql.NullString) any {
	if !value.Valid || value.String == "" {
		return nil
	}
	return value.String
}

// edits lists the supplied fields in request order.
func (e MetadataFields) edits() []fieldEdit {
	var edits []fieldEdit
	for _, field := range []struct {
		name  string
		value *string
	}{
		{"title", e.Title}, {"artist", e.Artist}, {"album", e.Album}, {"genre", e.Genre},
		{"comment", e.Comment}, {"label", e.Label}, {"composer", e.Composer}, {"remixer", e.Remixer},
	} {
		if field.value != nil {
			edits = append(edits, fieldEdit{Field: field.name, Column: field.name, After: emptyText(sql.NullString{String: *field.value, Valid: true}), Store: *field.value})
		}
	}
	if e.Year != nil {
		edits = append(edits, fieldEdit{Field: "year", Column: "year", After: emptyNumber(*e.Year, 0), Store: *e.Year})
	}
	if e.RatingStars != nil {
		edits = append(edits, fieldEdit{Field: "rating_stars", Column: "rating", After: emptyNumber(*e.RatingStars, 0), Store: *e.RatingStars * RatingUnitsPerStar})
	}
	// Only the collection column changes; the analysis key saved in PerformanceData.trackData is preserved.
	if e.Key != nil {
		edit := fieldEdit{Field: "key", Column: "key", After: emptyNumber(*e.Key, musicalkey.None), Store: *e.Key}
		if *e.Key == musicalkey.None {
			edit.Store = nil
		}
		edits = append(edits, edit)
	}
	return edits
}

func (e BatchMetadataEdit) artworkEdit() (fieldEdit, error) {
	edit := fieldEdit{Field: "artwork", Column: "albumArt"}
	if e.ArtworkImage != nil {
		if e.preparedArtwork == nil {
			return edit, fmt.Errorf("prepare the artwork image before planning the batch")
		}
		edit.After, edit.Store = e.preparedArtwork.Hash, e.preparedArtwork.Hash
	}
	return edit, nil
}

func emptyNumber(value, empty int64) any {
	if value == empty {
		return nil
	}
	return value
}

// batchEvidence is what a review binds: the track's identity, location, edit time and the edited fields' values.
type batchEvidence struct {
	ID       int64
	OriginID sql.NullInt64
	Origin   sql.NullString
	Path     sql.NullString
	LastEdit sql.NullString
	Before   []any
	Artwork  *batchArtworkEvidence `json:",omitempty"`
}

type batchArtworkEvidence struct {
	ID     sql.NullInt64
	URI    sql.NullString
	Source sql.NullString
	Hash   sql.NullString
}

// reviewedValue reports an intact image by its normalized hash. A broken reference still needs to be cleared.
func (a batchArtworkEvidence) reviewedValue() any {
	if a.ID.Int64 > 0 && a.Hash.String != "" && a.Source.String == a.Hash.String && a.URI.String == fmt.Sprintf("image://planck/%d", a.ID.Int64) {
		return a.Hash.String
	}
	if a.ID.Int64 > 0 || a.URI.String != "" || a.Source.String != "" {
		return true
	}
	return nil
}

// readBatchTrack reads the evidence and the reviewed value of every edited field.
func readBatchTrack(ctx context.Context, q db.Executor, id int64, edits []fieldEdit) (batchEvidence, string, error) {
	var e batchEvidence
	var title, filename sql.NullString
	var year, rating, key sql.NullInt64
	text := make([]sql.NullString, len(transformFields))
	args := []any{&e.OriginID, &e.Origin, &e.Path, &e.LastEdit, &filename, &year, &rating, &key}
	for i := range text {
		args = append(args, &text[i])
	}
	query := "SELECT originTrackId,originDatabaseUuid,path,CAST(lastEditTime AS TEXT),filename,year,rating,key," + strings.Join(transformFields, ",")
	if slices.ContainsFunc(edits, func(edit fieldEdit) bool { return edit.Field == "artwork" }) {
		e.Artwork = new(batchArtworkEvidence)
		args = append(args, &e.Artwork.ID, &e.Artwork.URI, &e.Artwork.Source, &e.Artwork.Hash)
		query += ",albumArtId,albumArt,albumArtSourceHash,(SELECT hash FROM AlbumArt WHERE AlbumArt.id=Track.albumArtId)"
	}
	query += " FROM Track WHERE id=?"
	if err := q.QueryRowContext(ctx, query, id).Scan(args...); err != nil {
		return e, "", err
	}
	e.ID = id
	title = text[0]
	for _, edit := range edits {
		var before any
		switch edit.Field {
		case "artwork":
			before = e.Artwork.reviewedValue()
		case "year":
			before = emptyNumber(year.Int64, 0)
		case "rating_stars":
			before = emptyNumber(min(MaxRatingStars, max(0, rating.Int64/RatingUnitsPerStar)), 0)
		case "key":
			before = nil
			if key.Valid {
				before = emptyNumber(key.Int64, musicalkey.None)
			}
		default:
			for i, name := range transformFields {
				if name == edit.Field {
					before = emptyText(text[i])
				}
			}
		}
		e.Before = append(e.Before, before)
	}
	display := title.String
	if strings.TrimSpace(display) == "" {
		display = strings.TrimSuffix(filename.String, filepath.Ext(filename.String))
	}
	return e, display, nil
}

type resolvedBatch struct {
	ids        []int64
	unresolved []UnresolvedTrack
	shared     map[int64]bool
	perTrack   map[int64][]fieldEdit
	baselines  map[int64][]fieldEdit
	excluded   map[int64]bool
}

// resolveBatch resolves shared identifiers and per-track edits in first-seen order, deduplicating shared aliases;
// selectors naming no track are returned separately with not_found.
func resolveBatch(ctx context.Context, d *sql.DB, identifiers []string, tracks []BatchTrackEdit, exclude []string) (resolvedBatch, error) {
	resolved := resolvedBatch{
		ids:        []int64{},
		unresolved: []UnresolvedTrack{},
		shared:     map[int64]bool{},
		perTrack:   map[int64][]fieldEdit{},
		baselines:  map[int64][]fieldEdit{},
		excluded:   map[int64]bool{},
	}
	seen := map[int64]bool{}
	missing := map[string]bool{}
	for _, identifier := range identifiers {
		t, err := db.FindTrack(ctx, d, identifier)
		if errors.Is(err, sql.ErrNoRows) {
			t, err = nil, nil
		}
		if err != nil {
			return resolved, fmt.Errorf("finding track to edit: %w", err)
		}
		if t == nil {
			if !missing[identifier] {
				resolved.unresolved = append(resolved.unresolved, UnresolvedTrack{Identifier: identifier, ErrorCode: "not_found"})
				missing[identifier] = true
			}
			continue
		}
		resolved.shared[t.ID] = true
		if !seen[t.ID] {
			resolved.ids = append(resolved.ids, t.ID)
			seen[t.ID] = true
		}
	}
	for _, item := range tracks {
		t, err := db.FindTrack(ctx, d, item.Identifier)
		if errors.Is(err, sql.ErrNoRows) {
			t, err = nil, nil
		}
		if err != nil {
			return resolved, fmt.Errorf("finding track to edit: %w", err)
		}
		if t == nil {
			if !missing[item.Identifier] {
				resolved.unresolved = append(resolved.unresolved, UnresolvedTrack{Identifier: item.Identifier, ErrorCode: "not_found"})
				missing[item.Identifier] = true
			}
			continue
		}
		if _, dup := resolved.perTrack[t.ID]; dup {
			return resolved, fmt.Errorf("choose each track at most once in per-track edits")
		}
		resolved.perTrack[t.ID] = item.Fields.edits()
		if item.Baseline != nil {
			resolved.baselines[t.ID] = item.Baseline.edits()
		}
		if !seen[t.ID] {
			resolved.ids = append(resolved.ids, t.ID)
			seen[t.ID] = true
		}
	}
	for _, ex := range exclude {
		t, err := db.FindTrack(ctx, d, ex)
		if errors.Is(err, sql.ErrNoRows) {
			t, err = nil, nil
		}
		if err != nil {
			return resolved, fmt.Errorf("finding excluded track: %w", err)
		}
		if t != nil {
			resolved.excluded[t.ID] = true
		}
	}
	if len(resolved.ids) > MaxMetadataBatch {
		return resolved, batchEditError("batch_limit_exceeded", fmt.Sprintf("choose between 1 and %d tracks", MaxMetadataBatch))
	}
	return resolved, nil
}

// mergeTrackEdits overlays per-track edits on top of shared edits, preserving field order.
func mergeTrackEdits(shared, overrides []fieldEdit) []fieldEdit {
	if len(overrides) == 0 {
		return shared
	}
	if len(shared) == 0 {
		return overrides
	}
	merged := slices.Clone(shared)
	for _, override := range overrides {
		replaced := false
		for i := range merged {
			if merged[i].Field == override.Field {
				merged[i] = override
				replaced = true
				break
			}
		}
		if !replaced {
			merged = append(merged, override)
		}
	}
	return merged
}

func (e BatchMetadataEdit) plan(ctx context.Context, q db.Executor, root string, resolved resolvedBatch) (*BatchEditPlan, error) {
	ids, unresolved := resolved.ids, resolved.unresolved
	if e.ExpectedRevisions != nil && (len(e.ExpectedRevisions) != len(ids) || len(unresolved) != 0) {
		return nil, batchEditError("track_changed_since_view", "the track selection changed after it was opened")
	}
	sharedEdits := e.MetadataFields.edits()
	if e.ClearArtwork || e.ArtworkImage != nil {
		cover, err := e.artworkEdit()
		if err != nil {
			return nil, err
		}
		sharedEdits = append(sharedEdits, cover)
	}
	var uuid string
	if err := q.QueryRowContext(ctx, "SELECT uuid FROM Information WHERE id=1").Scan(&uuid); err != nil {
		return nil, err
	}
	plan := &BatchEditPlan{Tracks: make([]TrackEdit, 0, len(ids)), Unresolved: unresolved, SelectedTracks: len(ids)}
	evidence := make([]batchEvidence, 0, len(ids))
	stored := make([][][2]any, 0, len(ids))
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if e.ExpectedRevisions != nil {
			if err := checkMetadataRevision(ctx, q, id, e.ExpectedRevisions[id]); err != nil {
				return nil, err
			}
		}
		var base []fieldEdit
		if resolved.shared[id] {
			base = sharedEdits
		}
		edits := mergeTrackEdits(base, resolved.perTrack[id])
		ev, title, err := readBatchTrack(ctx, q, id, edits)
		if err != nil {
			return nil, err
		}
		evidence = append(evidence, ev)
		rowStored := make([][2]any, len(edits))
		for i, edit := range edits {
			rowStored[i] = [2]any{edit.Column, edit.Store}
		}
		stored = append(stored, rowStored)
		tr := TrackEdit{TrackID: id, Title: title, Changes: []FieldChange{}, Excluded: resolved.excluded[id]}
		for i, edit := range edits {
			if ev.Before[i] == edit.After {
				continue
			}
			tr.Changes = append(tr.Changes, FieldChange{Field: edit.Field, Before: ev.Before[i], After: edit.After})
		}
		if baselineEdits := resolved.baselines[id]; len(baselineEdits) > 0 {
			bev, _, err := readBatchTrack(ctx, q, id, baselineEdits)
			if err != nil {
				return nil, err
			}
			for i, b := range baselineEdits {
				if bev.Before[i] != b.After {
					tr.EditedFields = append(tr.EditedFields, FieldChange{Field: b.Field, Before: b.After, After: bev.Before[i]})
				}
			}
			switch {
			case len(tr.Changes) == 0:
				tr.SuggestionState = "already_applied"
			case len(tr.EditedFields) > 0:
				tr.SuggestionState = "edited_since"
			default:
				tr.SuggestionState = "pending"
			}
		}
		if !tr.Excluded && len(tr.Changes) > 0 {
			plan.ChangedTracks++
			plan.ChangedFields += len(tr.Changes)
			for _, change := range tr.Changes {
				if change.Before != nil && change.After == nil {
					plan.ClearedFields++
				}
			}
		}
		plan.Tracks = append(plan.Tracks, tr)
	}
	plan.CanApply = len(unresolved) == 0 && plan.ChangedFields > 0
	excludedIDs := make([]int64, 0, len(resolved.excluded))
	for _, id := range ids {
		if resolved.excluded[id] {
			excludedIDs = append(excludedIDs, id)
		}
	}
	encoded, err := json.Marshal(struct {
		UUID, Root string
		Edits      [][][2]any
		Unresolved []UnresolvedTrack
		Tracks     []batchEvidence
		Excluded   []int64 `json:",omitempty"`
	}{uuid, root, stored, unresolved, evidence, excludedIDs})
	if err != nil {
		return nil, err
	}
	plan.UndoCoverage = undocoverage.Of(undocoverage.RestoresValues(plan.ChangedTracks, undocoverage.UnitTrack))
	sum := sha256.Sum256(encoded)
	plan.PlanToken = hex.EncodeToString(sum[:])
	return plan, nil
}

func batchEditError(code, message string) error {
	return &progress.Error{Code: code, Cause: errors.New(message)}
}

// PreviewMetadataBatch reviews the edit in a read-only transaction; it never writes or enrolls a safety snapshot.
func PreviewMetadataBatch(ctx context.Context, d *sql.DB, edit BatchMetadataEdit) (*BatchEditPlan, error) {
	if err := edit.Validate(); err != nil {
		return nil, err
	}
	resolved, err := resolveBatch(ctx, d, edit.Identifiers, edit.Tracks, edit.Exclude)
	if err != nil {
		return nil, err
	}
	root, err := identity.LibraryPath(ctx, d)
	if err != nil {
		return nil, err
	}
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return edit.plan(ctx, tx, root, resolved)
}

// checkBatchPlan refuses a missing selection, a stale review and a reviewed plan with nothing to change.
func checkBatchPlan(plan *BatchEditPlan, token string) error {
	if len(plan.Unresolved) > 0 {
		return &progress.Error{Code: "not_found", Cause: fmt.Errorf("track %q: %w", plan.Unresolved[0].Identifier, sql.ErrNoRows)}
	}
	if token == "" {
		return nil
	}
	if token != plan.PlanToken {
		return batchEditError("metadata_edit_stale", "review the current track information before applying the edit")
	}
	if !plan.CanApply {
		return batchEditError("metadata_edit_unchanged", "the reviewed edit changes nothing")
	}
	return nil
}

// CheckMetadataBatch runs before Desktop checks, snapshots and history enrollment, so a refused apply leaves none.
func CheckMetadataBatch(ctx context.Context, d *sql.DB, edit BatchMetadataEdit) error {
	review := edit
	review.DryRun, review.PlanToken = true, ""
	plan, err := PreviewMetadataBatch(ctx, d, review)
	if err != nil {
		return err
	}
	return checkBatchPlan(plan, edit.PlanToken)
}

// EditMetadataBatch resolves the complete selection before writing and deduplicates aliases in first-seen order. It
// plans again inside the write transaction, rechecks a supplied plan token there, and writes only changed fields; a
// failed write rolls the whole batch back.
func EditMetadataBatch(ctx context.Context, d *sql.DB, edit BatchMetadataEdit) (*BatchEditResult, error) {
	if err := edit.Validate(); err != nil {
		return nil, err
	}
	if edit.DryRun {
		return nil, fmt.Errorf("a dry run reviews the edit; preview it instead")
	}
	resolved, err := resolveBatch(ctx, d, edit.Identifiers, edit.Tracks, edit.Exclude)
	if err != nil {
		return nil, err
	}
	root, err := identity.LibraryPath(ctx, d)
	if err != nil {
		return nil, err
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	review := edit
	review.PlanToken = ""
	plan, err := review.plan(ctx, tx, root, resolved)
	if err != nil {
		return nil, err
	}
	if err := checkBatchPlan(plan, edit.PlanToken); err != nil {
		return nil, err
	}
	sharedEdits := edit.MetadataFields.edits()
	editsFor := func(shared []fieldEdit) func(int64) []fieldEdit {
		return func(id int64) []fieldEdit {
			var base []fieldEdit
			if resolved.shared[id] {
				base = shared
			}
			return mergeTrackEdits(base, resolved.perTrack[id])
		}
	}
	if edit.ClearArtwork {
		sharedEdits = append(sharedEdits, artworkBatchColumns(nil, nil, nil)...)
	} else if edit.preparedArtwork != nil && slices.ContainsFunc(plan.Tracks, func(row TrackEdit) bool {
		return slices.ContainsFunc(row.Changes, func(change FieldChange) bool { return change.Field == "artwork" })
	}) {
		// Store the shared image once, after the review has been rechecked inside the transaction.
		var result *BatchEditResult
		err := edit.preparedArtwork.CommitBatch(ctx, tx, root, func(id int64) error {
			sharedWithArt := append(slices.Clone(sharedEdits), artworkBatchColumns(id, fmt.Sprintf("image://planck/%d", id), edit.preparedArtwork.Hash)...)
			var err error
			result, err = applyMetadataRows(ctx, tx, plan, editsFor(sharedWithArt))
			return err
		})
		if err != nil {
			return nil, err
		}
		return result, nil
	}
	result, err := applyMetadataRows(ctx, tx, plan, editsFor(sharedEdits))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

func artworkBatchColumns(id, uri, source any) []fieldEdit {
	return []fieldEdit{
		{Field: "artwork", Column: "albumArtId", Store: id},
		{Field: "artwork", Column: "albumArt", Store: uri},
		{Field: "artwork", Column: "albumArtSourceHash", Store: source},
	}
}

func applyMetadataRows(ctx context.Context, tx *sql.Tx, plan *BatchEditPlan, editsForTrack func(int64) []fieldEdit) (*BatchEditResult, error) {
	result := &BatchEditResult{TrackIDs: []int64{}, ChangedFields: plan.ChangedFields, Tracks: []TrackEdit{}}
	for _, tr := range plan.Tracks {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if tr.Excluded || len(tr.Changes) == 0 {
			continue
		}
		update := metadataUpdate{ID: tr.TrackID}
		edits := editsForTrack(tr.TrackID)
		for _, change := range tr.Changes {
			for _, e := range edits {
				if e.Field != change.Field {
					continue
				}
				if e.Store == nil {
					update.Columns = append(update.Columns, e.Column+" = NULL")
					continue
				}
				update.Columns = append(update.Columns, e.Column+" = ?")
				update.Values = append(update.Values, e.Store)
			}
		}
		if err := saveMetadata(ctx, tx, update); err != nil {
			return nil, err
		}
		result.TrackIDs = append(result.TrackIDs, tr.TrackID)
		result.Tracks = append(result.Tracks, tr)
	}
	return result, nil
}
