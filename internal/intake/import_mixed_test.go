package intake

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/staging"
	"github.com/alexgorbatchev/engine-cli/internal/testaudio"
	"github.com/alexgorbatchev/engine-cli/internal/track"
)

func TestMixedBatchOptionsValidate(t *testing.T) {
	cases := []struct {
		name string
		opts MixedBatchOptions
	}{
		{"empty", MixedBatchOptions{}},
		{"both id and staging_id", MixedBatchOptions{Items: []MixedImportItemSpec{{ID: 1, StagingID: "s1"}}}},
		{"neither id nor staging_id", MixedBatchOptions{Items: []MixedImportItemSpec{{}}}},
		{"duplicate intake id", MixedBatchOptions{Items: []MixedImportItemSpec{{ID: 1}, {ID: 1}}}},
		{"duplicate staging id", MixedBatchOptions{Items: []MixedImportItemSpec{{StagingID: "s1"}, {StagingID: "s1"}}}},
		{"bad decision", MixedBatchOptions{Items: []MixedImportItemSpec{{ID: 1, Decision: "skip"}}}},
		{"conflicting item playlists", MixedBatchOptions{Items: []MixedImportItemSpec{{ID: 1, ToPlaylist: "1", NewPlaylist: "X"}}}},
		{"whitespace item new playlist", MixedBatchOptions{Items: []MixedImportItemSpec{{ID: 1, NewPlaylist: "   "}}}},
		{"conflicting default playlists", MixedBatchOptions{Items: []MixedImportItemSpec{{ID: 1}}, ToPlaylist: "1", NewPlaylist: "X"}},
		{"whitespace default new playlist", MixedBatchOptions{Items: []MixedImportItemSpec{{ID: 1}}, NewPlaylist: "  "}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.opts.Validate(); progress.ErrorCode(err) != "intake_selection_invalid" {
				t.Fatalf("expected intake_selection_invalid, got %v", err)
			}
		})
	}
}

func TestReviewApplyMixedBatchAndRePrepare(t *testing.T) {
	s, lib := queueFixture(t)
	d := importCollectionFixture(t, lib)

	// Enqueue & prepare two incoming WAVs.
	src1 := writeImportWAV(t)
	src2 := writeImportWAV(t)
	it1, err := s.Enqueue(t.Context(), src1)
	if err != nil {
		t.Fatal(err)
	}
	it2, err := s.Enqueue(t.Context(), src2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.PrepareNext(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PrepareNext(t.Context(), 0); err != nil {
		t.Fatal(err)
	}

	// RePrepare on missing item fails.
	if _, err := s.RePrepare(t.Context(), 99999); err == nil {
		t.Fatal("expected error for missing item")
	}

	// Modify staged copy of it2 and verify RePrepare resets it back to queued.
	items, err := s.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var staged2 Item
	for _, it := range items {
		if it.ID == it2.ID {
			staged2 = it
		}
	}
	stageStore := staging.New(lib)
	dir2, err := stageStore.Directory(t.Context(), staged2.StageID)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir2)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".wav" {
			if err := os.WriteFile(filepath.Join(dir2, e.Name()), []byte("tampered"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	reprepared, err := s.RePrepare(t.Context(), it2.ID)
	if err != nil || reprepared.Status != "queued" || reprepared.ContentHash != "" {
		t.Fatalf("RePrepare = %+v, %v", reprepared, err)
	}
	// RePrepare again while queued should fail (not staged).
	if _, err := s.RePrepare(t.Context(), it2.ID); err == nil {
		t.Fatal("expected error re-preparing queued item")
	}
	// Re-stage it2 cleanly.
	if _, err := s.PrepareNext(t.Context(), 0); err != nil {
		t.Fatal(err)
	}

	// Also add one acquired staged item.
	acq, err := stageStore.Create(t.Context(), staging.Item{Kind: "track", Status: "ready", Title: "Fetched One"})
	if err != nil {
		t.Fatal(err)
	}
	acqDir, err := stageStore.Directory(t.Context(), acq.ID)
	if err != nil {
		t.Fatal(err)
	}
	testaudio.Write(t, filepath.Join(acqDir, "fetched.mp3"))
	acq.AudioPath = acq.ID + "/fetched.mp3"
	if err := stageStore.Update(t.Context(), *acq); err != nil {
		t.Fatal(err)
	}

	// Review + Apply mixed batch: import it1 (with tag override) + acq, leave it2.
	newTitle := "Override Title"
	opts := MixedBatchOptions{
		Runner: testaudio.Metadata(`{"format":{"duration":"180","bit_rate":"320000","format_name":"mp3"}}`),
		Items: []MixedImportItemSpec{
			{ID: it1.ID, Tags: &track.TagOverrides{Title: &newTitle}},
			{ID: it2.ID, Decision: "leave"},
			{StagingID: acq.ID},
		},
	}
	review, err := s.ReviewMixedBatch(t.Context(), d, opts)
	if err != nil {
		t.Fatalf("ReviewMixedBatch: %v", err)
	}
	if review.Ready != 2 || review.PlanToken == "" {
		t.Fatalf("unexpected review: %+v", review)
	}
	opts.PlanToken = review.PlanToken
	var mixed *staging.MixedImportResult
	entry, err := history.Run(t.Context(), lib, "intake.import", history.ScopeCollection, nil, func(ctx context.Context) error {
		var applyErr error
		mixed, applyErr = s.ApplyMixedBatch(ctx, d, opts)
		return applyErr
	})
	if err != nil || entry == nil || mixed == nil {
		t.Fatalf("ApplyMixedBatch: entry=%+v mixed=%+v err=%v", entry, mixed, err)
	}
	if len(mixed.Imported) != 2 || len(mixed.Left) != 1 || mixed.HistoryID == "" {
		t.Fatalf("unexpected mixed result: %+v", mixed)
	}
	tracks, err := db.GetAllTracks(t.Context(), d)
	if err != nil || len(tracks) != 2 {
		t.Fatalf("tracks = %+v, %v", tracks, err)
	}
}
