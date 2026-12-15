package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/analysis"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/intake"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/staging"
	"github.com/alexgorbatchev/engine-cli/internal/systemcheck"
	"github.com/alexgorbatchev/engine-cli/internal/testaudio"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

// reviewedIntake queues one file, waits until it is staged and returns its reviewed import parameters.
func reviewedIntake(t *testing.T, s *Server, lib, pcm string) (*intake.Service, int64, map[string]any) {
	t.Helper()
	s.intake.quiet = 0
	t.Setenv("FAKE_PCM", pcm)
	source := filepath.Join(t.TempDir(), "incoming.wav")
	testaudio.Write(t, source)
	runAPIJob(t, s, "intake.enqueue", string(mustJSON(t, intakePaths{Paths: []string{source}})))
	id := readAPIIntake(t, s).Items[0].ID
	service, err := s.intake.open(lib, false)
	if err != nil {
		t.Fatal(err)
	}
	waitIntakeItem(t, service, id, "staged")
	value, _, err := s.RunOperation(t.Context(), "intake.import.review", mustJSON(t, map[string]any{"id": id}))
	if err != nil {
		t.Fatal(err)
	}
	assertUndoCoverage(t, value, undocoverage.Of(undocoverage.RemovesAdded(1, undocoverage.UnitTrack), undocoverage.DeletesCreatedFiles(1), undocoverage.RestoresDeletedFiles(1)))
	return service, id, map[string]any{"id": id, "plan_token": value.(*staging.ImportReview).PlanToken}
}

func beatFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "beat.pcm")
	beatPCM(t, path)
	return path
}

func savedGrids(t *testing.T, d *sql.DB, trackID int64) int {
	t.Helper()
	var grids int
	if err := d.QueryRow("SELECT count(*) FROM PerformanceData WHERE trackId=? AND length(beatData)>0", trackID).Scan(&grids); err != nil {
		t.Fatal(err)
	}
	return grids
}

