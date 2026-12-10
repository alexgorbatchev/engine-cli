package api

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/intake"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/staging"
	"github.com/alexgorbatchev/engine-cli/internal/track"
)

func TestAPIIntakeEnrichedViewAndRePrepare(t *testing.T) {
	s, lib := testAPI(t)
	s.intake.quiet = 0
	// Install a fake ffprobe that returns embedded tags, duration, bitrate, and attached artwork.
	s.config.ToolRunner = func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name == "ffprobe" {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "-show_frames") {
				return []byte(`{"streams":[{"codec_type":"audio"}],"frames":[{"media_type":"audio"}]}`), nil
			}
			return []byte(`{
				"format": {
					"duration": "345.0",
					"bit_rate": "320000",
					"tags": {"title": "Drift Lantern", "artist": "Fenwick Rao", "album": "Promos", "genre": "House", "date": "2026"}
				},
				"streams": [
					{"codec_type": "audio", "codec_name": "mp3"},
					{"codec_type": "video", "disposition": {"attached_pic": 1}}
				]
			}`), nil
		}
		return nil, nil
	}
	src := intakeAPISource(t)
	runAPIJob(t, s, "intake.enqueue", string(mustJSON(t, intakePaths{Paths: []string{src}})))
	service, err := s.intake.open(lib, false)
	if err != nil {
		t.Fatal(err)
	}
	view := readAPIIntake(t, s)
	if len(view.Items) != 1 {
		t.Fatalf("expected 1 intake item, got %+v", view.Items)
	}
	id := view.Items[0].ID
	waitIntakeItem(t, service, id, "staged")

	// Seed a matching collection track so metadata match is reported automatically.
	if _, err := s.database(t.Context(), func(d *sql.DB) (any, error) {
		return d.ExecContext(t.Context(), `INSERT INTO Track(id,title,artist,album,length,bitrate,fileType,path) VALUES(99,'Drift Lantern','Fenwick Rao','Promos',345,320,'mp3','Music/drift.mp3')`)
	}); err != nil {
		t.Fatal(err)
	}

	enriched := readAPIIntake(t, s)
	got := enriched.Items[0]
	if got.Title != "Drift Lantern" || got.Artist != "Fenwick Rao" || got.Duration != 345 || got.Bitrate != 320 || !got.HasArtwork || got.ArrivedAt == "" {
		t.Fatalf("intake item not enriched: %+v", got)
	}
	if len(got.Matches) != 1 || got.Matches[0].TrackID != 99 || got.Matches[0].Kind != "metadata" {
		t.Fatalf("expected metadata match for track 99, got %+v", got.Matches)
	}
	if got.StagedChanged {
		t.Fatalf("unchanged staged item reported StagedChanged=true")
	}

	// Mutate staged copy bytes -> StagedChanged becomes true.
	store := staging.New(lib)
	stagedPath, err := store.Resolve(t.Context(), got.StageID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stagedPath, []byte("corrupted-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	mutated := readAPIIntake(t, s)
	if !mutated.Items[0].StagedChanged {
		t.Fatalf("expected StagedChanged=true after staged copy mutation")
	}

	// Re-prepare via intake.retry with reprepare=true restores a verified copy.
	if _, _, err := s.RunOperation(t.Context(), "intake.retry", mustJSON(t, intakeID{ID: id, RePrepare: true})); err != nil {
		t.Fatalf("reprepare failed: %v", err)
	}
	waitIntakeItem(t, service, id, "staged")
	reprepared := readAPIIntake(t, s)
	if reprepared.Items[0].StagedChanged {
		t.Fatalf("expected StagedChanged=false after re-prepare")
	}

	// Batch cancel and batch retry via ids[].
	if _, _, err := s.RunOperation(t.Context(), "intake.cancel", mustJSON(t, intakeID{IDs: []int64{id}})); err != nil {
		t.Fatalf("batch cancel failed: %v", err)
	}
	if readAPIIntake(t, s).Items[0].Status != "cancelled" {
		t.Fatalf("expected cancelled after batch cancel")
	}
	if _, _, err := s.RunOperation(t.Context(), "intake.retry", mustJSON(t, intakeID{IDs: []int64{id}})); err != nil {
		t.Fatalf("batch retry failed: %v", err)
	}
	if readAPIIntake(t, s).Items[0].Status != "staged" {
		t.Fatalf("expected staged after batch retry")
	}
}

func TestAPIMixedBatchReviewOverridesLeaveAndUndo(t *testing.T) {
	s, lib := testAPI(t)
	s.intake.quiet = 0
	s.config.ToolRunner = func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name == "ffprobe" {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "-show_frames") {
				return []byte(`{"streams":[{"codec_type":"audio"}],"frames":[{"media_type":"audio"}]}`), nil
			}
			return []byte(`{"format":{"duration":"240.0","bit_rate":"320000","tags":{"title":"RAW TITLE","artist":"RAW ARTIST"}},"streams":[{"codec_type":"audio","codec_name":"mp3"}]}`), nil
		}
		return nil, nil
	}
	// Enqueue 2 incoming files.
	runAPIJob(t, s, "intake.enqueue", string(mustJSON(t, intakePaths{Paths: []string{intakeAPISource(t), intakeAPISource(t)}})))
	service, err := s.intake.open(lib, false)
	if err != nil {
		t.Fatal(err)
	}
	view := readAPIIntake(t, s)
	in1, in2 := view.Items[0].ID, view.Items[1].ID
	waitIntakeItem(t, service, in1, "staged")
	waitIntakeItem(t, service, in2, "staged")

	// Also create 1 ready acquired staged track.
	store := staging.New(lib)
	acq, err := store.Create(t.Context(), staging.Item{Kind: "track", Title: "Acquired Song", Artist: "Tebra", Status: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	acqDir, err := store.Directory(t.Context(), acq.ID)
	if err != nil {
		t.Fatal(err)
	}
	acqAudio := filepath.Join(acqDir, "tebra.mp3")
	if err := os.WriteFile(acqAudio, []byte("acquired-audio-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	acq.AudioPath, err = store.Relative(acqAudio)
	if err != nil {
		t.Fatal(err)
	}
	acq.Status = "ready"
	if err := store.Update(t.Context(), *acq); err != nil {
		t.Fatal(err)
	}

	cleanTitle := "Clean Title"
	cleanArtist := "Clean Artist"
	req := intakeImport{
		NewPlaylist: "Inbox",
		Items: []intake.MixedImportItemSpec{
			{ID: in1, Decision: "import", Tags: &track.TagOverrides{Title: &cleanTitle, Artist: &cleanArtist}},
			{ID: in2, Decision: "leave"},
			{StagingID: acq.ID, Decision: "import", NewPlaylist: "Peak Time"},
		},
	}
	revVal, histID, err := s.RunOperation(t.Context(), "intake.import.review", mustJSON(t, req))
	if err != nil || histID != "" {
		t.Fatalf("mixed review failed: %+v %q %v", revVal, histID, err)
	}
	rev := revVal.(*staging.ImportReview)
	if rev.Ready != 2 || rev.Skipped != 1 || len(rev.Items) != 3 {
		t.Fatalf("unexpected mixed review counts: %+v", rev)
	}
	if rev.Items[1].Status != "left" || rev.Items[2].NewPlaylist != "Peak Time" {
		t.Fatalf("unexpected mixed review items: %+v", rev.Items)
	}

	// Apply with stale token is refused.
	stale := req
	stale.PlanToken = "bad-token"
	if _, _, err := s.RunOperation(t.Context(), "intake.import", mustJSON(t, stale)); progress.ErrorCode(err) != "staging_import_stale" {
		t.Fatalf("expected staging_import_stale, got %v", err)
	}

	// Apply valid plan.
	req.PlanToken = rev.PlanToken
	resVal, applyHist, err := s.RunOperation(t.Context(), "intake.import", mustJSON(t, req))
	if err != nil || applyHist == "" {
		t.Fatalf("mixed apply failed: %+v %q %v", resVal, applyHist, err)
	}
	res := resVal.(*staging.MixedImportResult)
	if len(res.Imported) != 2 || len(res.Left) != 1 || res.HistoryID != applyHist {
		t.Fatalf("unexpected mixed result: %+v", res)
	}

	// Verify tag override applied to DB track without mutating staged file, and both playlists created.
	_, err = s.database(t.Context(), func(d *sql.DB) (any, error) {
		var title, artist string
		if err := d.QueryRowContext(t.Context(), "SELECT title, artist FROM Track WHERE id=?", res.Imported[0].TrackID).Scan(&title, &artist); err != nil {
			t.Fatal(err)
		}
		if title != "Clean Title" || artist != "Clean Artist" {
			t.Fatalf("tag overrides not applied: title=%q artist=%q", title, artist)
		}
		var inboxCount, peakCount int
		if err := d.QueryRowContext(t.Context(), "SELECT count(*) FROM Playlist WHERE title='Inbox'").Scan(&inboxCount); err != nil {
			t.Fatal(err)
		}
		if err := d.QueryRowContext(t.Context(), "SELECT count(*) FROM Playlist WHERE title='Peak Time'").Scan(&peakCount); err != nil {
			t.Fatal(err)
		}
		if inboxCount != 1 || peakCount != 1 {
			t.Fatalf("expected Inbox and Peak Time playlists, got %d and %d", inboxCount, peakCount)
		}
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify left item (in2) is still staged, while in1 is imported and acq is removed from staging.
	waitIntakeItem(t, service, in1, "imported")
	afterView := readAPIIntake(t, s)
	for _, it := range afterView.Items {
		if it.ID == in2 && it.Status != "staged" {
			t.Fatalf("left item %d changed state to %q", in2, it.Status)
		}
	}
	remainingAcq, err := store.Acquired(t.Context())
	if err != nil || len(remainingAcq) != 0 {
		t.Fatalf("acquired item not removed after import: %+v %v", remainingAcq, err)
	}

	// Single Undo removes both tracks, both playlists, and restores the acquired staged item!
	undoVal, _, err := s.RunOperation(t.Context(), "library.undo", mustJSON(t, undoParams{ID: applyHist}))
	if err != nil || undoVal.(*history.Entry).UndoOf != applyHist {
		t.Fatalf("undo failed: %+v %v", undoVal, err)
	}
	restoredAcq, err := store.Acquired(t.Context())
	if err != nil || len(restoredAcq) != 1 || restoredAcq[0].ID != acq.ID {
		t.Fatalf("acquired item not restored by undo: %+v %v", restoredAcq, err)
	}

	// Exercise batch intake.cancel and intake.retry with ids array on remaining staged item in2.
	cancelVal, _, err := s.RunOperation(t.Context(), "intake.cancel", mustJSON(t, intakeID{IDs: []int64{in2}}))
	if err != nil || cancelVal == nil {
		t.Fatalf("batch intake.cancel failed: %+v %v", cancelVal, err)
	}
	retryVal, _, err := s.RunOperation(t.Context(), "intake.retry", mustJSON(t, intakeID{IDs: []int64{in2}}))
	if err != nil || retryVal == nil {
		t.Fatalf("batch intake.retry failed: %+v %v", retryVal, err)
	}
	// Exercise intake.cancel validation error when neither id nor ids is supplied.
	if _, _, err := s.RunOperation(t.Context(), "intake.cancel", mustJSON(t, intakeID{})); err == nil {
		t.Fatal("expected error for empty intake.cancel")
	}
	if _, _, err := s.RunOperation(t.Context(), "intake.retry", mustJSON(t, intakeID{})); err == nil {
		t.Fatal("expected error for empty intake.retry")
	}
}
