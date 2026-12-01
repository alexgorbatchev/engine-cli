package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/analysis"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/intake"
	"github.com/alexgorbatchev/engine-cli/internal/staging"
	"github.com/alexgorbatchev/engine-cli/internal/systemcheck"
	"github.com/alexgorbatchev/engine-cli/internal/testaudio"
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
	entries, err := history.List(lib)
	if err != nil || len(entries) != 1 || entries[0].ID != historyID {
		t.Fatalf("import and analysis need one undo record %q: %+v %v", historyID, entries, err)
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
	desktopRunning := &systemcheck.Report{Checks: map[string]systemcheck.Result{systemcheck.EngineDesktop: {Status: "ok", Running: new(true)}}}
	for name, test := range map[string]struct {
		state, code string
		stop        func(s *Server, jobID string) *systemcheck.Report
	}{
		"Desktop starts": {"failed", "engine_desktop_running", func(*Server, string) *systemcheck.Report { return desktopRunning }},
		"cancelled": {"cancelled", "cancelled", func(s *Server, jobID string) *systemcheck.Report {
			requestAPI(t, s, http.MethodPost, "/v1/jobs/"+jobID+"/cancel", "")
			return nil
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
					if report := test.stop(s, <-jobID); report != nil {
						return report, nil
					}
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
			Total   int     `json:"total"`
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
			if event.Percent < 50 || event.Total != 1 {
				t.Fatalf("analysis event=%+v", event)
			}
		}
	}
	if analyses != 1 || last != 100 {
		t.Fatalf("analyses=%d last=%v", analyses, last)
	}
}
