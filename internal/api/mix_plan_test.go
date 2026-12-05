package api

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/staging"
	"github.com/alexgorbatchev/engine-cli/internal/systemcheck"
)

func TestMixPlanRetainsReviewedTracksAndSource(t *testing.T) {
	s, lib := testAPI(t)
	database, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec("UPDATE Track SET length=200 WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	s.config.CheckSystem = func(context.Context, []string) (*systemcheck.Report, error) {
		t.Fatal("mix preview checked for permission to write the collection")
		return nil, nil
	}
	calls := 0
	s.config.ToolRunner = func(_ context.Context, tool string, args ...string) ([]byte, error) {
		calls++
		if tool != "fetch-mix" || !slices.Contains(args, "--dry-run") || slices.Contains(args, "--out-dir") || slices.Contains(args, "--auto-install") {
			t.Fatalf("unexpected mix preview %s %v", tool, args)
		}
		if slices.Contains(args, "--list-candidates") {
			return []byte(`{"status":"candidates","candidates":[{"title":"Harbour Sessions","url":"https://www.example.test/mix"}]}`), nil
		}
		if !slices.Contains(args, "https://www.example.test/mix") {
			t.Fatalf("missing reviewed candidate: %v", args)
		}
		return []byte(`{"status":"preview","title":"Harbour Sessions","source_url":"https://www.example.test/mix","tracks":[
			{"index":1,"artist":"# Artist","title":"Curated title","timestamp":"00:45","duration":201,"status":"planned","output_file":"ignored"},
			{"index":2,"artist":"Artist","title":"Curated title (Edit)","status":"planned"},
			{"index":3,"title":"ID ?","status":"planned"}]}`), nil
	}
	for _, op := range s.acquisitionOperations() {
		s.operations[op.Name] = op
	}
	ctx := t.Context()
	candidates, historyID, err := s.RunOperation(ctx, "mix.candidates", json.RawMessage(`{"query":"Mix"}`))
	if err != nil || historyID != "" {
		t.Fatalf("mix candidates: %q %v", historyID, err)
	}
	selection := candidates.(map[string]any)["selection_token"].(string)
	params := func(query string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"query":%q,"with_plan":true,"selection_token":%q,"candidate_url":"https://www.example.test/mix"}`, query, selection))
	}
	if _, _, err := s.RunOperation(ctx, "mix.inspect", params("Other mix")); progress.ErrorCode(err) != "selection_mismatch" || calls != 1 {
		t.Fatalf("incompatible selection: %v after %d tool calls", err, calls)
	}
	value, historyID, err := s.RunOperation(ctx, "mix.inspect", params("Mix"))
	if err != nil || historyID != "" {
		t.Fatalf("mix preview: %q %v", historyID, err)
	}
	var report struct {
		Tracks    []mixPlanTrack `json:"tracks"`
		Source    mixPlanSource  `json:"source"`
		PlanToken string         `json:"plan_token"`
	}
	if err := json.Unmarshal(mustJSON(t, value), &report); err != nil {
		t.Fatal(err)
	}
	if report.Source.Site != "example.test" || report.Source.Title != "Harbour Sessions" || len(report.Tracks) != 3 || report.PlanToken == "" {
		t.Fatalf("mix preview: %+v", report)
	}
	first, second, third := report.Tracks[0], report.Tracks[1], report.Tracks[2]
	if first.Artist != "Artist" || first.Timestamp != "00:45" || first.OutputFile != "" || len(first.Matches) != 1 || first.Matches[0].Kind != "exact" || first.Matches[0].TrackID != 1 ||
		len(second.Matches) != 1 || second.Matches[0].Kind != "possible" || !third.Unidentified || len(third.Matches) != 0 {
		t.Fatalf("preview rows: %+v", report.Tracks)
	}
	service := s.acquisitionService()
	request, plan, err := service.MixPlan(ctx, report.PlanToken)
	if err != nil || request.Query != "Mix" || request.Options.CandidateURL != report.Source.URL || len(plan.Tracks) != 3 || calls != 2 {
		t.Fatalf("saved plan: %+v, %+v, %v after %d tool calls", request, plan, err, calls)
	}
	if items, err := staging.New(lib).List(ctx); err != nil || len(items) != 0 {
		t.Fatalf("preview produced staged items: %+v %v", items, err)
	}
	if _, _, err := service.MixPlan(ctx, selection); progress.ErrorCode(err) != "mix_fetch_plan_stale" {
		t.Fatalf("candidate token used as a plan: %v", err)
	}
	old := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(filepath.Join(lib, ".engine-cli", "acquisition-selections", report.PlanToken+".json"), old, old); err != nil {
		t.Fatal(err)
	}
	if _, _, err := service.MixPlan(ctx, report.PlanToken); progress.ErrorCode(err) != "mix_fetch_plan_stale" {
		t.Fatalf("expired plan remained usable: %v", err)
	}
}

func TestMixPlanUnavailableHasStableCode(t *testing.T) {
	s, _ := testAPI(t)
	for _, body := range []string{
		`{"status":"preview","tracks":[]}`,
		`{"status":"error","error":"could not extract any tracks from the tracklist page"}`,
		`{"status":"preview","tracks":[{"index":1,"title":"One"},{"index":1,"title":"Two"}]}`,
	} {
		s.config.ToolRunner = func(context.Context, string, ...string) ([]byte, error) {
			return []byte(body), nil
		}
		if _, _, err := s.RunOperation(t.Context(), "mix.inspect", json.RawMessage(`{"query":"Mix","with_plan":true}`)); progress.ErrorCode(err) != "mix_tracklist_unavailable" {
			t.Fatalf("preview %s: %v", body, err)
		}
	}
}