// undoIntakeImport proves that one Undo reverses the import with whatever analysis wrote.
func undoIntakeImport(t *testing.T, s *Server, lib string, d *sql.DB, id int64, historyID string) {
	t.Helper()
	// The queue may still hold History to reconcile this receipt, and List refuses to wait for it.
	if err := history.ObserveEntries(t.Context(), lib, func(_ context.Context, entries []history.Entry) error {
		if len(entries) != 1 || entries[0].ID != historyID || entries[0].State != "complete" {
			t.Errorf("import and analysis need one complete undo record %q: %+v", historyID, entries)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	runAPIJob(t, s, "library.undo", string(mustJSON(t, undoParams{ID: historyID})))
	var tracks int
	if err := d.QueryRow("SELECT count(*) FROM Track WHERE id>2").Scan(&tracks); err != nil || tracks != 0 {
		t.Fatalf("undo kept the imported track: %d %v", tracks, err)
	}
	reopened, err := s.intake.open(lib, false)
	if err != nil {
		t.Fatal(err)
	}
	waitIntakeItem(t, reopened, id, "cancelled")
}

func TestIntakeImportAnalyzesItsTrack(t *testing.T) {
	s, lib, d := nativeAPI(t)
	service, id, params := reviewedIntake(t, s, lib, beatFile(t))
	params["analyze"], params["bpm_range"] = true, "58-115"
	job := runAPIJob(t, s, "intake.import", string(mustJSON(t, params)))
	receipt := job["result"].(map[string]any)
	trackID := int64(receipt["track_id"].(float64))
	analyzed, ok := receipt["analysis"].(map[string]any)
	if !ok || int64(analyzed["track_id"].(float64)) != trackID {
		t.Fatalf("receipt=%+v", receipt)
	}
	for _, name := range []string{"bpm", "key", "grid"} {
		if analyzed[name].(map[string]any)["status"] != "written" {
			t.Fatalf("%s=%+v", name, analyzed[name])
		}
	}
	if bpm := analyzed["bpm"].(map[string]any)["bpm"].(float64); math.Abs(bpm-62.5) > 0.05 {
		t.Fatalf("range ignored: %v", bpm)
	}
	if bpm, key := storedTempo(t, d, int(trackID)); bpm != 63 || key != 1 {
		t.Fatalf("stored bpm=%d key=%d", bpm, key)
	}
	if savedGrids(t, d, trackID) != 1 {
		t.Fatal("no beat grid was saved")
	}
	waitIntakeItem(t, service, id, "imported")
	undoIntakeImport(t, s, lib, d, id, job["history_id"].(string))
}

func TestIntakeImportLeavesItsTrackUnanalyzedWithoutTheOption(t *testing.T) {
	for name, options := range map[string]map[string]any{"omitted": {}, "off": {"analyze": false}} {
		t.Run(name, func(t *testing.T) {
			s, lib, d := nativeAPI(t)
			service, id, params := reviewedIntake(t, s, lib, beatFile(t))
			for key, value := range options {
				params[key] = value
			}
			receipt := runAPIJob(t, s, "intake.import", string(mustJSON(t, params)))["result"].(map[string]any)
			if _, ok := receipt["analysis"]; ok {
				t.Fatalf("analysis ran without being requested: %+v", receipt)
			}
			if savedGrids(t, d, int64(receipt["track_id"].(float64))) != 0 {
				t.Fatal("a beat grid was saved without analysis")
			}
			waitIntakeItem(t, service, id, "imported")
		})
	}
}

func TestIntakeImportValidatesAnalysisOptions(t *testing.T) {
	s, _, _ := nativeAPI(t)
	for operation, body := range map[string]string{
		"intake.import":        `{"id":1,"plan_token":"x","bpm_range":"88-175"}`,
		"intake.import.review": `{"id":1,"analyze":true}`,
	} {
		if w := requestAPI(t, s, http.MethodPost, "/v1/operations/"+operation, body); w.Code != http.StatusBadRequest {
			t.Fatalf("%s accepted %s: %d", operation, body, w.Code)
		}
	}
	if w := requestAPI(t, s, http.MethodPost, "/v1/operations/intake.import", `{"id":1,"plan_token":"x","analyze":true,"bpm_range":"1-2"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown range: %d", w.Code)
	}
}

func TestIntakeImportReportsItsAnalysisFailureInTheReceipt(t *testing.T) {
	s, lib, d := nativeAPI(t)
	silent := filepath.Join(t.TempDir(), "silent.pcm")
	if err := os.WriteFile(silent, make([]byte, 4*30*analysis.SampleRate), 0o644); err != nil {
		t.Fatal(err)
	}
	service, id, params := reviewedIntake(t, s, lib, silent)
	params["analyze"] = true
	job := runAPIJob(t, s, "intake.import", string(mustJSON(t, params)))
	grid := job["result"].(map[string]any)["analysis"].(map[string]any)["grid"].(map[string]any)
	if grid["status"] != "failed" || grid["error"].(map[string]any)["code"] != "no_beat" {
		t.Fatalf("grid=%+v", grid)
	}
	waitIntakeItem(t, service, id, "imported")
	undoIntakeImport(t, s, lib, d, id, job["history_id"].(string))
}

// An import whose analysis stopped early is still a committed import: the job says it stopped, and the receipt, the
// queue and Undo all keep the track.
func TestIntakeImportSurvivesStoppedAnalysis(t *testing.T) {
	for name, test := range map[string]struct {
		state, code string
		stop        func(s *Server, jobID string) (*systemcheck.Report, error)
	}{
		"Desktop starts":  {"failed", "engine_desktop_running", func(*Server, string) (*systemcheck.Report, error) { return desktopRunning(), nil }},
		"Desktop unknown": {"failed", "engine_desktop_unknown", func(*Server, string) (*systemcheck.Report, error) { return &systemcheck.Report{}, nil }},
		// Any other failure has its own code, so clients can tell it from a History that did not finish.
		"write refused": {"failed", "analysis_failed", func(*Server, string) (*systemcheck.Report, error) {
			return nil, &progress.Error{Code: progress.LibraryBusyCode, Cause: errors.New("busy")}
		}},
		"cancelled": {"cancelled", "cancelled", func(s *Server, jobID string) (*systemcheck.Report, error) {
			requestAPI(t, s, http.MethodPost, "/v1/jobs/"+jobID+"/cancel", "")
			return desktopClosed(t.Context(), nil)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s, lib, d := nativeAPI(t)
			service, id, params := reviewedIntake(t, s, lib, beatFile(t))
			params["analyze"] = true
			var checks atomic.Int32
			jobID := make(chan string, 1)
			s.config.CheckSystem = func(ctx context.Context, names []string) (*systemcheck.Report, error) {
				// The import's own check passes; the second precedes the analysis write.
				if checks.Add(1) == 2 {
					return test.stop(s, <-jobID)
				}
				return desktopClosed(ctx, names)
			}
			submitted := submitAPIJob(t, s, "intake.import", string(mustJSON(t, params)))
			jobID <- submitted
			job := awaitAPIJob(t, s, submitted)
			if job["state"] != test.state || job["error"].(map[string]any)["code"] != test.code {
				t.Fatalf("job=%+v", job)
			}
			receipt, ok := job["result"].(map[string]any)
			if !ok || receipt["track_id"] == nil || receipt["analysis"] != nil || receipt["history_id"] != job["history_id"] {
				t.Fatalf("stopped analysis lost the import receipt: %+v", job)
			}
			if savedGrids(t, d, int64(receipt["track_id"].(float64))) != 0 {
				t.Fatal("stopped analysis wrote a beat grid")
			}
			waitIntakeItem(t, service, id, "imported")
			view := readAPIIntake(t, s)
			if view.Control.Paused || view.WorkerErrorCode != "" || view.RecoveryErrorCode != "" {
				t.Fatalf("stopped analysis suspended the queue: %+v", view)
			}
			s.config.CheckSystem = desktopClosed
			undoIntakeImport(t, s, lib, d, id, job["history_id"].(string))
		})
	}
}

// A stopped analysis never hides a History that did not finish: that import still needs recovery.
func TestIntakeImportReportsUnresolvedHistoryOverStoppedAnalysis(t *testing.T) {
	s, lib, _ := nativeAPI(t)
	_, id, params := reviewedIntake(t, s, lib, beatFile(t))
	params["analyze"] = true
	var checks atomic.Int32
	s.config.CheckSystem = func(ctx context.Context, names []string) (*systemcheck.Report, error) {
		if checks.Add(1) != 2 {
			return desktopClosed(ctx, names)
		}
		before, err := filepath.Glob(filepath.Join(lib, ".engine-cli", "history", "*", "before"))
		if err != nil || len(before) != 1 {
			t.Errorf("before=%v err=%v", before, err)
			return desktopRunning(), nil
		}
		// The after-image needs this path as a folder.
		if err := os.WriteFile(filepath.Join(filepath.Dir(before[0]), "after"), nil, 0o600); err != nil {
			t.Error(err)
		}
		return desktopRunning(), nil
	}
	job := awaitAPIJob(t, s, submitAPIJob(t, s, "intake.import", string(mustJSON(t, params))))
	if job["state"] != "failed" || job["error"].(map[string]any)["code"] != "operation_failed" {
		t.Fatalf("job=%+v", job)
	}
	if receipt, ok := job["result"].(map[string]any); !ok || receipt["history_id"] != job["history_id"] {
		t.Fatalf("unresolved import lost its receipt: %+v", job)
	}
	view := readAPIIntake(t, s)
	if view.Items[0].ID != id || view.Items[0].Status != "importing" {
		t.Fatalf("unresolved import was settled: %+v", view)
	}
}

// A refused import is not a stopped analysis: nothing is imported and no receipt is reported.
func TestIntakeImportRefusalNeverAnalyzes(t *testing.T) {
	s, lib, d := nativeAPI(t)
	_, id, params := reviewedIntake(t, s, lib, beatFile(t))
	params["analyze"], params["plan_token"] = true, "stale"
	job := awaitAPIJob(t, s, submitAPIJob(t, s, "intake.import", string(mustJSON(t, params))))
	if job["state"] != "failed" || job["result"] != nil || job["error"].(map[string]any)["code"] != "staging_import_stale" {
		t.Fatalf("job=%+v", job)
	}
	var tracks int
	if err := d.QueryRow("SELECT count(*) FROM Track WHERE id>2").Scan(&tracks); err != nil || tracks != 0 {
		t.Fatalf("refused import added a track: %d %v", tracks, err)
	}
	if view := readAPIIntake(t, s); view.Items[0].ID != id || view.Items[0].Status != "staged" {
		t.Fatalf("refused import changed its item: %+v", view.Items)
	}
}

func desktopRunning() *systemcheck.Report {
	return &systemcheck.Report{Checks: map[string]systemcheck.Result{systemcheck.EngineDesktop: {Status: "ok", Running: new(true)}}}
}

func TestIntakeImportNamesItsAnalysisWhileItRuns(t *testing.T) {
	s, lib, _ := nativeAPI(t)
	_, _, params := reviewedIntake(t, s, lib, beatFile(t))
	params["analyze"] = true
	bin, release := t.TempDir(), filepath.Join(t.TempDir(), "release")
	script := "#!/bin/sh\nwhile [ ! -f \"$RELEASE_DECODER\" ]; do sleep 0.01; done\ncat \"$FAKE_PCM\"\n"
	if err := os.WriteFile(filepath.Join(bin, "ffmpeg"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RELEASE_DECODER", release)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	open := func() { _ = os.WriteFile(release, nil, 0o600) }
	t.Cleanup(open)
	id := submitAPIJob(t, s, "intake.import", string(mustJSON(t, params)))
	var job Job
	for deadline := time.Now().Add(30 * time.Second); job.Progress.Phase != "analyze"; time.Sleep(time.Millisecond) {
		w := requestAPI(t, s, http.MethodGet, "/v1/jobs/"+id, "")
		if err := json.Unmarshal(w.Body.Bytes(), &job); err != nil {
			t.Fatal(err)
		}
		if terminal(job.State) || time.Now().After(deadline) {
			t.Fatalf("the running analysis was never named: %+v", job)
		}
	}
	// The decoder is still held, so the analysis is what runs now.
	if job.State != "running" || job.Progress.Percent != 50 {
		t.Fatalf("job=%+v", job)
	}
	open()
	if job := awaitAPIJob(t, s, id); job["state"] != "succeeded" {
		t.Fatalf("job=%+v", job)
	}
}

func TestIntakeImportAnalysisFillsTheSecondHalfOfProgress(t *testing.T) {
	s, lib, _ := nativeAPI(t)
	_, _, params := reviewedIntake(t, s, lib, beatFile(t))
	params["analyze"] = true
	job := runAPIJob(t, s, "intake.import", string(mustJSON(t, params)))
	w := requestAPI(t, s, http.MethodGet, "/v1/jobs/"+job["id"].(string)+"/events", "")
	last, analyses := -1.0, 0
	for line := range strings.SplitSeq(w.Body.String(), "\n") {
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		var event struct {
			Type    string  `json:"type"`
			Phase   string  `json:"phase"`
			Percent float64 `json:"percent"`
		}
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			t.Fatal(err)
		}
		if event.Percent < last {
			t.Fatalf("progress went backwards: %v after %v", event.Percent, last)
		}
		last = event.Percent
		if event.Phase == "analyze" {
			analyses++
			if event.Percent < 50 {
				t.Fatalf("analysis event=%+v", event)
			}
		}
	}
	if analyses != 2 || last != 100 {
		t.Fatalf("analyses=%d last=%v", analyses, last)
	}
}
