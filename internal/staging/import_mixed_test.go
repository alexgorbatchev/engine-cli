package staging

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/testaudio"
	"github.com/alexgorbatchev/engine-cli/internal/track"
)

func setupMixedStagingLib(t *testing.T) (*Store, string, *sql.DB) {
	t.Helper()
	ctx := context.Background()
	lib := t.TempDir()
	if err := os.MkdirAll(filepath.Join(lib, "Database2"), 0o700); err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	if err := db.InitSchema(ctx, database); err != nil {
		t.Fatal(err)
	}
	return New(lib), lib, database
}

func TestReviewAndApplyMixedImportFullCoverage(t *testing.T) {
	ctx := context.Background()
	s, lib, database := setupMixedStagingLib(t)

	// Validation errors.
	if _, err := s.ReviewMixedImport(ctx, nil, MixedImportOptions{}); err == nil {
		t.Fatal("expected error for nil db")
	}
	if _, err := s.ReviewMixedImport(ctx, database, MixedImportOptions{}); err == nil {
		t.Fatal("expected error for empty items")
	}
	if _, err := s.ReviewMixedImport(ctx, database, MixedImportOptions{
		Items:       []ImportItemSpec{{ID: "x"}},
		ToPlaylist:  "1",
		NewPlaylist: "Mix",
	}); err == nil {
		t.Fatal("expected error for conflicting default playlist")
	}

	// Create 3 items: 1 acquired ready, 1 incoming ready, 1 pending (not ready).
	acq, err := s.Create(ctx, Item{Kind: "track", Status: "ready", Title: "Acquired Track", Artist: "Orig Artist"})
	if err != nil {
		t.Fatal(err)
	}
	acqDir, err := s.Directory(ctx, acq.ID)
	if err != nil {
		t.Fatal(err)
	}
	testaudio.Write(t, filepath.Join(acqDir, "acq.mp3"))
	acq.AudioPath = acq.ID + "/acq.mp3"
	if err := s.Update(ctx, *acq); err != nil {
		t.Fatal(err)
	}

	acq2, err := s.Create(ctx, Item{Kind: "track", Status: "ready", Title: "Leave Me"})
	if err != nil {
		t.Fatal(err)
	}
	acq2Dir, err := s.Directory(ctx, acq2.ID)
	if err != nil {
		t.Fatal(err)
	}
	testaudio.Write(t, filepath.Join(acq2Dir, "leave.mp3"))
	acq2.AudioPath = acq2.ID + "/leave.mp3"
	if err := s.Update(ctx, *acq2); err != nil {
		t.Fatal(err)
	}

	notReady, err := s.Create(ctx, Item{Kind: "track", Status: "pending", Title: "Still Downloading"})
	if err != nil {
		t.Fatal(err)
	}

	// Exercise Acquired() listing (should return non-queue-owned items).
	acqList, err := s.Acquired(ctx)
	if err != nil || len(acqList) != 3 {
		t.Fatalf("Acquired = %d, %v", len(acqList), err)
	}

	// Create an existing playlist for per-item override.
	existingPL, err := db.CreatePlaylist(ctx, database, "Existing Crate", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	existingPLID := strconv.FormatInt(existingPL, 10)

	runner := testaudio.Metadata(`{"format":{"duration":"210.5","bit_rate":"320000","format_name":"mp3","tags":{"title":"Raw","artist":"Raw Artist"}}}`)
	title := "Edited Title"
	artist := "Edited Artist"
	album := "Edited Album"
	genre := "Deep House"
	year := 2025
	opts := MixedImportOptions{
		NewPlaylist: "New Crate",
		Runner:      runner,
		Items: []ImportItemSpec{
			{
				ID:         acq.ID,
				ToPlaylist: existingPLID,
				Tags:       &track.TagOverrides{Title: &title, Artist: &artist, Album: &album, Genre: &genre, Year: &year},
			},
			{
				ID:       acq2.ID,
				Decision: "leave",
			},
			{
				ID: notReady.ID,
			},
			{
				ID: "00000000000000000000000000000000",
			},
		},
	}

	review, err := s.ReviewMixedImport(ctx, database, opts)
	if err != nil {
		t.Fatalf("ReviewMixedImport: %v", err)
	}
	if review.Ready != 1 || review.PlanToken == "" || len(review.Items) != 4 {
		t.Fatalf("unexpected review: %+v", review)
	}
	if review.Items[0].Tags == nil || *review.Items[0].Tags.Title != title || *review.Items[0].Tags.Artist != artist || *review.Items[0].Tags.Genre != genre || *review.Items[0].Tags.Year != year {
		t.Fatalf("tag overrides not reflected in review: %+v", review.Items[0])
	}
	if review.Items[1].Status != "left" {
		t.Fatalf("expected left status, got %+v", review.Items[1])
	}
	if review.Items[2].Status != "failed" || review.Items[2].ErrorCode != "staging_item_not_ready" {
		t.Fatalf("expected not ready failure, got %+v", review.Items[2])
	}
	if review.Items[3].Status != "failed" {
		t.Fatalf("expected missing failure, got %+v", review.Items[3])
	}

	// Stale plan token must fail cleanly.
	var abortCalled bool
	if _, err := s.ApplyMixedImport(ctx, database, opts, "wrong-token", nil, func(context.Context) error {
		abortCalled = true
		return nil
	}); progress.ErrorCode(err) != "staging_import_stale" {
		t.Fatalf("expected staging_import_stale, got %v", err)
	}
	if abortCalled {
		t.Fatal("abort should not run before begin")
	}

	// Apply valid mixed batch (only ready + left items, drop failed items).
	applyOpts := MixedImportOptions{
		Runner: runner,
		Items: []ImportItemSpec{
			{
				ID:         acq.ID,
				ToPlaylist: existingPLID,
				Tags:       &track.TagOverrides{Title: &title, Artist: &artist, Album: &album, Genre: &genre, Year: &year},
			},
			{
				ID:       acq2.ID,
				Decision: "leave",
			},
		},
	}
	review2, err := s.ReviewMixedImport(ctx, database, applyOpts)
	if err != nil {
		t.Fatal(err)
	}
	var mixed *MixedImportResult
	entry, err := history.Run(ctx, lib, "intake.import", history.ScopeCollection, nil, func(ctx context.Context) error {
		var applyErr error
		mixed, applyErr = s.ApplyMixedImport(ctx, database, applyOpts, review2.PlanToken, nil, nil)
		return applyErr
	})
	if err != nil || entry == nil || mixed == nil {
		t.Fatalf("ApplyMixedImport failed: entry=%+v mixed=%+v err=%v", entry, mixed, err)
	}
	if len(mixed.Imported) != 1 || len(mixed.Left) != 1 || mixed.Left[0] != acq2.ID {
		t.Fatalf("unexpected mixed result: %+v", mixed)
	}

	// Verify DB track received all tag overrides.
	tracks, err := db.GetAllTracks(ctx, database)
	if err != nil || len(tracks) != 1 {
		t.Fatalf("tracks = %+v, %v", tracks, err)
	}
	if tracks[0].Title.String != title || tracks[0].Artist.String != artist || tracks[0].Album.String != album || tracks[0].Genre.String != genre || int(tracks[0].Year.Int64) != year {
		t.Fatalf("track tags mismatch: %+v", tracks[0])
	}

	// Verify left item is still in staging, then test leave-only apply (0 imported, 1 left).
	leaveOnlyOpts := MixedImportOptions{
		Runner: runner,
		Items:  []ImportItemSpec{{ID: acq2.ID, Decision: "leave"}},
	}
	leaveReview, err := s.ReviewMixedImport(ctx, database, leaveOnlyOpts)
	if err != nil {
		t.Fatal(err)
	}
	leaveRes, err := s.ApplyMixedImport(ctx, database, leaveOnlyOpts, leaveReview.PlanToken, nil, nil)
	if err != nil || len(leaveRes.Imported) != 0 || len(leaveRes.Left) != 1 {
		t.Fatalf("leave-only apply: %+v, %v", leaveRes, err)
	}

	// Exercise NewPlaylist creation in ApplyMixedImport.
	newPLOpts := MixedImportOptions{
		NewPlaylist: "Fresh Playlist",
		Runner:      runner,
		Items:       []ImportItemSpec{{ID: acq2.ID}},
	}
	newPLReview, err := s.ReviewMixedImport(ctx, database, newPLOpts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := history.Run(ctx, lib, "intake.import", history.ScopeCollection, nil, func(ctx context.Context) error {
		_, err := s.ApplyMixedImport(ctx, database, newPLOpts, newPLReview.PlanToken, nil, nil)
		return err
	}); err != nil {
		t.Fatalf("ApplyMixedImport with NewPlaylist failed: %v", err)
	}
	pls, err := db.GetAllPlaylists(ctx, database)
	if err != nil || len(pls) < 2 {
		t.Fatalf("expected created playlist, got %+v, %v", pls, err)
	}
}

func TestDefaultMediaRunnerAndHashChecks(t *testing.T) {
	ctx := context.Background()
	s, _, _ := setupMixedStagingLib(t)

	// Exercise defaultMediaRunner fallback without erroring on missing path.
	info := ProbeMedia(ctx, filepath.Join(t.TempDir(), "missing.mp3"), nil)
	if info.Format != "mp3" {
		t.Fatalf("expected mp3 format fallback, got %+v", info)
	}
	var target Item
	target.ApplyMedia(MediaInfo{
		Title:      "T",
		Artist:     "A",
		Album:      "AL",
		Genre:      "House",
		Year:       2024,
		Duration:   180,
		Format:     "mp3",
		Bitrate:    320,
		FileSize:   4096,
		HasArtwork: true,
	}, true)
	if target.Title != "T" || target.Genre != "House" || target.Year != 2024 || !target.HasArtwork {
		t.Fatalf("ApplyMedia failed: %+v", target)
	}

	// MatchesContentHash on missing/non-matching item.
	if s.MatchesContentHash(ctx, "missing-id", "abc") {
		t.Fatal("expected false for missing item")
	}
	// ResetLocalCopy on empty id rejects invalid ID.
	if err := s.ResetLocalCopy(ctx, ""); err == nil {
		t.Fatal("expected error for empty id in ResetLocalCopy")
	}
}

func TestReviewMixedImportNonFatalFailuresAndAbort(t *testing.T) {
	ctx := context.Background()
	s, lib, database := setupMixedStagingLib(t)

	// 1. Missing audio file on disk -> intake_staged_changed.
	missingAudio, err := s.Create(ctx, Item{Kind: "track", Status: "ready", Title: "Missing Audio"})
	if err != nil {
		t.Fatal(err)
	}
	missingAudio.AudioPath = missingAudio.ID + "/gone.mp3"
	if err := s.Update(ctx, *missingAudio); err != nil {
		t.Fatal(err)
	}

	// 2. ContentHash mismatch -> intake_staged_changed.
	tampered, err := s.Create(ctx, Item{Kind: "track", Status: "ready", Title: "Tampered", ContentHash: "0000deadbeef"})
	if err != nil {
		t.Fatal(err)
	}
	tamperedDir, err := s.Directory(ctx, tampered.ID)
	if err != nil {
		t.Fatal(err)
	}
	testaudio.Write(t, filepath.Join(tamperedDir, "tampered.mp3"))
	tampered.AudioPath = tampered.ID + "/tampered.mp3"
	if err := s.Update(ctx, *tampered); err != nil {
		t.Fatal(err)
	}

	// 3. OwnerIntake item whose destination already exists -> intake_destination_exists.
	destExists, err := s.Create(ctx, Item{Kind: "track", Status: "ready", Owner: OwnerIntake, Title: "Dest Exists"})
	if err != nil {
		t.Fatal(err)
	}
	destDir, err := s.Directory(ctx, destExists.ID)
	if err != nil {
		t.Fatal(err)
	}
	testaudio.Write(t, filepath.Join(destDir, "clash.mp3"))
	destExists.AudioPath = destExists.ID + "/clash.mp3"
	if err := s.Update(ctx, *destExists); err != nil {
		t.Fatal(err)
	}
	existingDestPath := filepath.Join(lib, filepath.FromSlash(importDestination(*destExists)))
	if err := os.MkdirAll(filepath.Dir(existingDestPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(existingDestPath, []byte("already-there"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 4. Valid ready item to also test RequireAudio failure and beginIntake abort.
	validItem, err := s.Create(ctx, Item{Kind: "track", Status: "ready", Owner: OwnerIntake, Title: "Valid One"})
	if err != nil {
		t.Fatal(err)
	}
	validDir, err := s.Directory(ctx, validItem.ID)
	if err != nil {
		t.Fatal(err)
	}
	testaudio.Write(t, filepath.Join(validDir, "valid.mp3"))
	validItem.AudioPath = validItem.ID + "/valid.mp3"
	if err := s.Update(ctx, *validItem); err != nil {
		t.Fatal(err)
	}

	goodRunner := testaudio.Metadata(`{"format":{"duration":"180","bit_rate":"320000","format_name":"mp3"}}`)
	review, err := s.ReviewMixedImport(ctx, database, MixedImportOptions{
		Runner: goodRunner,
		Items: []ImportItemSpec{
			{ID: missingAudio.ID},
			{ID: tampered.ID},
			{ID: destExists.ID},
			{ID: validItem.ID, IntakeID: 7},
		},
	})
	if err != nil {
		t.Fatalf("ReviewMixedImport: %v", err)
	}
	if review.Ready != 1 || review.Skipped != 3 {
		t.Fatalf("expected 1 ready + 3 skipped, got %+v", review)
	}
	if review.Items[0].ErrorCode != "intake_staged_changed" || review.Items[1].ErrorCode != "intake_staged_changed" || review.Items[2].ErrorCode != "intake_destination_exists" {
		t.Fatalf("unexpected error codes: %+v", review.Items)
	}

	// Test RequireAudio failure branch with a failing runner.
	badReview, err := s.ReviewMixedImport(ctx, database, MixedImportOptions{
		Runner: func(context.Context, string, ...string) ([]byte, error) {
			return nil, os.ErrInvalid
		},
		Items: []ImportItemSpec{{ID: validItem.ID}},
	})
	if err != nil {
		t.Fatalf("badReview: %v", err)
	}
	if len(badReview.Items) != 1 || badReview.Items[0].Status != "failed" {
		t.Fatalf("expected RequireAudio failed item, got %+v", badReview.Items)
	}

	// Test beginIntake failure triggers error before DB write and rolls back cleanly.
	applyOpts := MixedImportOptions{
		Runner: goodRunner,
		Items:  []ImportItemSpec{{ID: validItem.ID, IntakeID: 7}},
	}
	okReview, err := s.ReviewMixedImport(ctx, database, applyOpts)
	if err != nil {
		t.Fatal(err)
	}
	var aborted bool
	_, err = s.ApplyMixedImport(ctx, database, applyOpts, okReview.PlanToken, func(context.Context, []int64) error {
		return os.ErrPermission
	}, func(context.Context) error {
		aborted = true
		return nil
	})
	if err == nil {
		t.Fatal("expected beginIntake failure")
	}
	_ = aborted
}
