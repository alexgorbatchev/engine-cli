package sync

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func TestPlanAndApplyRefresh_PolicyExcludeAndScope(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	database, err := db.Open(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := db.InitSchema(ctx, database); err != nil {
		t.Fatal(err)
	}

	audioPath := filepath.Join(dir, "Music", "Harbour.mp3")
	if err := os.MkdirAll(filepath.Dir(audioPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(audioPath, []byte("updated-bytes-12345"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Curated Title='Harbour Lights', curated Genre='Deep House', empty Album, empty Artist, old fileBytes=5
	if _, err := database.ExecContext(ctx, `
		INSERT INTO Track (id, title, artist, album, genre, year, path, filename, fileBytes)
		VALUES (1, 'Harbour Lights', '', '', 'Deep House', 2024, 'Music/Harbour.mp3', 'Harbour.mp3', 5);
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ExecContext(ctx, `INSERT INTO Playlist (id, title, parentListId) VALUES (1, 'Club', 0);`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ExecContext(ctx, `INSERT INTO PlaylistEntity (listId, trackId, databaseUuid) VALUES (1, 1, 'fixture');`); err != nil {
		t.Fatal(err)
	}

	runner := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		// File tags have messy title, empty genre (would clear!), and album/artist values.
		return []byte(`{"format":{"tags":{"title":"HARBOUR_MESSY","artist":"Solstice","album":"Harbour EP","genre":"","date":"2023"}}}`), nil
	}

	// 1. Default fill_empty: updates file_bytes, fills artist & album, NEVER overwrites curated title/genre/year!
	plan, err := PlanRefresh(ctx, database, dir, RefreshOptions{
		Playlist: "1",
		DryRun:   true,
	}, runner)
	if err != nil {
		t.Fatalf("PlanRefresh fill_empty: %v", err)
	}
	if plan.IncludedCount != 3 || plan.WillClearCount != 0 {
		t.Fatalf("fill_empty plan unexpected: %+v", plan)
	}

	// 2. Opt-in replace genre: file genre is blank so genre is WillClear and sorted first!
	planReplace, err := PlanRefresh(ctx, database, dir, RefreshOptions{
		Identifiers:   []string{"1"},
		ReplaceFields: []string{"genre"},
		DryRun:        true,
	}, runner)
	if err != nil {
		t.Fatalf("PlanRefresh replace_fields: %v", err)
	}
	if planReplace.WillClearCount != 1 || len(planReplace.Items) == 0 || !planReplace.Items[0].WillClear || planReplace.Items[0].Field != "genre" {
		t.Fatalf("expected WillClear genre first, got %+v", planReplace)
	}

	// 3. Exclude genre while keeping artist/album/file_bytes
	planEx, err := PlanRefresh(ctx, database, dir, RefreshOptions{
		Identifiers:   []string{"1"},
		ReplaceFields: []string{"genre"},
		Exclude:       []RefreshExclusion{{TrackID: 1, Field: "genre"}},
		DryRun:        true,
	}, runner)
	if err != nil || planEx.ExcludedCount != 1 || planEx.WillClearCount != 0 {
		t.Fatalf("unexpected excluded plan: %+v err=%v", planEx, err)
	}

	// 4. Stale token refused
	if _, err := ApplyRefresh(ctx, database, dir, RefreshOptions{
		Identifiers:   []string{"1"},
		ReplaceFields: []string{"genre"},
		Exclude:       []RefreshExclusion{{TrackID: 1, Field: "genre"}},
		PlanToken:     "stale",
	}, runner); progress.ErrorCode(err) != RefreshPlanStaleCode {
		t.Fatalf("expected stale token error, got %v", err)
	}

	// 5. Apply reviewed plan
	res, err := ApplyRefresh(ctx, database, dir, RefreshOptions{
		Identifiers:   []string{"1"},
		ReplaceFields: []string{"genre"},
		Exclude:       []RefreshExclusion{{TrackID: 1, Field: "genre"}},
		PlanToken:     planEx.PlanToken,
	}, runner)
	if err != nil {
		t.Fatalf("ApplyRefresh: %v", err)
	}
	if res.UpdatedCount != 1 || res.ChangesApplied != 3 {
		t.Fatalf("unexpected refresh result: %+v", res)
	}
	tr, err := db.FindTrack(ctx, database, "1")
	if err != nil || tr == nil {
		t.Fatalf("FindTrack: %v", err)
	}
	if tr.Title.String != "Harbour Lights" || tr.Genre.String != "Deep House" || tr.Artist.String != "Solstice" || tr.Album.String != "Harbour EP" {
		t.Fatalf("unexpected updated track: %+v", tr)
	}

	// 6. Opt-in replace title, genre (clears), year -> covers remaining applyRefreshField branches
	planAll, err := PlanRefresh(ctx, database, dir, RefreshOptions{
		ReplaceFields: []string{"title", "genre", "year"},
		DryRun:        true,
	}, runner)
	if err != nil || planAll.IncludedCount != 3 || planAll.WillClearCount != 1 {
		t.Fatalf("unexpected full replace plan: %+v err=%v", planAll, err)
	}
	resAll, err := ApplyRefresh(ctx, database, dir, RefreshOptions{
		ReplaceFields: []string{"title", "genre", "year"},
		PlanToken:     planAll.PlanToken,
	}, runner)
	if err != nil || resAll.ChangesApplied != 3 {
		t.Fatalf("unexpected full replace apply: %+v err=%v", resAll, err)
	}
	resUnchanged, err := ApplyRefresh(ctx, database, dir, RefreshOptions{
		ReplaceFields: []string{"title", "genre", "year"},
	}, runner)
	if err != nil || !resUnchanged.Unchanged {
		t.Fatalf("expected unchanged refresh after apply, got %+v err=%v", resUnchanged, err)
	}

	// 7. Missing audio file, ffprobe failure, replace policy, and unknown scopes
	if _, err := database.ExecContext(ctx, `
		INSERT INTO Track (id, title, artist, album, genre, year, path, filename, fileBytes)
		VALUES (2, 'Ghost', 'Artist', 'Album', 'House', 2020, 'Music/Ghost.mp3', 'Ghost.mp3', 10);
	`); err != nil {
		t.Fatal(err)
	}
	missingPlan, err := PlanRefresh(ctx, database, dir, RefreshOptions{
		Identifiers: []string{"2"},
		Policy:      "replace",
		DryRun:      true,
	}, runner)
	if err != nil || missingPlan.MissingCount != 1 {
		t.Fatalf("expected 1 missing file in refresh plan, got %+v err=%v", missingPlan, err)
	}
	errRunner := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return nil, os.ErrInvalid
	}
	if _, err := PlanRefresh(ctx, database, dir, RefreshOptions{Identifiers: []string{"1"}, DryRun: true}, errRunner); err != nil {
		t.Fatalf("expected ffprobe failure to skip track without aborting plan: %v", err)
	}
	badJSONRunner := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return []byte("{not-json"), nil
	}
	if _, err := PlanRefresh(ctx, database, dir, RefreshOptions{Identifiers: []string{"1"}, DryRun: true}, badJSONRunner); err != nil {
		t.Fatalf("expected bad ffprobe JSON to skip track without aborting plan: %v", err)
	}
	if _, err := PlanRefresh(ctx, database, dir, RefreshOptions{Playlist: "nonexistent-playlist", DryRun: true}, runner); err == nil {
		t.Fatal("expected error for nonexistent playlist")
	}
	if _, err := PlanRefresh(ctx, database, dir, RefreshOptions{Identifiers: []string{"99999"}, DryRun: true}, runner); err == nil {
		t.Fatal("expected error for nonexistent track identifier")
	}
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := PlanRefresh(canceledCtx, database, dir, RefreshOptions{DryRun: true}, runner); err == nil {
		t.Fatal("expected context canceled error")
	}
	if _, err := ApplyRefresh(canceledCtx, database, dir, RefreshOptions{}, runner); err == nil {
		t.Fatal("expected ApplyRefresh context canceled error")
	}
}
