package track

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
)

func TestBatchMetadataSuggestionStatesExclusionsAndClears(t *testing.T) {
	ctx := context.Background()
	lib := t.TempDir()
	d, err := db.Open(filepath.Join(lib, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if err := db.InitSchema(ctx, d); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO Track(id,title,artist,album) VALUES
		(1,'Artist - Song','Artist','Old Album'),
		(2,'Already Clean','Artist Two','Album Two'),
		(3,'Edited Title','Manual Artist Edit','Album Three')`); err != nil {
		t.Fatal(err)
	}

	edit := BatchMetadataEdit{
		DryRun: true,
		Tracks: []BatchTrackEdit{
			{
				Identifier: "1",
				Fields:     MetadataFields{Title: new("Song"), Album: new("")},
				Baseline:   &MetadataFields{Title: new("Artist - Song"), Artist: new("Artist")},
			},
			{
				Identifier: "2",
				Fields:     MetadataFields{Title: new("Already Clean")},
				Baseline:   &MetadataFields{Title: new("Artist Two - Already Clean"), Artist: new("Artist Two")},
			},
			{
				Identifier: "3",
				Fields:     MetadataFields{Title: new("Proposed Title")},
				Baseline:   &MetadataFields{Title: new("Edited Title"), Artist: new("Original Artist")},
			},
		},
		Exclude: []string{"3"},
	}

	plan, err := PreviewMetadataBatch(ctx, d, edit)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.CanApply || plan.ChangedTracks != 1 || plan.ChangedFields != 2 || plan.ClearedFields != 1 {
		t.Fatalf("unexpected plan counts: %+v", plan)
	}
	if plan.Tracks[0].SuggestionState != "pending" || plan.Tracks[0].Excluded {
		t.Fatalf("track 1 unexpected state: %+v", plan.Tracks[0])
	}
	if plan.Tracks[1].SuggestionState != "already_applied" {
		t.Fatalf("track 2 should be already_applied: %+v", plan.Tracks[1])
	}
	if plan.Tracks[2].SuggestionState != "edited_since" || !plan.Tracks[2].Excluded || len(plan.Tracks[2].EditedFields) != 1 || plan.Tracks[2].EditedFields[0].Field != "artist" || plan.Tracks[2].EditedFields[0].After != "Manual Artist Edit" {
		t.Fatalf("track 3 should be edited_since and excluded: %+v", plan.Tracks[2])
	}

	// Changing exclusions produces a different bound plan token.
	editAll := edit
	editAll.Exclude = nil
	planAll, err := PreviewMetadataBatch(ctx, d, editAll)
	if err != nil {
		t.Fatal(err)
	}
	if planAll.PlanToken == plan.PlanToken || planAll.ChangedTracks != 2 {
		t.Fatalf("expected distinct token and 2 changed tracks without exclusion: %+v vs %+v", planAll, plan)
	}

	// Applying with the excluded plan writes track 1 only and preserves track 3's manual edit.
	apply := edit
	apply.DryRun = false
	apply.PlanToken = plan.PlanToken
	result, err := EditMetadataBatch(ctx, d, apply)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.TrackIDs) != 1 || result.TrackIDs[0] != 1 {
		t.Fatalf("expected only track 1 written: %+v", result)
	}
	var t1Title, t3Title, t3Artist string
	if err := d.QueryRow("SELECT title FROM Track WHERE id=1").Scan(&t1Title); err != nil || t1Title != "Song" {
		t.Fatalf("track 1 title not updated: %q %v", t1Title, err)
	}
	if err := d.QueryRow("SELECT title, artist FROM Track WHERE id=3").Scan(&t3Title, &t3Artist); err != nil || t3Title != "Edited Title" || t3Artist != "Manual Artist Edit" {
		t.Fatalf("excluded track 3 was modified: %q %q %v", t3Title, t3Artist, err)
	}

	// Validation rejects blank exclude entries.
	bad := edit
	bad.Exclude = []string{"  "}
	if err := bad.Validate(); err == nil {
		t.Fatal("accepted blank exclude entry")
	}
}
