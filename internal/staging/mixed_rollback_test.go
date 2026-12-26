package staging

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/testaudio"
)

func TestImportMixedRollsBackWhenDestinationAppears(t *testing.T) {
	s, lib, database := setupMixedStagingLib(t)
	ctx := t.Context()
	var items []Item
	opts := MixedImportOptions{
		NewPlaylist: "Reviewed batch",
		Runner:      testaudio.Metadata(`{"format":{"duration":"180","format_name":"mp3"}}`),
	}
	for i, name := range []string{"first.mp3", "second.mp3"} {
		item, err := s.Create(ctx, Item{Kind: "track", Status: "ready", Owner: OwnerIntake})
		if err != nil {
			t.Fatal(err)
		}
		dir, err := s.Directory(ctx, item.ID)
		if err != nil {
			t.Fatal(err)
		}
		testaudio.Write(t, filepath.Join(dir, name))
		item.AudioPath = item.ID + "/" + name
		if err := s.Update(ctx, *item); err != nil {
			t.Fatal(err)
		}
		items = append(items, *item)
		opts.Items = append(opts.Items, ImportItemSpec{ID: item.ID, IntakeID: int64(i + 1)})
	}
	review, err := s.ReviewMixedImport(ctx, database, opts)
	if err != nil || review.Ready != 2 {
		t.Fatalf("review = %+v, %v", review, err)
	}

	first := filepath.Join(lib, filepath.FromSlash(importDestination(items[0])))
	second := filepath.Join(lib, filepath.FromSlash(importDestination(items[1])))
	const occupied = "concurrent destination"
	firstInstalled := false
	ctx = progress.WithReporter(ctx, func(event progress.Event) {
		if event.Phase == "intake.import" && event.Processed != nil && *event.Processed == 1 {
			if info, err := os.Stat(first); err != nil || !info.Mode().IsRegular() {
				t.Errorf("first file missing after a successful import: %v", err)
				return
			}
			firstInstalled = true
		}
	})
	aborts := 0
	result, err := s.ApplyMixedImport(ctx, database, opts, review.PlanToken, func(_ context.Context, ids []int64) error {
		if !slices.Equal(ids, []int64{1, 2}) {
			t.Fatalf("intake IDs = %v", ids)
		}
		if err := os.MkdirAll(filepath.Dir(second), 0755); err != nil {
			t.Fatal(err)
		}
		return os.WriteFile(second, []byte(occupied), 0600)
	}, func(finish context.Context) error {
		aborts++
		if !firstInstalled {
			t.Error("batch aborted without first installing the unoccupied destination")
		}
		if _, err := os.Stat(first); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the first installation survived until abort: %v", err)
		}
		return finish.Err()
	})
	if result != nil || !errors.Is(err, os.ErrExist) || aborts != 1 {
		t.Fatalf("apply = %+v, %v; aborts = %d", result, err, aborts)
	}
	if bytes, err := os.ReadFile(second); err != nil || string(bytes) != occupied {
		t.Fatalf("existing destination was changed: %q, %v", bytes, err)
	}
	for _, item := range items {
		if got, err := s.Inspect(ctx, item.ID); err != nil || got.AudioPath != item.AudioPath {
			t.Fatalf("staged item lost: %+v, %v", got, err)
		}
	}
	if tracks, err := db.GetAllTracks(ctx, database); err != nil || len(tracks) != 0 {
		t.Fatalf("tracks survived rollback: %+v, %v", tracks, err)
	}
	if playlists, err := db.GetAllPlaylists(ctx, database); err != nil || len(playlists) != 0 {
		t.Fatalf("playlist survived rollback: %+v, %v", playlists, err)
	}
}

