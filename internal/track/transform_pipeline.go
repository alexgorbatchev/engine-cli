package track

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/identity"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"golang.org/x/text/transform"
)

const (
	// SplitArtistEmptyCode flags a split that would produce an empty artist.
	SplitArtistEmptyCode = "metadata_split_artist_empty"
	maxTransformSteps    = 16
	maxExclusions        = 65536
)

// TransformExclusion excludes either one track's field or the entire track (when Field is empty).
type TransformExclusion struct {
	TrackID int64  `json:"track_id"`
	Field   string `json:"field,omitempty"`
}

// TransformStep describes one ordered pass inside track.batch.transform.
type TransformStep struct {
	Kind            string   `json:"kind"`
	Fields          []string `json:"fields,omitempty"`
	Find            string   `json:"find,omitempty"`
	Replacement     *string  `json:"replacement,omitempty"`
	Mode            string   `json:"mode,omitempty"`
	MatchCase       bool     `json:"match_case,omitempty"`
	TrimSpaces      bool     `json:"trim_spaces,omitempty"`
	Recipe          string   `json:"recipe,omitempty"`
	Language        string   `json:"language,omitempty"`
	Separator       string   `json:"separator,omitempty"`
	OnlyEmptyArtist *bool    `json:"only_empty_artist,omitempty"`
}

// BatchTransformOptions runs one or more ordered metadata cleanup passes over
// explicit tracks, a playlist, or the whole library under one reviewed plan token.
type BatchTransformOptions struct {
	Identifiers         []string             `json:"identifiers,omitempty"`
	PlaylistID          int64                `json:"playlist_id,omitempty"`
	Library             bool                 `json:"library,omitempty"`
	Steps               []TransformStep      `json:"steps"`
	Exclude             []TransformExclusion `json:"exclude,omitempty"`
	KeepAsWrittenAdd    []string             `json:"keep_as_written_add,omitempty"`
	KeepAsWrittenRemove []string             `json:"keep_as_written_remove,omitempty"`
	DryRun              bool                 `json:"dry_run"`
	PlanToken           string               `json:"plan_token,omitempty"`
}

func validateExclusions(exclusions []TransformExclusion) error {
	if len(exclusions) > maxExclusions {
		return fmt.Errorf("exclude at most %d changes", maxExclusions)
	}
	for _, ex := range exclusions {
		if ex.TrackID <= 0 {
			return fmt.Errorf("excluded track_id must be positive")
		}
		if ex.Field != "" && !slices.Contains(transformFields, ex.Field) {
			return fmt.Errorf("excluded field %q is not supported", ex.Field)
		}
	}
	return nil
}

func buildExclusionMap(exclusions []TransformExclusion) map[int64]map[string]bool {
	if len(exclusions) == 0 {
		return nil
	}
	m := make(map[int64]map[string]bool, len(exclusions))
	for _, ex := range exclusions {
		fields, ok := m[ex.TrackID]
		if !ok {
			fields = make(map[string]bool)
			m[ex.TrackID] = fields
		}
		fields[ex.Field] = true
	}
	return m
}

func isExcluded(exclusions map[int64]map[string]bool, trackID int64, field string) bool {
	if exclusions == nil {
		return false
	}
	fields, ok := exclusions[trackID]
	if !ok {
		return false
	}
	return fields[""] || fields[field]
}

func validateFieldsList(fields []string) error {
	if len(fields) == 0 || len(fields) > len(transformFields) {
		return fmt.Errorf("choose text fields to transform")
	}
	seen := make(map[string]bool, len(fields))
	for _, field := range fields {
		if !slices.Contains(transformFields, field) || seen[field] {
			return fmt.Errorf("choose each supported text field at most once")
		}
		seen[field] = true
	}
	return nil
}

func parseLanguageTag(lang string) (language.Tag, error) {
	if lang == "" {
		return language.Und, nil
	}
	if len(lang) > 128 {
		return language.Und, fmt.Errorf("supply a valid language tag of at most 128 bytes")
	}
	tag, err := language.Parse(lang)
	if err != nil {
		return language.Und, fmt.Errorf("supply a valid BCP 47 language tag")
	}
	return tag, nil
}

