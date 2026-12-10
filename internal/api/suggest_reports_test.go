package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/db"
)

func TestAIHarnessInspectOperation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake agent-ask script")
	}
	s, _ := testAPI(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "agent-ask"), []byte("#!/bin/sh\nif [ \"$1\" = --version ]; then echo 2.1.0; exit; fi\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	s.config.HarnessProbe = func(_ context.Context, id string) acquire.HarnessObservation {
		if id == "codex" {
			return acquire.HarnessObservation{Installed: true, Version: "0.98.0", SignedIn: true}
		}
		return acquire.HarnessObservation{Installed: false}
	}
	job := runAPIJob(t, s, "ai.harness.inspect", `{}`)
	result := job["result"].(map[string]any)
	if result["agent_ask_satisfied"] != true {
		t.Fatalf("expected agent_ask_satisfied=true: %+v", result)
	}
	harnesses := result["harnesses"].([]any)
	if len(harnesses) != 2 {
		t.Fatalf("expected 2 harnesses: %+v", harnesses)
	}
	codex := harnesses[0].(map[string]any)
	claude := harnesses[1].(map[string]any)
	if codex["id"] != "codex" || codex["ready"] != true || claude["id"] != "claude" || claude["status"] != "not_installed" {
		t.Fatalf("unexpected harnesses: %+v", harnesses)
	}
}

func TestSavedSuggestionReportsSurviveEvictionAndHydrateBatchReview(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake agent-ask script")
	}
	s, lib := testAPI(t)
	d, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE Track SET title='Delphine Moss - Hollow Voltage', artist='Delphine Moss', filename='Delphine Moss - Hollow Voltage.mp3' WHERE id=1;
		INSERT INTO Track(id,title,artist,filename) VALUES(2,'Second Track','Artist Two','second.mp3')`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	script := `#!/bin/sh
