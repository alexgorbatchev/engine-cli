package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/systemcheck"
	"github.com/alexgorbatchev/engine-cli/internal/track"
)

func TestFileTagCommitFailureKeepsAnHTTPRecoveryReceipt(t *testing.T) {
	s, lib := testAPI(t)
	ctx := t.Context()
	path := filepath.Join(lib, "song.mp3")
	if err := os.WriteFile(path, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Exec("PRAGMA journal_mode=DELETE"); err != nil {
		t.Fatal(err)
	}
	s.config.CheckSystem = func(context.Context, []string) (*systemcheck.Report, error) {
		return &systemcheck.Report{Checks: map[string]systemcheck.Result{systemcheck.EngineDesktop: {Status: "ok", Running: new(false)}}}, nil
	}
	// Hold a reader after the write started, so the UPDATE can run while its
	// SQLite COMMIT cannot obtain the exclusive lock.
	var reader *sql.Tx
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
		tx, err := d.BeginTx(ctx, nil)
		if err != nil {
			return nil, err
		}
		reader = tx
		var title string
		if err := reader.QueryRowContext(ctx, "SELECT title FROM Track WHERE id=1").Scan(&title); err != nil {
			return nil, err
		}
		output := filepath.Join(args[slices.Index(args, "--out-dir")+1], "tagged.mp3")
		if err := os.WriteFile(output, []byte("tagged"), 0o600); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"status": "success", "results": []map[string]any{{"status": "success", "output_file": output}}})
	}
	edits := `"edits":[{"identifier":"1","title":"After"}]`
	review, _, err := s.RunOperation(ctx, "track.tags.edit", json.RawMessage(`{`+edits+`,"dry_run":true}`))
	if err != nil {
		t.Fatal(err)
	}
	post := requestAPI(t, s, http.MethodPost, "/v1/operations/track.tags.edit", `{`+edits+`,"plan_token":"`+review.(*track.TagEditPlan).PlanToken+`"}`)
	if post.Code != http.StatusAccepted {
		t.Fatalf("submit status %d: %s", post.Code, post.Body)
	}
	var accepted Job
	if err := json.Unmarshal(post.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}
	job := awaitAPIJob(t, s, accepted.ID)
	if reader != nil {
		_ = reader.Rollback()
	}
	failure, _ := job["error"].(map[string]any)
	result, _ := job["result"].(map[string]any)
	id, _ := job["history_id"].(string)
	progress, _ := job["progress"].(map[string]any)
	if job["state"] != "failed" || failure["code"] != history.RecoveryRequiredCode || id == "" ||
		result["failed"] != float64(1) || progress["files_written"] != float64(0) {
		t.Fatalf("incomplete publication job = %+v", job)
	}
	dryRun := runAPIJob(t, s, "library.undo", `{"id":"`+id+`","dry_run":true}`)
	plan, _ := dryRun["result"].(map[string]any)
	token, _ := plan["plan_token"].(string)
	if dryRun["state"] != "succeeded" || token == "" {
		t.Fatalf("recovery review = %+v", dryRun)
	}
	recovered := runAPIJob(t, s, "library.undo", `{"id":"`+id+`","force":true,"plan_token":"`+token+`"}`)
	data, err := os.ReadFile(path)
	if recovered["state"] != "succeeded" || err != nil || string(data) != "original" {
		t.Fatalf("recovery = %+v; audio = %q, error = %v", recovered, data, err)
	}
}