func TestImportMixedReviewRejectsBadSelections(t *testing.T) {
	s, _, database := setupMixedStagingLib(t)
	ctx := t.Context()
	track, err := s.Create(ctx, Item{Kind: "track", Status: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	mix, err := s.Create(ctx, Item{Kind: "mix", Status: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreatePlaylist(ctx, database, "Occupied", 0, false); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		spec ImportItemSpec
	}{
		{"unknown decision", ImportItemSpec{ID: track.ID, Decision: "replace"}},
		{"invalid ID", ImportItemSpec{ID: "invalid"}},
		{"mix instead of track", ImportItemSpec{ID: mix.ID}},
		{"conflicting destinations", ImportItemSpec{ID: track.ID, ToPlaylist: "1", NewPlaylist: "New"}},
		{"invalid playlist selector", ImportItemSpec{ID: track.ID, ToPlaylist: "title"}},
		{"unknown playlist", ImportItemSpec{ID: track.ID, ToPlaylist: "999"}},
		{"occupied playlist name", ImportItemSpec{ID: track.ID, NewPlaylist: "Occupied"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			review, err := s.ReviewMixedImport(t.Context(), database, MixedImportOptions{Items: []ImportItemSpec{tc.spec}})
			if review != nil || err == nil {
				t.Fatalf("review = %+v, %v", review, err)
			}
			if tc.spec.NewPlaylist == "Occupied" && progress.ErrorCode(err) != "intake_playlist_exists" {
				t.Fatalf("existing name returned wrong error: %v", err)
			}
		})
	}

	opts := MixedImportOptions{Items: []ImportItemSpec{{ID: track.ID}}}
	review, err := s.ReviewMixedImport(ctx, database, opts)
	if err != nil || review.Ready != 0 || review.Skipped != 1 {
		t.Fatalf("pending track review = %+v, %v", review, err)
	}
	if result, err := s.ApplyMixedImport(ctx, database, opts, review.PlanToken, nil, nil); result != nil || progress.ErrorCode(err) != "staging_item_not_ready" {
		t.Fatalf("pending track was accepted: %+v, %v", result, err)
	}
}

func TestImportMixedReviewFailsBeforeMutationOnStorageErrors(t *testing.T) {
	s, lib, database := setupMixedStagingLib(t)
	ctx := t.Context()
	item, err := s.Create(ctx, Item{Kind: "track", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := s.Directory(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	testaudio.Write(t, filepath.Join(dir, "track.mp3"))
	item.AudioPath = item.ID + "/track.mp3"
	if err := s.Update(ctx, *item); err != nil {
		t.Fatal(err)
	}
	opts := MixedImportOptions{
		Items:  []ImportItemSpec{{ID: item.ID}},
		Runner: testaudio.Metadata(`{"format":{"duration":"180","format_name":"mp3"}}`),
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if review, err := s.ReviewMixedImport(canceled, database, opts); review != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled review = %+v, %v", review, err)
	}
	if result, err := s.ApplyMixedImport(canceled, database, opts, "ignored", nil, nil); result != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled apply = %+v, %v", result, err)
	}
	review, err := s.ReviewMixedImport(ctx, database, opts)
	if err != nil || review.Ready != 1 {
		t.Fatalf("review = %+v, %v", review, err)
	}
	dest := filepath.Join(lib, filepath.FromSlash(importDestination(*item)))
	if err := os.MkdirAll(dest, 0755); err != nil {
		t.Fatal(err)
	}
	if result, err := s.ApplyMixedImport(ctx, database, opts, review.PlanToken, nil, nil); result != nil || err == nil {
		t.Fatalf("apply over a directory = %+v, %v", result, err)
	}
	if info, err := os.Stat(dest); err != nil || !info.IsDir() {
		t.Fatalf("apply changed the destination directory: %v, %v", info, err)
	}
	if err := os.Remove(dest); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ExecContext(ctx, `CREATE TRIGGER reject_playlist BEFORE INSERT ON Playlist BEGIN SELECT RAISE(ABORT, 'playlist creation refused'); END`); err != nil {
		t.Fatal(err)
	}
	opts.NewPlaylist = "Reviewed playlist"
	playlistReview, err := s.ReviewMixedImport(ctx, database, opts)
	if err != nil || playlistReview.Ready != 1 {
		t.Fatalf("playlist review = %+v, %v", playlistReview, err)
	}
	if result, err := s.ApplyMixedImport(ctx, database, opts, playlistReview.PlanToken, nil, nil); result != nil || err == nil {
		t.Fatalf("apply with rejected playlist creation = %+v, %v", result, err)
	}
	if _, err := os.Stat(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused playlist creation installed audio: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	opts.NewPlaylist = "Requires collection"
	if review, err := s.ReviewMixedImport(ctx, database, opts); review != nil || err == nil {
		t.Fatalf("review with closed collection = %+v, %v", review, err)
	}

	missing := New(t.TempDir())
	if review, err := missing.ReviewMixedImport(ctx, database, opts); review != nil || err == nil {
		t.Fatalf("review without a collection = %+v, %v", review, err)
	}
}