if [ "$1" = --version ]; then echo 2.0.0; exit; fi
input=$(cat)
case "$input" in
  *'"id":2'*)
    printf '{"harness":"codex","output_kind":"json","output":{"items":[{"id":2,"title":"Second Track Fixed","artist":"Artist Two","reason":"Fixed track 2."}]}}'
    ;;
  *)
    printf '{"harness":"codex","output_kind":"json","output":{"items":[{"id":1,"title":"Hollow Voltage","artist":"Delphine Moss","reason":"Removed duplicated artist prefix."}]}}'
    ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "agent-ask"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	// Chunk 1 creates a saved report with total_tracks=2.
	firstJob := runAPIJob(t, s, "track.suggest", `{"tracks":["1"],"harness":"codex","scope_label":"Club Sets","total_tracks":2}`)
	firstResult := firstJob["result"].(map[string]any)
	reportID := firstResult["report_id"].(string)
	if reportID == "" {
		t.Fatalf("expected report_id in result: %+v", firstResult)
	}

	// Chunk 2 appends track 2 into the same report_id.
	_ = runAPIJob(t, s, "track.suggest", `{"tracks":["2"],"harness":"codex","report_id":"`+reportID+`","total_tracks":2}`)

	// Evict in-memory jobs well beyond maxJobs (128).
	for range 135 {
		_ = runAPIJob(t, s, "playlist.list", `{}`)
	}
	if w := requestAPI(t, s, http.MethodGet, "/v1/jobs/"+firstJob["id"].(string), ""); w.Code != http.StatusNotFound {
		t.Fatalf("expected original job to be evicted, got %d", w.Code)
	}

	// Saved report still exists in suggestion.list and suggestion.get!
	listJob := runAPIJob(t, s, "suggestion.list", `{}`)
	reports := listJob["result"].(map[string]any)["reports"].([]any)
	if len(reports) != 1 || reports[0].(map[string]any)["id"] != reportID || reports[0].(map[string]any)["scope_label"] != "Club Sets" {
		t.Fatalf("unexpected suggestion.list: %+v", reports)
	}
	getJob := runAPIJob(t, s, "suggestion.get", `{"id":"`+reportID+`"}`)
	saved := getJob["result"].(map[string]any)
	if saved["processed"] != float64(2) || saved["proposal_count"] != float64(2) {
		t.Fatalf("unexpected suggestion.get: %+v", saved)
	}

	// Edit track 1's artist manually after the suggestion to trigger edited_since!
	d, err = db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE Track SET artist='Delphine Moss & Kell' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	// Dry-run track.batch.update with report_id automatically detects edited_since on track 1!
	planBody, _ := json.Marshal(map[string]any{
		"report_id": reportID,
		"dry_run":   true,
		"tracks": []map[string]any{
			{"identifier": "1", "fields": map[string]any{"title": "Hollow Voltage"}},
			{"identifier": "2", "fields": map[string]any{"title": "Second Track Fixed"}},
		},
		"exclude": []string{"1"},
	})
	planJob := runAPIJob(t, s, "track.batch.update", string(planBody))
	plan := planJob["result"].(map[string]any)
	planTracks := plan["tracks"].([]any)
	t1 := planTracks[0].(map[string]any)
	t2 := planTracks[1].(map[string]any)
	if t1["suggestion_state"] != "edited_since" || t1["excluded"] != true {
		t.Fatalf("expected track 1 edited_since & excluded: %+v", t1)
	}
	if t2["suggestion_state"] != "pending" || plan["changed_tracks"] != float64(1) {
		t.Fatalf("expected track 2 pending: %+v", plan)
	}

	// Apply track 2 with plan_token and history_source -> one undo record; re-plan marks track 2 already_applied!
	applyBody, _ := json.Marshal(map[string]any{
		"report_id":      reportID,
		"plan_token":     plan["plan_token"],
		"history_source": "AI cleanup · Club Sets",
		"tracks": []map[string]any{
			{"identifier": "1", "fields": map[string]any{"title": "Hollow Voltage"}},
			{"identifier": "2", "fields": map[string]any{"title": "Second Track Fixed"}},
		},
		"exclude": []string{"1"},
	})
	applyJob := runAPIJob(t, s, "track.batch.update", string(applyBody))
	if applyJob["history_id"] == nil {
		t.Fatalf("expected history_id on apply: %+v", applyJob)
	}

	replanJob := runAPIJob(t, s, "track.batch.update", string(planBody))
	replanT2 := replanJob["result"].(map[string]any)["tracks"].([]any)[1].(map[string]any)
	if replanT2["suggestion_state"] != "already_applied" {
		t.Fatalf("expected track 2 already_applied after apply: %+v", replanT2)
	}

	// Dismiss hides the report from suggestion.list.
	_ = runAPIJob(t, s, "suggestion.dismiss", `{"id":"`+reportID+`"}`)
	afterDismiss := runAPIJob(t, s, "suggestion.list", `{}`)
	if len(afterDismiss["result"].(map[string]any)["reports"].([]any)) != 0 {
		t.Fatalf("expected empty list after dismiss: %+v", afterDismiss)
	}

	// Missing report returns not_found.
	missingJob := awaitAPIJob(t, s, submitAPIJob(t, s, "suggestion.get", `{"id":"missing"}`))
	if missingJob["error"].(map[string]any)["code"] != "not_found" {
		t.Fatalf("expected not_found: %+v", missingJob)
	}
	missingDismiss := awaitAPIJob(t, s, submitAPIJob(t, s, "suggestion.dismiss", `{"id":"missing"}`))
	if missingDismiss["error"].(map[string]any)["code"] != "not_found" {
		t.Fatalf("expected not_found on dismiss: %+v", missingDismiss)
	}
	missingBatch := awaitAPIJob(t, s, submitAPIJob(t, s, "track.batch.update", `{"report_id":"missing","dry_run":true,"tracks":[{"identifier":"1","fields":{"title":"X"}}]}`))
	if missingBatch["error"].(map[string]any)["code"] != "not_found" {
		t.Fatalf("expected not_found on batch update with missing report: %+v", missingBatch)
	}
}
