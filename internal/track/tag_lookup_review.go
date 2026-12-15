package track

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/identity"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

// LookupTagFields are the collection fields a lookup can propose.
type LookupTagFields struct {
	Album *string `json:"album,omitempty"`
	Genre *string `json:"genre,omitempty"`
	Year  *int64  `json:"year,omitempty"`
}

func (f LookupTagFields) fields() MetadataFields {
	return MetadataFields{Album: f.Album, Genre: f.Genre, Year: f.Year}
}

type LookupTagPick struct {
	TrackID int64 `json:"track_id"`
	LookupTagFields
}

type LookupTagReview struct {
	Picks           []LookupTagPick `json:"picks"`
	ReplaceExisting bool            `json:"replace_existing"`
	DryRun          bool            `json:"dry_run"`
	PlanToken       string          `json:"plan_token"`
}

func (r LookupTagReview) Validate() error {
	if len(r.Picks) == 0 || len(r.Picks) > MaxMetadataBatch {
		return fmt.Errorf("choose between 1 and %d tracks", MaxMetadataBatch)
	}
	if r.DryRun == (r.PlanToken != "") {
		return fmt.Errorf("preview without a plan token, then apply with it")
	}
	seen := make(map[int64]bool, len(r.Picks))
	for _, pick := range r.Picks {
		if pick.TrackID <= 0 || seen[pick.TrackID] {
			return fmt.Errorf("choose each track once using a positive track ID")
		}
		seen[pick.TrackID] = true
		fields := pick.fields()
		if err := fields.validate(); err != nil {
			return err
		}
		edits := fields.edits()
		if len(edits) == 0 {
			return fmt.Errorf("choose at least one proposed tag per track")
		}
		for _, edit := range edits {
			if edit.After == nil || (edit.Field != "year" && strings.TrimSpace(edit.After.(string)) == "") {
				return fmt.Errorf("looked-up tags must be nonempty")
			}
		}
	}
	return nil
}

// ReviewLookupTags runs the same plan before mutation and again inside its transaction.
func ReviewLookupTags(ctx context.Context, d *sql.DB, review LookupTagReview) (*BatchEditPlan, error) {
	if err := review.Validate(); err != nil {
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
	plan, err := review.plan(ctx, tx, root)
	if err != nil || review.DryRun {
		return plan, err
	}
	return plan, checkBatchPlan(plan, review.PlanToken)
}

func (r LookupTagReview) plan(ctx context.Context, tx *sql.Tx, root string) (*BatchEditPlan, error) {
	var uuid string
	if err := tx.QueryRowContext(ctx, "SELECT uuid FROM Information WHERE id=1").Scan(&uuid); err != nil {
		return nil, err
	}
	plan := &BatchEditPlan{Tracks: []TrackEdit{}, Unresolved: []UnresolvedTrack{}, SelectedTracks: len(r.Picks)}
	evidence := make([]batchEvidence, 0, len(r.Picks))
	for _, pick := range r.Picks {
		edits := pick.fields().edits()
		row, title, err := readBatchTrack(ctx, tx, pick.TrackID, edits)
		if errors.Is(err, sql.ErrNoRows) {
			plan.Unresolved = append(plan.Unresolved, UnresolvedTrack{Identifier: fmt.Sprint(pick.TrackID), ErrorCode: "not_found"})
			continue
		}
		if err != nil {
			return nil, err
		}
		evidence = append(evidence, row)
		track := TrackEdit{TrackID: pick.TrackID, Title: title, Changes: []FieldChange{}}
		for i, edit := range edits {
			before := row.Before[i]
			text, isText := before.(string)
			filled := before != nil && (!isText || strings.TrimSpace(text) != "")
			if before == edit.After || (filled && !r.ReplaceExisting) {
				continue
			}
			track.Changes = append(track.Changes, FieldChange{Field: edit.Field, Before: before, After: edit.After})
		}
		if len(track.Changes) > 0 {
			plan.ChangedTracks++
			plan.ChangedFields += len(track.Changes)
		}
		plan.Tracks = append(plan.Tracks, track)
	}
	plan.CanApply = len(plan.Unresolved) == 0 && plan.ChangedFields > 0
	plan.UndoCoverage = undocoverage.Of(undocoverage.RestoresValues(plan.ChangedTracks, undocoverage.UnitTrack))
	encoded, err := json.Marshal(struct {
		Operation, UUID, Root string
		Picks                 []LookupTagPick
		ReplaceExisting       bool
		Evidence              []batchEvidence
	}{"track.metadata.lookup-apply", uuid, root, r.Picks, r.ReplaceExisting, evidence})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(encoded)
	plan.PlanToken = hex.EncodeToString(sum[:])
	return plan, nil
}

// ApplyLookupTags writes only fields that still match the reviewed plan.
func ApplyLookupTags(ctx context.Context, d *sql.DB, review LookupTagReview) (*BatchEditResult, error) {
	if err := review.Validate(); err != nil {
		return nil, err
	}
	if review.DryRun {
		return nil, fmt.Errorf("preview metadata lookup before applying")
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
	plan, err := review.plan(ctx, tx, root)
	if err != nil {
		return nil, err
	}
	if err := checkBatchPlan(plan, review.PlanToken); err != nil {
		return nil, err
	}
	picks := make(map[int64][]fieldEdit, len(review.Picks))
	for _, pick := range review.Picks {
		picks[pick.TrackID] = pick.fields().edits()
	}
	result, err := applyMetadataRows(ctx, tx, plan, func(id int64) []fieldEdit { return picks[id] })
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}
