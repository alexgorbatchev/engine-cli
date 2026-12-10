package playlist

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func TestPlanAndApplyBatchDelete(t *testing.T) {
	ctx := context.Background()
	database, err := db.Open(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := db.InitSchema(ctx, database); err != nil {
		t.Fatal(err)
	}

	_, err = database.ExecContext(ctx, `
		INSERT INTO Playlist (id, title, parentListId) VALUES
		(1, 'Sets', 0),
		(2, 'Old Promos', 1),
		(3, 'Tmp', 1),
		(4, 'Untitled', 0);
	`)
	if err != nil {
		t.Fatal(err)
	}

	// Refuses folder with children unless force=true
	if _, err := PlanBatchDelete(ctx, database, BatchDeleteOptions{
		Identifiers: []string{"1"},
		DryRun:      true,
	}); progress.ErrorCode(err) != "playlist_not_empty" {
		t.Fatalf("expected playlist_not_empty for folder, got %v", err)
	}

	plan, err := PlanBatchDelete(ctx, database, BatchDeleteOptions{
		Identifiers: []string{"2", "3", "4"},
		Exclude:     []string{"4"},
		DryRun:      true,
	})
	if err != nil {
		t.Fatalf("PlanBatchDelete: %v", err)
	}
	if plan.TotalCount != 3 || plan.IncludedCount != 2 || plan.ExcludedCount != 1 {
		t.Fatalf("unexpected batch delete plan: %+v", plan)
	}
	if plan.Items[0].ParentPath != "Sets" {
		t.Fatalf("expected parent path 'Sets', got %+v", plan.Items[0])
	}

	// Stale token refused
	if _, err := ApplyBatchDelete(ctx, database, BatchDeleteOptions{
		Identifiers: []string{"2", "3", "4"},
		Exclude:     []string{"4"},
		PlanToken:   "stale",
	}); progress.ErrorCode(err) != PlaylistRemovePlanStaleCode {
		t.Fatalf("expected stale token error, got %v", err)
	}

	res, err := ApplyBatchDelete(ctx, database, BatchDeleteOptions{
		Identifiers: []string{"2", "3", "4"},
		Exclude:     []string{"4"},
		PlanToken:   plan.PlanToken,
	})
	if err != nil || res.Count != 2 {
		t.Fatalf("unexpected batch delete result: %+v err=%v", res, err)
	}

	remaining, err := db.GetAllPlaylists(ctx, database)
	if err != nil || len(remaining) != 2 {
		t.Fatalf("expected 2 remaining playlists (Sets + Untitled), got %+v err=%v", remaining, err)
	}

	// Excluding all returns Unchanged=true without modifying DB
	exAllPlan, err := PlanBatchDelete(ctx, database, BatchDeleteOptions{
		Identifiers: []string{"4"},
		Exclude:     []string{"4"},
		DryRun:      true,
	})
	if err != nil || exAllPlan.IncludedCount != 0 {
		t.Fatalf("expected 0 included when excluded, got %+v err=%v", exAllPlan, err)
	}
	exAllRes, err := ApplyBatchDelete(ctx, database, BatchDeleteOptions{
		Identifiers: []string{"4"},
		Exclude:     []string{"4"},
		PlanToken:   exAllPlan.PlanToken,
	})
	if err != nil || !exAllRes.Unchanged {
		t.Fatalf("expected unchanged batch delete, got %+v err=%v", exAllRes, err)
	}

	// Non-empty playlist refused without Force, allowed with Force; duplicate/missing/empty identifiers covered
	if _, err := database.ExecContext(ctx, `
		INSERT INTO Track (id, title, path, filename) VALUES (1, 'T', 'a.mp3', 'a.mp3');
		INSERT INTO PlaylistEntity (listId, trackId, databaseUuid) VALUES (4, 1, 'fixture');
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanBatchDelete(ctx, database, BatchDeleteOptions{Identifiers: []string{"4"}, DryRun: true}); progress.ErrorCode(err) != "playlist_not_empty" {
		t.Fatalf("expected playlist_not_empty for populated playlist, got %v", err)
	}
	forcePlan, err := PlanBatchDelete(ctx, database, BatchDeleteOptions{Identifiers: []string{"4", "4"}, Force: true, DryRun: true})
	if err != nil || forcePlan.TotalCount != 1 {
		t.Fatalf("expected deduplicated force plan, got %+v err=%v", forcePlan, err)
	}
	if _, err := PlanBatchDelete(ctx, database, BatchDeleteOptions{Identifiers: []string{"99999"}, DryRun: true}); err == nil {
		t.Fatal("expected error for missing playlist")
	}
	if _, err := PlanBatchDelete(ctx, database, BatchDeleteOptions{DryRun: true}); err == nil {
		t.Fatal("expected error for empty identifiers")
	}
}
