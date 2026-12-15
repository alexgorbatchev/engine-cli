package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/systemcheck"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

func TestAPIBatchDuplicateMergeDryRunAndApply(t *testing.T) {
	s, lib := testDuplicateAPI(t)

	// Verify catalog publishes groups limit of 200.
	w := requestAPI(t, s, http.MethodGet, "/v1/operations", "")
	if w.Code != http.StatusOK {
		t.Fatalf("operations status=%d", w.Code)
	}
	var catalog []operation
	if err := json.Unmarshal(w.Body.Bytes(), &catalog); err != nil {
		t.Fatal(err)
	}
	foundLimit := false
	for _, op := range catalog {
		if op.Name == "track.duplicate.merge" && op.Limits["groups"] == 200 {
			foundLimit = true
		}
	}
	if !foundLimit {
		t.Fatalf("track.duplicate.merge catalog missing groups limit 200")
	}

	// Desktop running: dry run succeeds (read effect), apply is refused!
	running := true
	s.config.CheckSystem = func(context.Context, []string) (*systemcheck.Report, error) {
		return &systemcheck.Report{Checks: map[string]systemcheck.Result{
			systemcheck.EngineDesktop: {Status: "ok", Running: &running, PIDs: []int{42}},
		}}, nil
	}
	dryRun := runAPIJob(t, s, "track.duplicate.merge", `{"groups":[{"keep":1,"remove":[2]}],"dry_run":true}`)
	plan := dryRun["result"].(map[string]any)
	token, _ := plan["plan_token"].(string)
	if token == "" || plan["can_apply"] != true || plan["tracks_removed"] != float64(1) {
		t.Fatalf("unexpected dry run plan: %+v", plan)
	}
	assertUndoCoverage(t, plan, undocoverage.Of(undocoverage.RestoresRemoved(1, undocoverage.UnitTrack), undocoverage.RestoresValues(1, undocoverage.UnitTrack)))
	if merge := plan["undo_coverage"].(map[string]any); merge["automatic_backup"] != true || merge["single_undo_record"] != true || merge["files_remain_on_disk"] != true || merge["group_count"] != float64(1) {
		t.Fatalf("merge coverage lost its own fields: %+v", merge)
	}

	// dry_run + plan_token rejected at bind time.
	bad := requestAPI(t, s, http.MethodPost, "/v1/operations/track.duplicate.merge", `{"groups":[{"keep":1,"remove":[2]}],"dry_run":true,"plan_token":"x"}`)
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for dry_run+plan_token, got %d", bad.Code)
	}

	// Apply while Desktop runs fails with engine_desktop_running.
	blockedID := submitAPIJob(t, s, "track.duplicate.merge", `{"groups":[{"keep":1,"remove":[2]}],"plan_token":"`+token+`"}`)
	blocked := awaitAPIJob(t, s, blockedID)
	if blocked["state"] != "failed" || blocked["error"].(map[string]any)["code"] != "engine_desktop_running" {
		t.Fatalf("expected desktop refusal, got %+v", blocked)
	}

	// Close Desktop -> apply succeeds and records history + plan_token.
	s.config.CheckSystem = desktopClosed
	applied := runAPIJob(t, s, "track.duplicate.merge", `{"groups":[{"keep":1,"remove":[2]}],"plan_token":"`+token+`"}`)
	res := applied["result"].(map[string]any)
	if res["merged_count"] != float64(1) || applied["history_id"] == "" {
		t.Fatalf("unexpected batch apply: %+v", applied)
	}

	// Plan status reports applied.
	status := runAPIJob(t, s, "library.undo.status", `{"plan_token":"`+token+`"}`)
	if status["result"].(map[string]any)["state"] != "applied" {
		t.Fatalf("expected plan status applied, got %+v", status)
	}

	// Re-submitting same token returns duplicate_merge_plan_applied.
	againID := submitAPIJob(t, s, "track.duplicate.merge", `{"groups":[{"keep":1,"remove":[2]}],"plan_token":"`+token+`"}`)
	again := awaitAPIJob(t, s, againID)
	if again["state"] != "failed" || again["error"].(map[string]any)["code"] != "duplicate_merge_plan_applied" {
		t.Fatalf("expected duplicate_merge_plan_applied, got %+v", again)
	}

	// Undo restores the removed track.
	runAPIJob(t, s, "library.undo", `{"id":"`+applied["history_id"].(string)+`"}`)
	listed := runAPIJob(t, s, "track.duplicate.list", `{}`)
	if len(listed["result"].([]any)) != 1 {
		t.Fatalf("expected restored duplicate group after undo: %+v", listed)
	}

	// Verify track.duplicate.scan refuses missing FFmpeg with tool_unavailable.
	if err := os.WriteFile(filepath.Join(lib, "one.mp3"), []byte("audio-data"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	scanID := submitAPIJob(t, s, "track.duplicate.scan", `{"ids":[1]}`)
	scanJob := awaitAPIJob(t, s, scanID)
	if scanJob["state"] != "failed" || scanJob["error"].(map[string]any)["code"] != "tool_unavailable" {
		t.Fatalf("expected tool_unavailable on scan without ffmpeg, got %+v", scanJob)
	}
}

func TestAPIToolsInspectIncludesEngineFFmpegProbe(t *testing.T) {
	s := sharedDependencyAPI(t, func(context.Context, string, []string) ([]byte, error) {
		return nil, nil
	})
	s.config.FFmpegProbe = func(context.Context) acquire.DependencyContext {
		return acquire.DependencyContext{
			Tool:           "engine-cli",
			Installed:      false,
			MinimumVersion: "4.0",
			Satisfied:      false,
			ErrorCode:      "tool_unavailable",
		}
	}
	for _, op := range s.toolOperations() {
		s.operations[op.Name] = op
	}
	result, _, err := s.RunOperation(t.Context(), "tools.inspect", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	report := result.(*acquire.ToolsInspection)
	found := false
	for _, dep := range report.Dependencies {
		if dep.Name == "ffmpeg" {
			found = true
			if dep.Satisfied || dep.ErrorCode != "tool_unavailable" {
				t.Fatalf("unexpected ffmpeg dep: %+v", dep)
			}
		}
	}
	if !found {
		t.Fatalf("ffmpeg dependency missing from tools.inspect: %+v", report.Dependencies)
	}
}
