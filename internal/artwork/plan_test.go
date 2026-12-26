package artwork

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func makeJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: 50, G: 160, B: 210, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPlanAndApplyNormalizeAndPrune(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	artDir := filepath.Join(dir, "Artwork")
	if err := os.MkdirAll(artDir, 0o755); err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := db.InitSchema(ctx, database); err != nil {
		t.Fatal(err)
	}

	// Referenced non-square DB art + unused DB art + non-square cache file + unused cache file
	wide := makeJPEG(t, 120, 60)
	sq := makeJPEG(t, 80, 80)
	refID, err := db.InsertOrUpdateAlbumArt(ctx, database, "aaaa1111", wide)
	if err != nil {
		t.Fatal(err)
	}
	unusedID, err := db.InsertOrUpdateAlbumArt(ctx, database, "bbbb2222", sq)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.ExecContext(ctx, `
		INSERT INTO Track (id, title, artist, path, filename, albumArtId, albumArtSourceHash)
		VALUES (1, 'Wide Cover', 'Artist', 'Music/a.mp3', 'a.mp3', ?, 'aaaa1111');
	`, refID); err != nil {
		t.Fatal(err)
	}
	orphanFile := filepath.Join(artDir, "orphan.jpg")
	if err := os.WriteFile(orphanFile, wide, 0o644); err != nil {
		t.Fatal(err)
	}

	// Normalize preview
	normPlan, err := PlanNormalize(ctx, database, artDir, NormalizeOptions{DryRun: true})
	if err != nil {
		t.Fatalf("PlanNormalize: %v", err)
	}
	if normPlan.NonSquareCount != 2 || normPlan.IncludedCount != 2 || normPlan.AlreadySquare != 1 {
		t.Fatalf("unexpected normalize plan: %+v", normPlan)
	}
	if normPlan.Items[0].BeforePreview == "" || normPlan.Items[0].AfterPreview == "" {
		t.Fatalf("expected before/after thumbnail previews: %+v", normPlan.Items[0])
	}

	// Exclude cache item, check stale token, then apply DB art only
	normEx, err := PlanNormalize(ctx, database, artDir, NormalizeOptions{
		Exclude: []string{"cache:orphan.jpg"},
		DryRun:  true,
	})
	if err != nil || normEx.IncludedCount != 1 || normEx.ExcludedCount != 1 {
		t.Fatalf("unexpected excluded normalize plan: %+v err=%v", normEx, err)
	}
	if _, err := ApplyNormalize(ctx, database, artDir, NormalizeOptions{
		Exclude:   []string{"cache:orphan.jpg"},
		PlanToken: "stale",
	}); progress.ErrorCode(err) != NormalizePlanStaleCode {
		t.Fatalf("expected stale normalize error, got %v", err)
	}
	normRes, err := ApplyNormalize(ctx, database, artDir, NormalizeOptions{
		Exclude:   []string{"cache:orphan.jpg"},
		PlanToken: normEx.PlanToken,
	})
	if err != nil || normRes.NormalizedCount != 1 {
		t.Fatalf("unexpected normalize apply: %+v err=%v", normRes, err)
	}

	// Prune preview lists unused DB row + unused cache file
	prunePlan, err := PlanPrune(ctx, database, artDir, PruneOptions{DryRun: true})
	if err != nil {
		t.Fatalf("PlanPrune: %v", err)
	}
	if prunePlan.TotalCount < 2 || prunePlan.TotalBytes == 0 {
		t.Fatalf("unexpected prune plan: %+v", prunePlan)
	}
	// Exclude unused DB row
	excludeID := "art:" + string(rune('0'+unusedID))
	pruneEx, err := PlanPrune(ctx, database, artDir, PruneOptions{
		Exclude: []string{excludeID},
		DryRun:  true,
	})
	if err != nil || pruneEx.ExcludedCount != 1 {
		t.Fatalf("unexpected excluded prune plan: %+v err=%v", pruneEx, err)
	}
	if _, err := ApplyPrune(ctx, database, artDir, PruneOptions{
		Exclude:   []string{excludeID},
		PlanToken: "stale",
	}); progress.ErrorCode(err) != PrunePlanStaleCode {
		t.Fatalf("expected stale prune error, got %v", err)
	}
	pruneRes, err := ApplyPrune(ctx, database, artDir, PruneOptions{
		Exclude:   []string{excludeID},
		PlanToken: pruneEx.PlanToken,
	})
	if err != nil || pruneRes.DeletedDiskFiles < 1 || pruneRes.DeletedDBRows != 0 {
		t.Fatalf("unexpected prune apply: %+v err=%v", pruneRes, err)
	}

	// Normalize cache file + apply unchanged when all excluded, then prune DB row
	tall := makeJPEG(t, 60, 120)
	tallFile := filepath.Join(artDir, "tall.jpg")
	if err := os.WriteFile(tallFile, tall, 0o644); err != nil {
		t.Fatal(err)
	}
	normTall, err := PlanNormalize(ctx, database, artDir, NormalizeOptions{DryRun: true})
	if err != nil || normTall.IncludedCount != 1 {
		t.Fatalf("expected 1 tall cache cover, got %+v err=%v", normTall, err)
	}
	normTallRes, err := ApplyNormalize(ctx, database, artDir, NormalizeOptions{PlanToken: normTall.PlanToken})
	if err != nil || normTallRes.NormalizedCount != 1 {
		t.Fatalf("unexpected tall normalize apply: %+v err=%v", normTallRes, err)
	}
	normEmpty, err := ApplyNormalize(ctx, database, artDir, NormalizeOptions{})
	if err != nil || !normEmpty.Unchanged {
		t.Fatalf("expected unchanged normalize, got %+v err=%v", normEmpty, err)
	}
	pruneAll, err := PlanPrune(ctx, database, artDir, PruneOptions{DryRun: true})
	if err != nil || pruneAll.IncludedCount < 2 {
		t.Fatalf("expected DB + tall cache file in prune plan, got %+v err=%v", pruneAll, err)
	}
	pruneAllRes, err := ApplyPrune(ctx, database, artDir, PruneOptions{PlanToken: pruneAll.PlanToken})
	if err != nil || pruneAllRes.DeletedDBRows != 1 {
		t.Fatalf("expected 1 deleted DB row, got %+v err=%v", pruneAllRes, err)
	}
	pruneEmpty, err := ApplyPrune(ctx, database, artDir, PruneOptions{})
	if err != nil || !pruneEmpty.Unchanged {
		t.Fatalf("expected unchanged prune, got %+v err=%v", pruneEmpty, err)
	}

	// Cover corrupt/non-image cache files, corrupt DB art, and image helper edge cases
	if err := os.WriteFile(filepath.Join(artDir, "notes.txt"), []byte("not an image"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(artDir, "broken.jpg"), []byte("corrupt-jpeg-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := db.InsertOrUpdateAlbumArt(ctx, database, "corrupt99", []byte("corrupt")); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanNormalize(ctx, database, artDir, NormalizeOptions{DryRun: true}); err != nil {
		t.Fatalf("PlanNormalize with corrupt entries should skip gracefully: %v", err)
	}
	if _, err := cropToSquareJPEG([]byte("corrupt")); err == nil {
		t.Fatal("expected error for corrupt jpeg")
	}
	if got := renderThumbnail([]byte("corrupt")); got != "" {
		t.Fatalf("expected empty thumbnail for corrupt bytes, got %q", got)
	}
	if b, a := renderSquarePreviews([]byte("corrupt")); b != "" || a != "" {
		t.Fatalf("expected empty previews for corrupt bytes, got %q %q", b, a)
	}
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := PlanNormalize(canceledCtx, database, artDir, NormalizeOptions{DryRun: true}); err == nil {
		t.Fatal("expected canceled error from PlanNormalize")
	}
	if _, err := PlanPrune(canceledCtx, database, artDir, PruneOptions{DryRun: true}); err == nil {
		t.Fatal("expected canceled error from PlanPrune")
	}
}

func TestNormalizeSkipsDisappearingAndInvalidCacheFiles(t *testing.T) {
	dir := t.TempDir()
	cache := filepath.Join(dir, "Artwork")
	if err := os.MkdirAll(filepath.Join(cache, "archive.jpg"), 0o700); err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := db.InitSchema(t.Context(), database); err != nil {
		t.Fatal(err)
	}
	wide := makeJPEG(t, 32, 16)
	gone := filepath.Join(cache, "gone.jpg")
	invalid := filepath.Join(cache, "invalid.jpg")
	keep := filepath.Join(cache, "keep.jpg")
	for name, data := range map[string][]byte{gone: wide, invalid: wide, keep: wide, filepath.Join(cache, "empty.jpg"): nil} {
		if err := os.WriteFile(name, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	changed := false
	ctx := progress.WithReporter(t.Context(), func(e progress.Event) {
		if e.Phase != "artwork.normalize.apply" || changed {
			return
		}
		changed = true
		if err := os.Remove(gone); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(invalid, []byte("bad"), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	result, err := ApplyNormalize(ctx, database, cache, NormalizeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if result.NormalizedCount != 1 || result.ErrorCount != 2 || result.Unchanged {
		t.Fatalf("unexpected report: %+v", result)
	}
	if _, err := os.Stat(gone); !os.IsNotExist(err) {
		t.Fatalf("removed file was recreated: %v", err)
	}
	if data, err := os.ReadFile(invalid); err != nil || string(data) != "bad" {
		t.Fatalf("invalid file changed: %q, %v", data, err)
	}
	data, err := os.ReadFile(keep)
	if err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || img.Width != 16 || img.Height != 16 {
		t.Fatalf("remaining image not cropped: %+v, %v", img, err)
	}
	plan, err := PlanPrune(t.Context(), database, cache, PruneOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Items) != 3 {
		t.Fatalf("expected three files with no directories: %+v", plan.Items)
	}
}

func TestArtworkApplyRequiresReadableLibrary(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	cache := filepath.Join(dir, "Artwork")
	if err := os.Mkdir(cache, 0o700); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(cache, "cover.jpg")
	wide := makeJPEG(t, 32, 16)
	if err := os.WriteFile(name, wide, 0o600); err != nil {
		t.Fatal(err)
	}
	if result, err := ApplyPrune(ctx, nil, cache, PruneOptions{}); err == nil || result != nil {
		t.Fatalf("prune with no database: %v, %v", result, err)
	}
	if result, err := ApplyNormalize(ctx, nil, cache, NormalizeOptions{}); err == nil || result != nil {
		t.Fatalf("normalize with no database: %v, %v", result, err)
	}
	database, err := db.Open(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := db.InitSchema(ctx, database); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ExecContext(ctx, "DROP TABLE AlbumArt"); err != nil {
		t.Fatal(err)
	}
	if result, err := ApplyPrune(ctx, database, cache, PruneOptions{}); err == nil || result != nil {
		t.Fatalf("prune without AlbumArt: %v, %v", result, err)
	}
	if result, err := ApplyNormalize(ctx, database, cache, NormalizeOptions{}); err == nil || result != nil {
		t.Fatalf("normalize without AlbumArt: %v, %v", result, err)
	}
	if data, err := os.ReadFile(name); err != nil || !bytes.Equal(data, wide) {
		t.Fatalf("cache file was changed: %v", err)
	}
}
