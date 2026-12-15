package api

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/systemcheck"
	"github.com/alexgorbatchev/engine-cli/internal/track"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

func TestBatchTransformAPIProtectionUndoAndKeepAsWritten(t *testing.T) {
	s, root := testAPI(t)
	s.config.NoBackup = false
	d, err := db.Open(filepath.Join(root, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Exec(`
		UPDATE Track SET title='IN HELL (Original Mix)', artist='RAO & KELL' WHERE id=1;
		INSERT INTO Track(id,title,artist,path) VALUES(2,'NIGHT MARKET (Original Mix)','RAO & KELL','two.mp3');
	`); err != nil {
		t.Fatal(err)
	}

	// Invalid regex returns metadata_find_pattern_invalid
	w := requestAPI(t, s, http.MethodPost, "/v1/operations/track.batch.transform",
		`{"library":true,"steps":[{"kind":"find_replace","fields":["title"],"find":"(","replacement":"","mode":"regex"}],"dry_run":true}`)
	if w.Code != http.StatusBadRequest || !jsonContainsErrorCode(w.Body.Bytes(), track.FindPatternInvalidCode) {
		t.Fatalf("expected invalid pattern code, got %d %s", w.Code, w.Body)
	}

	// Dry run succeeds even while Engine DJ Desktop is running
	s.config.CheckSystem = func(context.Context, []string) (*systemcheck.Report, error) {
		return &systemcheck.Report{Checks: map[string]systemcheck.Result{systemcheck.EngineDesktop: {Status: "ok", Running: new(true)}}}, nil
	}
	empty := ""
	opts := track.BatchTransformOptions{
		Library: true,
		Steps: []track.TransformStep{
			{Kind: "find_replace", Fields: []string{"title"}, Find: "(Original Mix)", Replacement: &empty, Mode: "literal", TrimSpaces: true},
			{Kind: "capitalize", Fields: []string{"title", "artist"}, Recipe: "fix_case"},
		},
		KeepAsWrittenAdd: []string{"RAO & KELL"},
		DryRun:           true,
	}
	raw, _ := json.Marshal(opts)
	res, histID, err := s.RunOperation(t.Context(), "track.batch.transform", raw)
	if err != nil || histID != "" {
		t.Fatalf("dry run failed: histID=%q err=%v", histID, err)
	}
	plan := res.(*track.MetadataTransformPlan)
	if !plan.CanApply || plan.ChangedTracks != 2 || len(plan.KeptAsWritten) != 2 {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	assertUndoCoverage(t, plan, undocoverage.Of(undocoverage.RestoresValues(2, undocoverage.UnitTrack), undocoverage.RestoresValues(1, undocoverage.UnitValue)))

	// Apply is blocked while Desktop is running
	opts.DryRun = false
	opts.PlanToken = plan.PlanToken
	raw, _ = json.Marshal(opts)
	if _, _, err := s.RunOperation(t.Context(), "track.batch.transform", raw); progress.ErrorCode(err) != "engine_desktop_running" {
		t.Fatalf("expected desktop running refusal, got %v", err)
	}

	// Desktop closes -> apply commits BOTH DB changes and keep-as-written.json under ONE undo record
	s.config.CheckSystem = func(context.Context, []string) (*systemcheck.Report, error) {
		return &systemcheck.Report{Checks: map[string]systemcheck.Result{systemcheck.EngineDesktop: {Status: "ok", Running: new(false)}}}, nil
	}
	applyRes, histID, err := s.RunOperation(t.Context(), "track.batch.transform", raw)
	if err != nil || histID == "" {
		t.Fatalf("apply failed: histID=%q err=%v", histID, err)
	}
	applied := applyRes.(*track.MetadataTransformResult)
	if len(applied.TrackIDs) != 2 || len(applied.KeepAsWrittenAdded) != 1 {
		t.Fatalf("unexpected apply result: %+v", applied)
	}

	// Stale token rejected after apply
	if _, _, err := s.RunOperation(t.Context(), "track.batch.transform", raw); progress.ErrorCode(err) != "metadata_transform_stale" {
		t.Fatalf("expected stale token, got %v", err)
	}

	// Verify saved DB + keep-as-written
	var title1, artist1 string
	_ = d.QueryRow("SELECT title, artist FROM Track WHERE id=1").Scan(&title1, &artist1)
	if title1 != "In Hell" || artist1 != "RAO & KELL" {
		t.Fatalf("after apply got %q / %q", title1, artist1)
	}
	kept, err := track.ReadKeepAsWritten(t.Context(), root)
	if err != nil || len(kept) != 1 || kept[0] != "RAO & KELL" {
		t.Fatalf("keep-as-written=%v err=%v", kept, err)
	}

	// One Undo restores BOTH track metadata AND removes keep-as-written.json!
	if _, err := history.Undo(t.Context(), root, histID, history.UndoOptions{}); err != nil {
		t.Fatalf("undo failed: %v", err)
	}
	_ = d.QueryRow("SELECT title, artist FROM Track WHERE id=1").Scan(&title1, &artist1)
	if title1 != "IN HELL (Original Mix)" || artist1 != "RAO & KELL" {
		t.Fatalf("after undo got %q / %q", title1, artist1)
	}
	kept, err = track.ReadKeepAsWritten(t.Context(), root)
	if err != nil || len(kept) != 0 {
		t.Fatalf("keep-as-written after undo=%v err=%v", kept, err)
	}
}

func jsonContainsErrorCode(body []byte, want string) bool {
	var payload struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	return json.Unmarshal(body, &payload) == nil && payload.Error.Code == want
}
