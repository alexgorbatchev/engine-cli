package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/systemcheck"
	"github.com/alexgorbatchev/engine-cli/internal/track"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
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
	assertUndoCoverage(t, plan, undocoverage.Of(undocoverage.RestoresFileContents(1)))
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
	assertUndoCoverage(t, plan, undocoverage.Of(undocoverage.RestoresValues(1, undocoverage.UnitTrack)))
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

func TestStopTagEditFinishesActiveFileAndKeepsUndo(t *testing.T) {
	s, lib := testAPI(t)
	ctx := t.Context()
	names := []string{"song.mp3", "failed.mp3", "active.mp3", "untouched.mp3"}
	if _, err := s.database(ctx, func(d *sql.DB) (any, error) {
		return d.ExecContext(ctx, `INSERT INTO Track(id,title,path) VALUES
			(2,'Curated title','failed.mp3'),(3,'Curated title','active.mp3'),(4,'Curated title','untouched.mp3')`)
	}); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(lib, name), []byte("original"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	active, finish := make(chan context.Context, 1), make(chan struct{})
	s.config.ToolRunner = func(ctx context.Context, tool string, args ...string) ([]byte, error) {
		switch tool {
		case "ffmpeg":
			return []byte("SHA256=same"), nil
		case "ffprobe":
			return []byte(`{"format":{"tags":{"title":"After"}},"streams":[{"codec_type":"audio","codec_name":"mp3"}]}`), nil
		}
		if slices.Contains(args, "inspect") {
			return []byte(`{"status":"success","results":[{"status":"success","inspection":{"title":"Before"}}]}`), nil
		}
		target := args[slices.Index(args, "--progress-target")+1]
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", strings.TrimPrefix(target, "tcp://"))
		if err != nil {
			return nil, err
		}
		defer conn.Close()
		if _, err := io.WriteString(conn, "{\"type\":\"progress\",\"percent\":50}\n"); err != nil {
			return nil, err
		}
		switch filepath.Base(args[len(args)-1]) {
		case "failed.mp3":
			return nil, errors.New("tagging failed")
		case "active.mp3":
			active <- ctx
			select {
			case <-finish:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		output := filepath.Join(args[slices.Index(args, "--out-dir")+1], "tagged.mp3")
		if err := os.WriteFile(output, []byte("tagged"), 0o600); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"status": "success", "results": []map[string]any{{"status": "success", "output_file": output}}})
	}

	edits := `"edits":[{"identifier":"1","title":"After"},{"identifier":"2","title":"After"},{"identifier":"3","title":"After"},{"identifier":"4","title":"After"}]`
	review, _, err := s.RunOperation(ctx, "track.tags.edit", json.RawMessage(`{`+edits+`,"dry_run":true}`))
	if err != nil {
		t.Fatal(err)
	}
	plan := review.(*track.TagEditPlan)
	w := requestAPI(t, s, http.MethodPost, "/v1/operations/track.tags.edit", `{`+edits+`,"plan_token":"`+plan.PlanToken+`"}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("submit status=%d body=%s", w.Code, w.Body)
	}
	var accepted Job
	if err := json.Unmarshal(w.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}
	var activeCtx context.Context
	deadline, ok := t.Deadline()
	if !ok {
		deadline = time.Now().Add(time.Minute)
	}
	waitCtx, stopWait := context.WithDeadline(ctx, deadline.Add(-jobReportMargin))
	defer stopWait()
	select {
	case activeCtx = <-active:
	case <-waitCtx.Done():
		t.Fatalf("the third file did not start: %v", waitCtx.Err())
	}
	w = requestAPI(t, s, http.MethodPost, "/v1/jobs/"+accepted.ID+"/cancel", "")
	if w.Code != http.StatusAccepted {
		t.Fatalf("stop status=%d body=%s", w.Code, w.Body)
	}
	if err := activeCtx.Err(); err != nil {
		t.Errorf("Stop canceled the still-active file: %v", err)
	}
	var stopping struct {
		State         string `json:"state"`
		StopRequested bool   `json:"stop_requested"`
		Progress      struct {
			FilesWritten *int `json:"files_written"`
			Processed    int  `json:"processed"`
			Total        int  `json:"total"`
		} `json:"progress"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &stopping); err != nil {
		t.Fatal(err)
	}
	if stopping.State != "running" || !stopping.StopRequested || stopping.Progress.FilesWritten == nil ||
		*stopping.Progress.FilesWritten != 1 || stopping.Progress.Processed != 2 || stopping.Progress.Total != 4 {
		t.Errorf("expected one confirmed write while Stop is pending: %s", w.Body)
	}
	close(finish)

	job := awaitAPIJob(t, s, accepted.ID)
	result, _ := job["result"].(map[string]any)
	historyID, _ := job["history_id"].(string)
	if job["state"] != "cancelled" || job["stop_requested"] != nil || result["succeeded"] != float64(2) || result["failed"] != float64(1) || historyID == "" {
		t.Fatalf("expected a partial stop with Undo, got %+v", job)
	}
	if progress, _ := job["progress"].(map[string]any); progress["files_written"] != float64(2) {
		t.Errorf("expected two confirmed writes after Stop, got %+v", progress)
	}
	for _, name := range names {
		want := "original"
		if name == "song.mp3" || name == "active.mp3" {
			want = "tagged"
		}
		if data, err := os.ReadFile(filepath.Join(lib, name)); err != nil || string(data) != want {
			t.Fatalf("%s after Stop = %q, %v; want %q", name, data, err, want)
		}
	}
	if _, err := history.Undo(ctx, lib, historyID, history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if data, err := os.ReadFile(filepath.Join(lib, name)); err != nil || string(data) != "original" {
			t.Fatalf("%s after Undo = %q, %v", name, data, err)
		}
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