type compiledStep struct {
	step            TransformStep
	fields          []string
	replacement     boundedReplacement
	langTag         language.Tag
	caser           cases.Caser
	onlyEmptyArtist bool
	separator       string
}

func compileStep(step TransformStep) (compiledStep, error) {
	switch step.Kind {
	case "find_replace":
		if err := validateFieldsList(step.Fields); err != nil {
			return compiledStep{}, err
		}
		if step.Replacement == nil || !utf8.ValidString(*step.Replacement) || len(*step.Replacement) > 65536 {
			return compiledStep{}, fmt.Errorf("supply replacement text, including an empty string to remove matches")
		}
		if step.Find == "" || !utf8.ValidString(step.Find) || len(step.Find) > 4096 {
			return compiledStep{}, fmt.Errorf("supply nonempty find text of at most 4096 bytes")
		}
		pattern := step.Find
		mode := step.Mode
		if mode == "" {
			mode = "literal"
		}
		switch mode {
		case "literal":
			pattern = regexp.QuoteMeta(pattern)
		case "regex":
		default:
			return compiledStep{}, fmt.Errorf("choose literal or regex matching")
		}
		if !step.MatchCase {
			pattern = "(?i)" + pattern
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			return compiledStep{}, transformError(FindPatternInvalidCode, "supply a valid Go regular expression")
		}
		step.Mode = mode
		return compiledStep{
			step:        step,
			fields:      slices.Clone(step.Fields),
			replacement: newBoundedReplacement(re, *step.Replacement, mode == "regex"),
		}, nil

	case "trim_spaces":
		if err := validateFieldsList(step.Fields); err != nil {
			return compiledStep{}, err
		}
		return compiledStep{step: step, fields: slices.Clone(step.Fields)}, nil

	case "capitalize":
		if err := validateFieldsList(step.Fields); err != nil {
			return compiledStep{}, err
		}
		tag, err := parseLanguageTag(step.Language)
		if err != nil {
			return compiledStep{}, err
		}
		cs := compiledStep{step: step, fields: slices.Clone(step.Fields), langTag: tag}
		switch step.Recipe {
		case "fix_case", "smart_title":
			return cs, nil
		case "upper":
			cs.caser = cases.Upper(tag)
			return cs, nil
		case "lower":
			cs.caser = cases.Lower(tag)
			return cs, nil
		case "title":
			cs.caser = cases.Title(tag)
			return cs, nil
		default:
			return compiledStep{}, fmt.Errorf("choose fix_case, smart_title, title, lower or upper capitalization")
		}

	case "split_artist_title":
		sep := step.Separator
		if sep == "" {
			sep = " - "
		}
		if !utf8.ValidString(sep) || len(sep) > 64 {
			return compiledStep{}, fmt.Errorf("supply a valid separator of at most 64 bytes")
		}
		onlyEmpty := true
		if step.OnlyEmptyArtist != nil {
			onlyEmpty = *step.OnlyEmptyArtist
		}
		step.Separator = sep
		return compiledStep{
			step:            step,
			fields:          []string{"title", "artist"},
			onlyEmptyArtist: onlyEmpty,
			separator:       sep,
		}, nil

	default:
		return compiledStep{}, fmt.Errorf("unsupported transform step kind %q", step.Kind)
	}
}

func (o BatchTransformOptions) Validate() error {
	scopes := 0
	if len(o.Identifiers) > 0 {
		scopes++
	}
	if o.PlaylistID != 0 {
		scopes++
	}
	if o.Library {
		scopes++
	}
	if scopes != 1 {
		return fmt.Errorf("choose exactly one scope: identifiers, playlist_id, or library")
	}
	if len(o.Identifiers) > MaxMetadataBatch {
		return fmt.Errorf("choose between 1 and %d tracks", MaxMetadataBatch)
	}
	for _, id := range o.Identifiers {
		if strings.TrimSpace(id) == "" {
			return fmt.Errorf("choose a track for every identifier")
		}
	}
	if o.PlaylistID < 0 {
		return fmt.Errorf("playlist_id must be positive")
	}
	if len(o.Steps) == 0 || len(o.Steps) > maxTransformSteps {
		return fmt.Errorf("supply between 1 and %d transform steps", maxTransformSteps)
	}
	for _, step := range o.Steps {
		if _, err := compileStep(step); err != nil {
			return err
		}
	}
	if err := validateExclusions(o.Exclude); err != nil {
		return err
	}
	if _, err := normalizeSpellings(o.KeepAsWrittenAdd); err != nil {
		return err
	}
	if _, err := normalizeSpellings(o.KeepAsWrittenRemove); err != nil {
		return err
	}
	return nil
}

