package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/systemcheck"
	"github.com/alexgorbatchev/engine-cli/internal/track"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

func TestFileCoverWriteRequiresAReviewAndUndoesTheWholeSelection(t *testing.T) {
	s, lib := testAPI(t)
	ctx := t.Context()
	first := filepath.Join(lib, "song.mp3")
	second := filepath.Join(lib, "second.mp3")
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, []byte("original"), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.database(ctx, func(d *sql.DB) (any, error) {
		return d.ExecContext(ctx, "INSERT INTO Track(id,title,path) VALUES(2,'Second','second.mp3')")
	}); err != nil {
		t.Fatal(err)
	}
	var upload bytes.Buffer
	if err := jpeg.Encode(&upload, image.NewRGBA(image.Rect(0, 0, 40, 24)), nil); err != nil {
		t.Fatal(err)
	}
	s.config.ToolRunner = func(ctx context.Context, tool string, args ...string) ([]byte, error) {
		switch tool {
		case "ffmpeg":
			if slices.Contains(args, "hash") {
				return []byte("SHA256=same"), nil
			}
			if slices.Contains(args, `scale=min(iw\,1400):min(ih\,1400):force_original_aspect_ratio=decrease`) {
				return upload.Bytes(), nil
			}
			return coverRunner(t)(ctx, tool, args...)
		case "ffprobe":
			return []byte(`{"streams":[{"codec_type":"audio","codec_name":"mp3"}]}`), nil
		case "tag-track":
			if slices.Contains(args, "inspect") {
				return json.Marshal(map[string]any{
					"status": "success",
					"results": []map[string]any{{
						"status":     "success",
						"inspection": map[string]any{"has_artwork": args[len(args)-1] == first},
					}},
				})
			}
			if !slices.Contains(args, "--prepared-artwork") {
				t.Fatal("tag-track would normalize the reviewed cover again")
			}
			imagePath := args[slices.Index(args, "--artwork")+1]
			prepared, err := os.ReadFile(imagePath)
			if err != nil || !bytes.Equal(prepared, upload.Bytes()) {
				t.Fatalf("prepared image differs from review: %v", err)
			}
			outputPath := filepath.Join(args[slices.Index(args, "--out-dir")+1], "tagged.mp3")
			if err := os.WriteFile(outputPath, []byte("new cover"), 0o600); err != nil {
				t.Fatal(err)
			}
			return json.Marshal(map[string]any{"status": "success", "results": []map[string]any{{"status": "success", "output_file": outputPath}}})
		default:
			t.Fatalf("unexpected tool %s", tool)
			return nil, nil
		}
	}

	var guarded int
	s.config.CheckSystem = func(context.Context, []string) (*systemcheck.Report, error) {
		guarded++
		return &systemcheck.Report{Checks: map[string]systemcheck.Result{systemcheck.EngineDesktop: {Status: "ok", Running: new(false)}}}, nil
	}
	run := func(parameters map[string]any) (any, string, error) {
		t.Helper()
		return s.RunOperation(ctx, track.FileCoverOperation, mustJSON(t, parameters))
	}
	review := func(ids ...string) *track.FileCoverPlan {
		t.Helper()
		result, historyID, err := run(map[string]any{
			"identifiers": ids, "artwork_image": upload.Bytes(), "shape": "keep", "dry_run": true,
		})
		if err != nil || historyID != "" || guarded != 0 {
			t.Fatalf("review %v history %q guard %d", err, historyID, guarded)
		}
		return result.(*track.FileCoverPlan)
	}
	if plan := review("999"); plan.CanApply || plan.PlanToken != "" || plan.Tracks[0].ErrorCode != "not_found" {
		t.Fatalf("missing target was not left out: %+v", plan)
	}
	assertUndoCoverage(t, review("999"), undocoverage.None())
	plan := review("2", "999", "1")
	if !plan.CanApply || plan.PlanToken == "" || plan.Writable != 2 || plan.FileReplacements != 1 ||
		plan.Tracks[0].TrackID != 2 || plan.Tracks[1].Error == "" || plan.Tracks[2].TrackID != 1 {
		t.Fatalf("review lost order or replacement details: %+v", plan)
	}
	assertUndoCoverage(t, plan, undocoverage.Of(undocoverage.RestoresFileContents(2), undocoverage.RemovesAdded(2, undocoverage.UnitCover)))
	setCover := func(cover any) {
		t.Helper()
		if _, err := s.database(ctx, func(d *sql.DB) (any, error) {
			return d.ExecContext(ctx, "UPDATE Track SET albumArtId=? WHERE id=2", cover)
		}); err != nil {
			t.Fatal(err)
		}
	}
	setCover(1)
	assertUndoCoverage(t, review("2", "1"), undocoverage.Of(undocoverage.RestoresFileContents(2),
		undocoverage.RestoresValues(1, undocoverage.UnitCover), undocoverage.RemovesAdded(1, undocoverage.UnitCover)))
	setCover(nil)
	if _, id, err := run(map[string]any{"plan_token": plan.PlanToken, "shape": "crop"}); err == nil || id != "" {
		t.Fatalf("accepted unreviewed inputs: %v %q", err, id)
	}
	if err := os.WriteFile(second, []byte("externally changed"), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, id, err := run(map[string]any{"plan_token": plan.PlanToken}); progress.ErrorCode(err) != "file_cover_plan_stale" || id != "" || guarded != 0 {
		t.Fatalf("changed file was not rejected before history: %v %q guard %d", err, id, guarded)
	}
	plan = review("2", "1")
	parameters := map[string]any{"plan_token": plan.PlanToken}
	written, id, err := run(parameters)
	if err != nil || id == "" || guarded != 1 {
		t.Fatalf("write %v history %q guard %d", err, id, guarded)
	}
	result := written.(*track.FileCoverResult)
	if result.Succeeded != 2 || result.Failed != 0 || !slices.Equal(result.TrackIDs, []int64{2, 1}) {
		t.Fatalf("unexpected receipt: %+v", result)
	}
	if _, replayID, err := run(parameters); progress.ErrorCode(err) != "file_cover_plan_stale" || replayID != "" || guarded != 1 {
		t.Fatalf("replayed review: %v %q guard %d", err, replayID, guarded)
	}
	countCovers := func() int {
		t.Helper()
		count, err := s.database(ctx, func(d *sql.DB) (any, error) {
			var count int
			err := d.QueryRowContext(ctx, "SELECT count(*) FROM Track WHERE albumArtId > 0").Scan(&count)
			return count, err
		})
		if err != nil {
			t.Fatal(err)
		}
		return count.(int)
	}
	for _, path := range []string{first, second} {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != "new cover" {
			t.Fatalf("file at original path = %q, %v", data, err)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o640 {
			t.Fatalf("file mode changed: %v %v", info, err)
		}
	}
	if got := countCovers(); got != 2 {
		t.Fatalf("set %d library covers, want 2", got)
	}
	if _, err := history.Undo(ctx, lib, id, history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{first: "original", second: "externally changed"} {
		if data, err := os.ReadFile(path); err != nil || string(data) != want {
			t.Fatalf("undo restored %q, %v, want %q", data, err, want)
		}
	}
	if got := countCovers(); got != 0 {
		t.Fatalf("undo left %d library covers", got)
	}
}
