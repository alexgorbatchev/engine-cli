package api

import (
	"database/sql"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/intake"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/staging"
)

func TestAPIIntakeBatchCreatesPlaylistAndUndoesTogether(t *testing.T) {
	s, ids := stagedBatch(t)
	req := intakeImport{IDs: ids, NewPlaylist: "Tonight"}
	review := reviewIntakeBatch(t, s, req)
	if review.NewPlaylist != "Tonight" || review.Ready != 2 {
		t.Fatalf("reviewed destination or tracks missing: %+v", review)
	}
	req.PlanToken = review.PlanToken
	stale := req
	stale.NewPlaylist = "Tomorrow"
	if _, _, err := s.RunOperation(t.Context(), "intake.import", mustJSON(t, stale)); progress.ErrorCode(err) != "staging_import_stale" {
		t.Fatalf("substituted playlist name accepted: %v", err)
	}
	receipt, id, err := s.RunOperation(t.Context(), "intake.import", mustJSON(t, req))
	if err != nil || id == "" {
		t.Fatalf("import: %+v %q %v", receipt, id, err)
	}
	result := receipt.(*intake.BatchImportReceipt)
	if len(result.Items) != 2 || id != result.HistoryID {
		t.Fatalf("wrong shared receipt: %+v", result)
	}
	for i, item := range result.Items {
		if item.ItemID != ids[i] || item.HistoryID != id || item.TrackID <= 0 {
			t.Fatalf("wrong track receipt at %d: %+v", i, item)
		}
	}
	assertBatchCollection(t, s, 2)
	service, err := s.intake.open(s.config.LibraryDir, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, itemID := range ids {
		waitIntakeItem(t, service, itemID, "imported")
	}
	undo, _, err := s.RunOperation(t.Context(), "library.undo", mustJSON(t, undoParams{ID: id}))
	if err != nil || undo.(*history.Entry).UndoOf != id {
		t.Fatalf("Undo: %+v %v", undo, err)
	}
	assertBatchCollection(t, s, 0)
	service, err = s.intake.open(s.config.LibraryDir, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, itemID := range ids {
		waitIntakeItem(t, service, itemID, "cancelled")
	}
}

func TestAPIIntakeBatchRollsBackWhenLaterTrackFails(t *testing.T) {
	s, ids := stagedBatch(t)
	if _, err := s.database(t.Context(), func(d *sql.DB) (any, error) {
		return d.ExecContext(t.Context(), `CREATE TRIGGER refuse_second_import BEFORE INSERT ON Track
		WHEN (SELECT count(*) FROM Track) >= 2 BEGIN SELECT RAISE(ABORT,'second track refused'); END`)
	}); err != nil {
		t.Fatal(err)
	}
	req := intakeImport{IDs: ids, NewPlaylist: "Tonight"}
	req.PlanToken = reviewIntakeBatch(t, s, req).PlanToken
	if value, id, err := s.RunOperation(t.Context(), "intake.import", mustJSON(t, req)); err == nil || id != "" || value != nil {
		t.Fatalf("a partial batch was reported committed: %+v %q %v", value, id, err)
	}
	assertBatchCollection(t, s, 0)
	for _, item := range readAPIIntake(t, s).Items {
		if item.Status != "staged" || item.HistoryID != "" {
			t.Fatalf("failed batch consumed an item: %+v", item)
		}
	}
	if _, err := s.database(t.Context(), func(d *sql.DB) (any, error) {
		return d.ExecContext(t.Context(), "DROP TRIGGER refuse_second_import")
	}); err != nil {
		t.Fatal(err)
	}
	req.PlanToken = reviewIntakeBatch(t, s, req).PlanToken
	if _, id, err := s.RunOperation(t.Context(), "intake.import", mustJSON(t, req)); err != nil || id == "" {
		t.Fatalf("rolled-back batch could not retry: %q %v", id, err)
	}
	assertBatchCollection(t, s, 2)
}

func stagedBatch(t *testing.T) (*Server, []int64) {
	t.Helper()
	s, lib := testAPI(t)
	s.intake.quiet = 0
	runAPIJob(t, s, "intake.enqueue", string(mustJSON(t, intakePaths{Paths: []string{intakeAPISource(t), intakeAPISource(t)}})))
	service, err := s.intake.open(lib, false)
	if err != nil {
		t.Fatal(err)
	}
	view := readAPIIntake(t, s)
	if len(view.Items) != 2 {
		t.Fatalf("queued tracks missing: %+v", view)
	}
	ids := []int64{view.Items[1].ID, view.Items[0].ID}
	for _, id := range ids {
		waitIntakeItem(t, service, id, "staged")
	}
	return s, ids
}

func reviewIntakeBatch(t *testing.T, s *Server, req intakeImport) *staging.ImportReview {
	t.Helper()
	value, id, err := s.RunOperation(t.Context(), "intake.import.review", mustJSON(t, req))
	if err != nil || id != "" {
		t.Fatalf("review created History or failed: %+v %q %v", value, id, err)
	}
	return value.(*staging.ImportReview)
}

func assertBatchCollection(t *testing.T, s *Server, want int) {
	t.Helper()
	_, err := s.database(t.Context(), func(d *sql.DB) (any, error) {
		ctx := t.Context()
		var tracks, membership, playlists int
		for query, target := range map[string]*int{
			"SELECT count(*) FROM Track": &tracks,
			"SELECT count(*) FROM PlaylistEntity WHERE listId IN (SELECT id FROM Playlist WHERE title='Tonight')": &membership,
			"SELECT count(*) FROM Playlist WHERE title='Tonight'":                                                 &playlists,
		} {
			if err := d.QueryRowContext(ctx, query).Scan(target); err != nil {
				return nil, err
			}
		}
		if tracks != want+1 || membership != want || (playlists == 1) != (want != 0) {
			t.Fatalf("tracks=%d memberships=%d playlists=%d, expected %d added tracks and their memberships", tracks, membership, playlists, want)
		}
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