var collapseSpacesRe = regexp.MustCompile(`[^\S\r\n]{2,}`)

func trimAndCollapseSpaces(s string) string {
	trimmed := strings.TrimSpace(s)
	return collapseSpacesRe.ReplaceAllString(trimmed, " ")
}

func applyCaserBounded(ctx context.Context, c cases.Caser, source string, remaining int) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if len(source) > transformFieldBytes {
		return "", transformTooLarge()
	}
	if !utf8.ValidString(source) {
		return "", fmt.Errorf("capitalization requires valid UTF-8 metadata")
	}
	limit := min(transformFieldBytes, remaining)
	src := []byte(source)
	for size := min(limit+1, max(32, len(src))); ; size = min(limit+1, size*2) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		c.Reset()
		out := make([]byte, size)
		n, _, err := c.Transform(out, src, true)
		if n > limit || err == transform.ErrShortDst && size == limit+1 {
			return "", transformTooLarge()
		}
		if err == transform.ErrShortDst {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("capitalizing metadata: %w", err)
		}
		return string(out[:n]), nil
	}
}

func splitOnceArtistTitle(title, sep string) (left, right string, ok bool) {
	if sep == " - " {
		// Accept ASCII hyphen, en-dash, or em-dash surrounded by spaces when using the default separator.
		for _, candidate := range []string{" - ", " – ", " — "} {
			if before, after, found := strings.Cut(title, candidate); found {
				return strings.TrimSpace(before), strings.TrimSpace(after), true
			}
		}
		// Also catch edge case where title starts with "- " or ends with " -" (risky split).
		if strings.HasPrefix(title, "- ") {
			return "", strings.TrimSpace(strings.TrimPrefix(title, "- ")), true
		}
		if strings.HasSuffix(title, " -") {
			return strings.TrimSpace(strings.TrimSuffix(title, " -")), "", true
		}
		return "", "", false
	}
	before, after, found := strings.Cut(title, sep)
	if !found {
		return "", "", false
	}
	return strings.TrimSpace(before), strings.TrimSpace(after), true
}

func resolvePlaylistScope(ctx context.Context, q db.Executor, playlistID int64) ([]int64, error) {
	var exists int64
	if err := q.QueryRowContext(ctx, "SELECT id FROM Playlist WHERE id = ?", playlistID).Scan(&exists); err != nil {
		if err == sql.ErrNoRows {
			return nil, transformError("not_found", "playlist not found")
		}
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `
		SELECT pe.trackId
		FROM PlaylistEntity pe
		INNER JOIN Track t ON t.id = pe.trackId
		WHERE pe.listId = ?
		ORDER BY pe.id
	`, playlistID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []int64{}
	seen := make(map[int64]bool)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if !seen[id] {
			seen[id] = true
			if len(ids) >= transformBatchBytes/256 {
				return nil, transformTooLarge()
			}
			ids = append(ids, id)
		}
	}
	return ids, rows.Err()
}

