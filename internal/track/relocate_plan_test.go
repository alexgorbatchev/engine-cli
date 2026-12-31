package track

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func setupRelocateFixture(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	libDir := filepath.Join(root, "Engine Library")
	if err := os.MkdirAll(filepath.Join(libDir, "Database2"), 0o755); err != nil {
		t.Fatal(err)
	}
	return root, libDir
}

func TestPlanAndApplyRelocatePrefixAndSearch(t *testing.T) {
	ctx := context.Background()
	root, libDir := setupRelocateFixture(t)
	database, err := db.Open(filepath.Join(libDir, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := db.InitSchema(ctx, database); err != nil {
		t.Fatal(err)
	}

	newDir := filepath.Join(root, "Studio", "Techno")
	if err := os.MkdirAll(newDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fileA := filepath.Join(newDir, "Alpha.mp3")
	fileB := filepath.Join(newDir, "Beta.mp3")
	if err := os.WriteFile(fileA, []byte("1234567890"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte("different-size-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err = database.ExecContext(ctx, `
		INSERT INTO Track (id, title, artist, path, filename, fileBytes) VALUES
		(1, 'Alpha', 'Artist A', '/Old/Techno/Alpha.mp3', 'Alpha.mp3', 10),
		(2, 'Beta', 'Artist B', '/Old/Techno/Beta.mp3', 'Beta.mp3', 5),
		(3, 'Gamma', 'Artist C', '/Old/Techno/Gamma.mp3', 'Gamma.mp3', 10);
	`)
	if err != nil {
		t.Fatal(err)
	}

	// Prefix dry run
	plan, err := PlanRelocate(ctx, database, libDir, RelocateOptions{
		From:   "/Old/Techno",
		To:     newDir,
		DryRun: true,
	})
	if err != nil {
		t.Fatalf("PlanRelocate: %v", err)
	}
	if plan.MatchedCount != 3 || plan.FoundCount != 1 || plan.SizeDiffersCount != 1 || plan.NotFoundCount != 1 || plan.ApplicableCount != 1 {
		t.Fatalf("unexpected plan counts: %+v", plan)
	}

	// Stale token refused
	if _, err := ApplyRelocate(ctx, database, libDir, RelocateOptions{
		From:      "/Old/Techno",
		To:        newDir,
		PlanToken: "stale-token",
	}); progress.ErrorCode(err) != RelocatePlanStaleCode {
		t.Fatalf("expected stale error, got %v", err)
	}

	// Explicit exclude drops Track 1 -> unchanged
	planEx, err := PlanRelocate(ctx, database, libDir, RelocateOptions{
		From:    "/Old/Techno",
		To:      newDir,
		Exclude: []string{"1"},
		DryRun:  true,
	})
	if err != nil || planEx.ApplicableCount != 0 {
		t.Fatalf("expected 0 applicable after exclude, got %+v err=%v", planEx, err)
	}

	// Explicit include allows size_differs Track 2
	planInc, err := PlanRelocate(ctx, database, libDir, RelocateOptions{
		From:    "/Old/Techno",
		To:      newDir,
		Include: []string{"2"},
		DryRun:  true,
	})
	if err != nil || planInc.ApplicableCount != 2 {
		t.Fatalf("expected 2 applicable with include, got %+v err=%v", planInc, err)
	}

	// Apply original plan (Track 1 only)
	res, err := ApplyRelocate(ctx, database, libDir, RelocateOptions{
		From:      "/Old/Techno",
		To:        newDir,
		PlanToken: plan.PlanToken,
	})
	if err != nil {
		t.Fatalf("ApplyRelocate: %v", err)
	}
	if res.Updated != 1 || len(res.TrackIDs) != 1 || res.TrackIDs[0] != 1 {
		t.Fatalf("unexpected apply result: %+v", res)
	}

	// Search mode ("Find moved files") finds Beta (size differs) and Gamma (not found)
	searchDir := filepath.Join(root, "Search")
	if err := os.MkdirAll(searchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(searchDir, "Gamma.mp3"), []byte("1234567890"), 0o644); err != nil {
		t.Fatal(err)
	}
	searchPlan, err := PlanRelocate(ctx, database, libDir, RelocateOptions{
		SearchRoot: searchDir,
		DryRun:     true,
	})
	if err != nil {
		t.Fatalf("PlanRelocate search: %v", err)
	}
	if searchPlan.Mode != "search" || searchPlan.FoundCount != 1 || searchPlan.ApplicableCount != 1 {
		t.Fatalf("unexpected search plan: %+v", searchPlan)
	}
	searchRes, err := ApplyRelocate(ctx, database, libDir, RelocateOptions{
		SearchRoot: searchDir,
		PlanToken:  searchPlan.PlanToken,
	})
	if err != nil || searchRes.Updated != 1 || searchRes.TrackIDs[0] != 3 {
		t.Fatalf("unexpected search apply: %+v err=%v", searchRes, err)
	}

	// Search root unavailable returns catalog error
	if _, err := PlanRelocate(ctx, database, libDir, RelocateOptions{
		SearchRoot: filepath.Join(root, "does-not-exist"),
		DryRun:     true,
	}); progress.ErrorCode(err) != "search_root_unavailable" {
		t.Fatalf("expected search_root_unavailable, got %v", err)
	}

	// Explicit identifiers + ambiguous search + size_differs opt-in
	sub1 := filepath.Join(searchDir, "a")
	sub2 := filepath.Join(searchDir, "b")
	if err := os.MkdirAll(sub1, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sub2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub1, "Beta.mp3"), []byte("1234567890"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub2, "Beta.mp3"), []byte("1234567890"), 0o644); err != nil {
		t.Fatal(err)
	}
	ambPlan, err := PlanRelocate(ctx, database, libDir, RelocateOptions{
		Identifiers: []string{"2"},
		SearchRoot:  searchDir,
		DryRun:      true,
	})
	if err != nil || len(ambPlan.Items) != 1 || ambPlan.Items[0].Status != "ambiguous" {
		t.Fatalf("expected ambiguous match for track 2, got %+v err=%v", ambPlan, err)
	}
	unchangedRes, err := ApplyRelocate(ctx, database, libDir, RelocateOptions{
		Identifiers: []string{"2"},
		SearchRoot:  searchDir,
		PlanToken:   ambPlan.PlanToken,
	})
	if err != nil || !unchangedRes.Unchanged {
		t.Fatalf("expected unchanged relocate when 0 applicable, got %+v err=%v", unchangedRes, err)
	}

	// Single size-differs match in search mode -> excluded by default, opted in via Include
	singleSearch := filepath.Join(root, "SingleSearch")
	if err := os.MkdirAll(singleSearch, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(singleSearch, "Beta.mp3"), []byte("different-size-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	sizePlan, err := PlanRelocate(ctx, database, libDir, RelocateOptions{
		Identifiers: []string{"2"},
		SearchRoot:  singleSearch,
		DryRun:      true,
	})
	if err != nil || sizePlan.SizeDiffersCount != 1 || sizePlan.ApplicableCount != 0 {
		t.Fatalf("expected size_differs excluded by default in search mode, got %+v err=%v", sizePlan, err)
	}
	sizeIncPlan, err := PlanRelocate(ctx, database, libDir, RelocateOptions{
		Identifiers: []string{"2"},
		SearchRoot:  singleSearch,
		Include:     []string{"2"},
		DryRun:      true,
	})
	if err != nil || sizeIncPlan.ApplicableCount != 1 {
		t.Fatalf("expected size_differs opted-in via Include, got %+v err=%v", sizeIncPlan, err)
	}
	notFoundPlan, err := PlanRelocate(ctx, database, libDir, RelocateOptions{
		Identifiers: []string{"2"},
		SearchRoot:  t.TempDir(),
		DryRun:      true,
	})
	if err != nil || notFoundPlan.NotFoundCount != 1 {
		t.Fatalf("expected not_found in empty search root, got %+v err=%v", notFoundPlan, err)
	}

	// Cover exact-size ambiguous matches, zero-fileBytes single match, library-internal stored path, and error branches
	if _, err := database.ExecContext(ctx, `
		INSERT INTO Track (id, title, artist, path, filename, fileBytes) VALUES
		(4, 'Delta', 'Artist D', '/Old/Delta.mp3', 'Delta.mp3', 0),
		(5, 'Epsilon', 'Artist E', '/Old/Epsilon.mp3', 'Epsilon.mp3', 5);
	`); err != nil {
		t.Fatal(err)
	}
	inLib := filepath.Join(libDir, "Media")
	if err := os.MkdirAll(inLib, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inLib, "Delta.mp3"), []byte("123456"), 0o644); err != nil {
		t.Fatal(err)
	}
	zeroBytesPlan, err := PlanRelocate(ctx, database, libDir, RelocateOptions{
		Identifiers: []string{"4"},
		SearchRoot:  libDir,
		DryRun:      true,
	})
	if err != nil || zeroBytesPlan.FoundCount != 1 || zeroBytesPlan.Items[0].NewPath != "Media/Delta.mp3" {
		t.Fatalf("expected relative path match for zero-byte track, got %+v err=%v", zeroBytesPlan, err)
	}
	exactAmbDir := filepath.Join(root, "ExactAmb")
	for _, sub := range []string{"x", "y"} {
		d := filepath.Join(exactAmbDir, sub)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "Epsilon.mp3"), []byte("12345"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	exactAmbPlan, err := PlanRelocate(ctx, database, libDir, RelocateOptions{
		Identifiers: []string{"5"},
		SearchRoot:  exactAmbDir,
		DryRun:      true,
	})
	if err != nil || len(exactAmbPlan.Items) != 1 || exactAmbPlan.Items[0].Status != "ambiguous" {
		t.Fatalf("expected ambiguous exact-size match, got %+v err=%v", exactAmbPlan, err)
	}
	if _, err := PlanRelocate(ctx, database, libDir, RelocateOptions{
		Identifiers: []string{"99999"},
		SearchRoot:  exactAmbDir,
		DryRun:      true,
	}); err == nil {
		t.Fatal("expected error for unknown identifier")
	}
	if _, err := PlanRelocate(ctx, database, libDir, RelocateOptions{
		From:    "/Old",
		To:      newDir,
		Exclude: []string{"not-a-number"},
		DryRun:  true,
	}); err != nil {
		t.Fatalf("expected non-numeric exclude to be ignored gracefully, got %v", err)
	}
}

func TestApplyRelocateOverlappingPrefixes(t *testing.T) {
	root := t.TempDir()
	if _, err := db.CreateLibrary(t.Context(), root); err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(filepath.Join(root, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.ExecContext(t.Context(), "INSERT INTO Track(path,filename) VALUES('Music/a.mp3','a.mp3'),('Music/old/a.mp3','a.mp3')"); err != nil {
		t.Fatal(err)
	}
	result, err := ApplyRelocate(t.Context(), database, root, RelocateOptions{From: "Music", To: "Music/old", Include: []string{"1", "2"}})
	if err != nil || result.Updated != 2 {
		t.Fatalf("apply: %+v %v", result, err)
	}
}
