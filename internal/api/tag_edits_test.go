package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/systemcheck"
	"github.com/alexgorbatchev/engine-cli/internal/track"
)

func TestTagEditReviewsAsAReadAndWritesTheReviewOnce(t *testing.T) {
	s, lib := testAPI(t)
	ctx := context.Background()
	path := filepath.Join(lib, "song.mp3")
	if err := os.WriteFile(path, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.config.ToolRunner = func(_ context.Context, tool string, args ...string) ([]byte, error) {
		switch tool {
		case "ffmpeg":
			return []byte("SHA256=same"), nil
		case "ffprobe":
			return []byte(`{"format":{"tags":{"title":"After"}},"streams":[{"codec_type":"audio","codec_name":"mp3"}]}`), nil
		}
		if slices.Contains(args, "inspect") {
			return []byte(`{"status":"success","results":[{"status":"success","inspection":{"title":"Before","artist":"Artist"}}]}`), nil
		}
		output := filepath.Join(args[slices.Index(args, "--out-dir")+1], "tagged.mp3")
		if err := os.WriteFile(output, []byte("tagged"), 0o600); err != nil {
			t.Fatal(err)
		}
		return json.Marshal(map[string]any{"status": "success", "results": []map[string]any{{"status": "success", "output_file": output}}})
	}
	guarded := 0
	s.config.CheckSystem = func(context.Context, []string) (*systemcheck.Report, error) {
		guarded++
		return &systemcheck.Report{Checks: map[string]systemcheck.Result{systemcheck.EngineDesktop: {Status: "ok", Running: new(false)}}}, nil
	}
	edits := `"edits":[{"identifier":"1","title":"After","artist":"Artist"}]`
	review, id, err := s.RunOperation(ctx, "track.tags.edit", json.RawMessage(`{`+edits+`,"dry_run":true}`))
	if err != nil || id != "" || guarded != 0 {
		t.Fatalf("review %v history %q guard calls %d", err, id, guarded)
	}
	plan := review.(*track.TagEditPlan)
	if plan.ChangedFields != 1 || plan.Files[0].Changes[0].After != "After" {
		t.Fatalf("plan %+v", plan)
	}
	_, id, err = s.RunOperation(ctx, "track.tags.edit", json.RawMessage(`{`+edits+`,"plan_token":"`+plan.PlanToken+`"}`))
	if err != nil || id == "" || guarded != 1 {
		t.Fatalf("write %v history %q guard calls %d", err, id, guarded)
	}
	title := func() string {
		value, err := s.database(ctx, func(d *sql.DB) (any, error) {
			var title string
			return title, d.QueryRow(`SELECT title FROM Track WHERE id=1`).Scan(&title)
		})
		if err != nil {
			t.Fatal(err)
		}
		return value.(string)
	}
	if data, _ := os.ReadFile(path); string(data) != "tagged" || title() != "After" {
		t.Fatalf("file %q title %q", data, title())
	}
	if _, err := history.Undo(ctx, lib, id, history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); string(data) != "original" || title() != "Curated title" {
		t.Fatalf("undo file %q title %q", data, title())
	}
	if _, _, err := s.RunOperation(ctx, "track.tags.edit", json.RawMessage(`{"edits":[]}`)); err == nil {
		t.Fatal("accepted an empty edit")
	}
	// Taking the file's title into track info is the same reviewed write, and one undo restores it.
	takes := `"edits":[{"identifier":"1","take":["title"]}]`
	review, _, err = s.RunOperation(ctx, "track.tags.edit", json.RawMessage(`{`+takes+`,"dry_run":true}`))
	if err != nil {
		t.Fatal(err)
	}
	plan = review.(*track.TagEditPlan)
	if plan.ChangedTracks != 1 || plan.Files[0].TrackChanges[0] != (track.TagChange{Field: "title", Before: "Curated title", After: "Before"}) {
		t.Fatalf("take plan %+v", plan)
	}
	written, id, err := s.RunOperation(ctx, "track.tags.edit", json.RawMessage(`{`+takes+`,"plan_token":"`+plan.PlanToken+`"}`))
	if err != nil || id == "" || title() != "Before" {
		t.Fatalf("take %v history %q title %q", err, id, title())
	}
	// The write lists the track that only took its value, apart from any written file.
	if files := written.(*track.TagEditResult).Files; len(files) != 1 || len(files[0].Changes) != 0 || !slices.Equal(files[0].TrackChanges, plan.Files[0].TrackChanges) {
		t.Fatalf("take files %+v", files)
	}
	if data, _ := os.ReadFile(path); string(data) != "original" {
		t.Fatalf("taking a value wrote the file: %q", data)
	}
	if _, err := history.Undo(ctx, lib, id, history.UndoOptions{}); err != nil || title() != "Curated title" {
		t.Fatalf("undo take %v title %q", err, title())
	}
}

// A job can fail after the taken values committed: history cannot store the
// library's state after the write. The result still says they were saved, the
// history entry stays pending, and recovering it restores the earlier values.
func TestTagEditFailingAfterItsTrackInfoCommitsReportsItSaved(t *testing.T) {
	s, lib := testAPI(t)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(lib, "song.mp3"), []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	blocked := false
	s.config.ToolRunner = func(_ context.Context, tool string, args ...string) ([]byte, error) {
		// The write's own history entry exists once it has captured the library.
		// A file where its after-image belongs makes that capture fail.
		pending, err := filepath.Glob(filepath.Join(lib, ".engine-cli", "history", "*", "before"))
		if err != nil {
			t.Fatal(err)
		}
		for _, before := range pending {
			if err := os.WriteFile(filepath.Join(filepath.Dir(before), "after"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			blocked = true
		}
		return []byte(`{"status":"success","results":[{"status":"success","inspection":{"title":"From the file"}}]}`), nil
	}
	s.config.CheckSystem = func(context.Context, []string) (*systemcheck.Report, error) {
		return &systemcheck.Report{Checks: map[string]systemcheck.Result{systemcheck.EngineDesktop: {Status: "ok", Running: new(false)}}}, nil
	}
	title := func() string {
		value, err := s.database(ctx, func(d *sql.DB) (any, error) {
			var title string
			return title, d.QueryRow(`SELECT title FROM Track WHERE id=1`).Scan(&title)
		})
		if err != nil {
			t.Fatal(err)
		}
		return value.(string)
	}
	takes := `"edits":[{"identifier":"1","take":["title"]}]`
	review, _, err := s.RunOperation(ctx, "track.tags.edit", json.RawMessage(`{`+takes+`,"dry_run":true}`))
	if err != nil || blocked {
		t.Fatalf("review %v, history blocked %v", err, blocked)
	}
	w := requestAPI(t, s, http.MethodPost, "/v1/operations/track.tags.edit", `{`+takes+`,"plan_token":"`+review.(*track.TagEditPlan).PlanToken+`"}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("submit status=%d body=%s", w.Code, w.Body)
	}
	var accepted struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}
	job := awaitAPIJob(t, s, accepted.ID)
	id, _ := job["history_id"].(string)
	if !blocked || job["state"] != "failed" || id == "" {
		t.Fatalf("history blocked %v, job %+v", blocked, job)
	}
	encoded, err := json.Marshal(job["result"])
	if err != nil {
		t.Fatal(err)
	}
	var result track.TagEditResult
	if err := json.Unmarshal(encoded, &result); err != nil {
		t.Fatal(err)
	}
	saved := []track.TagChange{{Field: "title", Before: "Curated title", After: "From the file"}}
	if !result.TrackInfoCommitted || result.UpdatedTracks != 1 || len(result.Files) != 1 || !slices.Equal(result.Files[0].TrackChanges, saved) {
		t.Fatalf("result %s", encoded)
	}
	if got := title(); got != "From the file" {
		t.Fatalf("the library holds %q", got)
	}
	entries, err := history.List(lib)
	if err != nil || len(entries) != 1 || entries[0].ID != id || entries[0].State != "pending" {
		t.Fatalf("history %+v %v", entries, err)
	}
	if _, err := history.Undo(ctx, lib, id, history.UndoOptions{Force: true}); err != nil || title() != "Curated title" {
		t.Fatalf("recovery %v title %q", err, title())
	}
}