func resolveLibraryScope(ctx context.Context, q db.Executor) ([]int64, error) {
	rows, err := q.QueryContext(ctx, "SELECT id FROM Track ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if len(ids) >= transformBatchBytes/256 {
			return nil, transformTooLarge()
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func planBatchTransform(ctx context.Context, q db.Executor, libDir, root string, opts BatchTransformOptions, explicitIDs []int64) (*MetadataTransformPlan, []string, error) {
	compiled := make([]compiledStep, len(opts.Steps))
	for i, step := range opts.Steps {
		cs, err := compileStep(step)
		if err != nil {
			return nil, nil, err
		}
		compiled[i] = cs
	}

	var ids []int64
	var err error
	switch {
	case opts.Library:
		ids, err = resolveLibraryScope(ctx, q)
	case opts.PlaylistID > 0:
		ids, err = resolvePlaylistScope(ctx, q, opts.PlaylistID)
	default:
		ids = explicitIDs
	}
	if err != nil {
		return nil, nil, err
	}

	savedKeep, err := ReadKeepAsWritten(ctx, libDir)
	if err != nil {
		return nil, nil, err
	}
	nextKeep, effectiveAdd, effectiveRemove, draftSet, err := computeKeepAsWrittenDelta(savedKeep, opts.KeepAsWrittenAdd, opts.KeepAsWrittenRemove)
	if err != nil {
		return nil, nil, err
	}

	var uuidBytes int64
	if err := q.QueryRowContext(ctx, "SELECT COALESCE(length(CAST(uuid AS BLOB)),0) FROM Information WHERE id=1").Scan(&uuidBytes); err != nil {
		return nil, nil, err
	}
	if uuidBytes > transformFieldBytes {
		return nil, nil, transformTooLarge()
	}
	var uuid string
	if err := q.QueryRowContext(ctx, "SELECT uuid FROM Information WHERE id=1").Scan(&uuid); err != nil {
		return nil, nil, err
	}

	exclusions := buildExclusionMap(opts.Exclude)
	plan := &MetadataTransformPlan{
		Tracks:              make([]TrackTransform, 0, len(ids)),
		SelectedTracks:      len(ids),
		KeepAsWrittenList:   savedKeep,
		KeepAsWrittenAdd:    effectiveAdd,
		KeepAsWrittenRemove: effectiveRemove,
	}
	evidence := make([]transformEvidence, 0, len(ids))
	evidenceBytes, outputBytes := int(uuidBytes), 0

	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		columns := []string{"originDatabaseUuid", "path", "filename", "lastEditTime"}
		columns = append(columns, transformFields...)
		lengths := make([]string, len(columns))
		for i, column := range columns {
			lengths[i] = "COALESCE(length(CAST(" + column + " AS BLOB)),0)"
		}
		var largest, total int64
		if err := q.QueryRowContext(ctx, "SELECT max("+strings.Join(lengths, ",")+"),"+strings.Join(lengths, "+")+" FROM Track WHERE id=?", id).Scan(&largest, &total); err != nil {
			return nil, nil, err
		}
		if largest > transformFieldBytes || total > int64(transformBatchBytes-evidenceBytes) {
			return nil, nil, transformTooLarge()
		}
		evidenceBytes += int(total)
		e := transformEvidence{ID: id, Values: make([]sql.NullString, len(transformFields))}
		args := []any{&e.OriginID, &e.OriginUUID, &e.Path, &e.Filename, &e.LastEdit}
		for i := range e.Values {
			args = append(args, &e.Values[i])
		}
		if err := q.QueryRowContext(ctx, "SELECT originTrackId,originDatabaseUuid,path,filename,CAST(lastEditTime AS TEXT),title,artist,album,genre,comment,label,composer,remixer FROM Track WHERE id=?", id).Scan(args...); err != nil {
			return nil, nil, err
		}
		evidence = append(evidence, e)

		// Working copy of field values across ordered steps.
		cur := make([]string, len(transformFields))
		present := make([]bool, len(transformFields))
		lastStep := make([]int, len(transformFields))
		fieldErr := make([]string, len(transformFields))
		for i, v := range e.Values {
			cur[i] = v.String
			present[i] = v.Valid
			lastStep[i] = -1
		}

		// Track kept-as-written matches for this track (deduplicated per field).
		keptByField := make(map[string]KeptAsWrittenMatch)

		for stepIdx, cs := range compiled {
			switch cs.step.Kind {
			case "find_replace":
				for _, field := range cs.fields {
					fi := slices.Index(transformFields, field)
					if !present[fi] {
						continue
					}
					after, err := cs.replacement.replace(ctx, cur[fi], transformBatchBytes-outputBytes)
					if err != nil {
						return nil, nil, err
					}
					if after != cur[fi] {
						if cs.step.TrimSpaces {
							after = trimAndCollapseSpaces(after)
						}
						outputBytes += len(after)
						if outputBytes > transformBatchBytes {
							return nil, nil, transformTooLarge()
						}
						cur[fi] = after
						lastStep[fi] = stepIdx
					}
				}

			case "trim_spaces":
				for _, field := range cs.fields {
					fi := slices.Index(transformFields, field)
					if !present[fi] {
						continue
					}
					after := trimAndCollapseSpaces(cur[fi])
					if after != cur[fi] {
						outputBytes += len(after)
						if outputBytes > transformBatchBytes {
							return nil, nil, transformTooLarge()
						}
						cur[fi] = after
						lastStep[fi] = stepIdx
					}
				}

			case "capitalize":
				for _, field := range cs.fields {
					fi := slices.Index(transformFields, field)
					if !present[fi] {
						continue
					}
					if cs.step.Recipe == "fix_case" || cs.step.Recipe == "smart_title" {
						res := applySmartCase(cs.step.Recipe, cur[fi], cs.langTag, nextKeep)
						if res.WasKept {
							source := "saved"
							if draftSet[strings.ToLower(res.KeptBy)] {
								source = "draft"
							}
							keptByField[field] = KeptAsWrittenMatch{
								TrackID:  id,
								Title:    e.Values[0].String,
								Artist:   e.Values[1].String,
								Field:    field,
								Value:    cur[fi],
								WouldBe:  res.WouldBe,
								Spelling: res.KeptBy,
								Source:   source,
							}
						}
						if res.After != cur[fi] {
							outputBytes += len(res.After)
							if outputBytes > transformBatchBytes {
								return nil, nil, transformTooLarge()
							}
							cur[fi] = res.After
							lastStep[fi] = stepIdx
						}
					} else {
						after, err := applyCaserBounded(ctx, cs.caser, cur[fi], transformBatchBytes-outputBytes)
						if err != nil {
							return nil, nil, err
						}
						if after != cur[fi] {
							outputBytes += len(after)
							cur[fi] = after
							lastStep[fi] = stepIdx
						}
					}
				}

			case "split_artist_title":
				titleIdx := 0
				artistIdx := 1
				if !present[titleIdx] {
					continue
				}
				if cs.onlyEmptyArtist && strings.TrimSpace(cur[artistIdx]) != "" {
					continue
				}
				left, right, ok := splitOnceArtistTitle(cur[titleIdx], cs.separator)
				if !ok {
					continue
				}
				if left == "" {
					fieldErr[artistIdx] = SplitArtistEmptyCode
					lastStep[artistIdx] = stepIdx
					continue
				}
				if right == "" {
					cur[titleIdx] = ""
					fieldErr[titleIdx] = "metadata_title_required"
					lastStep[titleIdx] = stepIdx
					continue
				}
				outputBytes += len(left) + len(right)
				if outputBytes > transformBatchBytes {
					return nil, nil, transformTooLarge()
				}
				cur[artistIdx] = left
				present[artistIdx] = true
				lastStep[artistIdx] = stepIdx
				cur[titleIdx] = right
				lastStep[titleIdx] = stepIdx
			}
		}

		for _, field := range transformFields {
			if m, ok := keptByField[field]; ok {
				plan.KeptAsWritten = append(plan.KeptAsWritten, m)
			}
		}

		tr := TrackTransform{TrackID: id, Title: e.Values[0].String, Artist: e.Values[1].String, Changes: []MetadataChange{}}
		trackHasApplicable := false
		for fi, field := range transformFields {
			before := e.Values[fi].String
			after := cur[fi]
			errCode := fieldErr[fi]
			if errCode == "" && after == before {
				continue
			}
			if field == "title" && strings.TrimSpace(after) == "" {
				errCode = "metadata_title_required"
			}
			stepIdx := lastStep[fi]
			var stepPtr *int
			if stepIdx >= 0 {
				v := stepIdx
				stepPtr = &v
			}
			userExcluded := isExcluded(exclusions, id, field)
			excluded := userExcluded || errCode != ""
			change := MetadataChange{
				Field:     field,
				Before:    before,
				After:     after,
				ErrorCode: errCode,
				StepIndex: stepPtr,
				Excluded:  excluded,
			}
			tr.Changes = append(tr.Changes, change)
			if errCode != "" {
				plan.IssueFields++
			} else if userExcluded {
				plan.ExcludedFields++
			} else {
				plan.ChangedFields++
				trackHasApplicable = true
			}
		}
		if trackHasApplicable {
			plan.ChangedTracks++
		}
		plan.Tracks = append(plan.Tracks, tr)
	}

	hasKeepChanges := len(effectiveAdd) > 0 || len(effectiveRemove) > 0
	plan.CanApply = plan.ChangedFields > 0 || hasKeepChanges

	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	tokenOpts := opts
	tokenOpts.DryRun = false
	tokenOpts.PlanToken = ""
	tokenBytes, err := json.Marshal(struct {
		UUID, Root string
		Options    BatchTransformOptions
		SavedKeep  []string
		Tracks     []transformEvidence
	}{uuid, root, tokenOpts, savedKeep, evidence})
	if err != nil {
		return nil, nil, err
	}
	plan.UndoCoverage = plan.undoCoverage()
	sum := sha256.Sum256(tokenBytes)
	plan.PlanToken = hex.EncodeToString(sum[:])
	return plan, nextKeep, nil
}

// PreviewBatchTransform computes a read-only multi-pass review plan.
func PreviewBatchTransform(ctx context.Context, d *sql.DB, libDir string, opts BatchTransformOptions) (*MetadataTransformPlan, error) {
	if d == nil {
		return nil, fmt.Errorf("database cannot be nil")
	}
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	var explicitIDs []int64
	var root string
	var err error
	if len(opts.Identifiers) > 0 {
		explicitIDs, root, err = resolveTransformIdentifiers(ctx, d, opts.Identifiers)
	} else {
		root, err = identity.LibraryPath(ctx, d)
	}
	if err != nil {
		return nil, err
	}
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	plan, _, err := planBatchTransform(ctx, tx, libDir, root, opts, explicitIDs)
	return plan, err
}

// CheckBatchTransform validates the plan token before Desktop checks, snapshots, and history enrollment.
func CheckBatchTransform(ctx context.Context, d *sql.DB, libDir string, opts BatchTransformOptions) (*MetadataTransformPlan, error) {
	plan, err := PreviewBatchTransform(ctx, d, libDir, opts)
	if err != nil {
		return nil, err
	}
	return plan, checkTransformPlan(plan, opts.PlanToken)
}

// ApplyBatchTransform rechecks the exact plan inside a transaction and commits track edits and keep-as-written updates together.
func ApplyBatchTransform(ctx context.Context, d *sql.DB, libDir string, opts BatchTransformOptions) (*MetadataTransformResult, error) {
	if d == nil {
		return nil, fmt.Errorf("database cannot be nil")
	}
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	var explicitIDs []int64
	var root string
	var err error
	if len(opts.Identifiers) > 0 {
		explicitIDs, root, err = resolveTransformIdentifiers(ctx, d, opts.Identifiers)
	} else {
		root, err = identity.LibraryPath(ctx, d)
	}
	if err != nil {
		return nil, err
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	plan, nextKeep, err := planBatchTransform(ctx, tx, libDir, root, opts, explicitIDs)
	if err != nil {
		return nil, err
	}
	if err := checkTransformPlan(plan, opts.PlanToken); err != nil {
		return nil, err
	}
	hasKeepChanges := len(plan.KeepAsWrittenAdd) > 0 || len(plan.KeepAsWrittenRemove) > 0
	if hasKeepChanges {
		if err := preserveKeepAsWritten(ctx, libDir); err != nil {
			return nil, err
		}
	}
	result := &MetadataTransformResult{
		TrackIDs:             []int64{},
		ChangedFields:        plan.ChangedFields,
		KeepAsWrittenAdded:   plan.KeepAsWrittenAdd,
		KeepAsWrittenRemoved: plan.KeepAsWrittenRemove,
	}
	touchedFields := make(map[string]bool)
	for _, tr := range plan.Tracks {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		update := metadataUpdate{ID: tr.TrackID}
		for _, change := range tr.Changes {
			if change.Excluded || change.ErrorCode != "" {
				continue
			}
			update.Columns = append(update.Columns, change.Field+" = ?")
			update.Values = append(update.Values, change.After)
			touchedFields[change.Field] = true
		}
		if len(update.Columns) == 0 {
			continue
		}
		if err := saveMetadata(ctx, tx, update); err != nil {
			return nil, err
		}
		result.TrackIDs = append(result.TrackIDs, tr.TrackID)
	}
	for _, field := range transformFields {
		if touchedFields[field] {
			result.Fields = append(result.Fields, field)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if hasKeepChanges {
		if err := writeKeepAsWritten(ctx, libDir, nextKeep); err != nil {
			return nil, err
		}
	}
	return result, nil
}
