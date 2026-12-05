package api

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/systemcheck"
	"github.com/alexgorbatchev/engine-cli/internal/track"
)

func TestGenreMergeExactReviewProtectionAndUndo(t *testing.T) {
	s, root := testAPI(t)
	d, err := db.Open(filepath.Join(root, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	ctx := t.Context()
	if _, err := d.ExecContext(ctx, `
		UPDATE Track SET genre='Techno' WHERE id=1;
		INSERT INTO Track(id, title, genre, path) VALUES
			(2, 'Melodic', 'Melodic Techno', 'melodic.mp3'),
			(3, 'Another spelling', 'TECHNO', 'uppercase.mp3');
		WITH RECURSIVE ids(id) AS (SELECT 4 UNION ALL SELECT id+1 FROM ids WHERE id<504)
		INSERT INTO Track(id, title, genre, path)
			SELECT id, 'Track ' || id, 'techno', 'track-' || id || '.mp3' FROM ids;
	`); err != nil {
		t.Fatal(err)
	}

	opts := track.GenreMergeOptions{Values: []string{"techno"}, Canonical: "Techno", DryRun: true}
	run := func() (any, string, error) {
		raw, err := json.Marshal(opts)
		if err != nil {
			t.Fatal(err)
		}
		return s.RunOperation(ctx, "track.genre.merge", raw)
	}
	preview := func(count int) string {
		opts.DryRun = true
		result, undoID, err := run()
		if err != nil || undoID != "" {
			t.Fatalf("preview=%+v undo=%s err=%v", result, undoID, err)
		}
		plan := result.(*track.MetadataTransformPlan)
		if !plan.CanApply || plan.ChangedTracks != count || plan.SelectedTracks != count ||
			plan.Tracks[0].TrackID != 4 || plan.Tracks[0].Changes[0].Before != "techno" ||
			plan.Tracks[0].Changes[0].After != "Techno" {
			t.Fatalf("unexpected exact review: %d changed of %d selected", plan.ChangedTracks, plan.SelectedTracks)
		}
		opts.DryRun = false
		return plan.PlanToken
	}
	historyCount := func(want int) {
		t.Helper()
		entries, err := history.List(root)
		if err != nil || len(entries) != want {
			t.Fatalf("history=%+v err=%v want %d entries", entries, err, want)
		}
	}
	genre := func(id int64, want string) {
		t.Helper()
		tr, err := db.GetTrackByID(ctx, d, id)
		if err != nil || tr.Genre.String != want {
			t.Fatalf("track %d genre=%+v err=%v want %q", id, tr, err, want)
		}
	}

	s.config.CheckSystem = func(context.Context, []string) (*systemcheck.Report, error) {
		return &systemcheck.Report{Checks: map[string]systemcheck.Result{
			systemcheck.EngineDesktop: {Status: "ok", Running: new(true)},
		}}, nil
	}
	opts.PlanToken = preview(501)
	if _, _, err := run(); progress.ErrorCode(err) != "engine_desktop_running" {
		t.Fatalf("protection=%v", err)
	}
	s.config.CheckSystem = nil
	if _, err := d.ExecContext(ctx, "INSERT INTO Track(id,title,genre,path) VALUES(505,'New match','techno','new.mp3')"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := run(); progress.ErrorCode(err) != "metadata_transform_stale" {
		t.Fatalf("new match should invalidate review, got %v", err)
	}
	historyCount(0)
	genre(4, "techno")

	opts.PlanToken = preview(502)
	result, undoID, err := run()
	if err != nil || undoID == "" || len(result.(*track.MetadataTransformResult).TrackIDs) != 502 {
		t.Fatalf("apply=%+v undo=%s err=%v", result, undoID, err)
	}
	historyCount(1)
	genre(4, "Techno")
	genre(505, "Techno")
	genre(2, "Melodic Techno")
	genre(3, "TECHNO")

	raw, _ := json.Marshal(map[string]any{"id": undoID})
	if _, _, err := s.RunOperation(ctx, "library.undo", raw); err != nil {
		t.Fatal(err)
	}
	genre(1, "Techno")
	genre(4, "techno")
	genre(505, "techno")
}
