package api

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/analysis"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/staging"
	"github.com/alexgorbatchev/engine-cli/internal/systemcheck"
	"github.com/alexgorbatchev/engine-cli/internal/testaudio"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

// installFakeDecoder makes ffmpeg stream the PCM sidecar of the requested file, or FAKE_PCM for files without one,
// and ffprobe report a 44.1 kHz stream.
func installFakeDecoder(t *testing.T) {
	t.Helper()
	probe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("NATIVE_FFPROBE", probe)
	bin := t.TempDir()
	scripts := map[string]string{
		"ffmpeg":  "#!/bin/sh\nwhile [ \"$1\" != \"-i\" ]; do shift; done\nif [ -f \"${2#file:}.pcm\" ]; then cat \"${2#file:}.pcm\"; elif [ -n \"$FAKE_PCM\" ]; then cat \"$FAKE_PCM\"; else exit 1; fi\n",
		"ffprobe": "#!/bin/sh\nfor arg do\nif [ \"$arg\" = '-show_frames' ]; then exec \"$NATIVE_FFPROBE\" \"$@\"; fi\ndone\necho '{\"streams\":[{\"sample_rate\":\"44100\"}],\"format\":{\"duration\":\"40\"}}'\n",
	}
	for name, script := range scripts {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// beatPCM renders 40 seconds of 125 BPM kicks under a sustained A minor chord as raw float samples.
func beatPCM(t *testing.T, path string) {
	t.Helper()
	samples := make([]byte, 4*40*analysis.SampleRate)
	for i := range len(samples) / 4 {
		x := float64(i) / analysis.SampleRate
		since := math.Mod(x, 0.48)
		v := 0.6*math.Exp(-since*18)*math.Sin(2*math.Pi*(50+90*math.Exp(-since*30))*since) +
			0.03*(math.Sin(2*math.Pi*220*x)+math.Sin(2*math.Pi*261.63*x)+math.Sin(2*math.Pi*329.63*x))
		binary.LittleEndian.PutUint32(samples[4*i:], math.Float32bits(float32(v)))
	}
	if err := os.WriteFile(path, samples, 0o644); err != nil {
		t.Fatal(err)
	}
}

// nativeAPI serves a native-schema library with two analyzable tracks.
func nativeAPI(t *testing.T) (*Server, string, *sql.DB) {
	t.Helper()
	installFakeDecoder(t)
	lib := t.TempDir()
	if _, err := db.CreateLibrary(context.Background(), lib); err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	for _, name := range []string{"one.mp3", "two.mp3"} {
		testaudio.Write(t, filepath.Join(lib, name))
		beatPCM(t, filepath.Join(lib, name+".pcm"))
	}
	if _, err := d.Exec("INSERT INTO Track(id, path, filename, length, bpm, bpmAnalyzed, key) VALUES(1, 'one.mp3', 'one.mp3', 40, 90, 90, 4), (2, 'two.mp3', 'two.mp3', 40, 90, 90, 4)"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	s, err := New(Config{LibraryDir: lib, NoBackup: true, CheckSystem: desktopClosed})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, lib, d
}

func desktopClosed(context.Context, []string) (*systemcheck.Report, error) {
	return &systemcheck.Report{Checks: map[string]systemcheck.Result{systemcheck.EngineDesktop: {Status: "ok", Running: new(false)}}}, nil
}

func storedTempo(t *testing.T, d *sql.DB, id int) (int64, int64) {
	t.Helper()
	var bpm, key int64
	if err := d.QueryRow("SELECT bpm, key FROM Track WHERE id=?", id).Scan(&bpm, &key); err != nil {
		t.Fatal(err)
	}
	return bpm, key
}

func TestTrackAnalyzeWritesUndoableResults(t *testing.T) {
	s, lib, d := nativeAPI(t)
	job := runAPIJob(t, s, "track.analyze", `{"identifiers":["1"],"bpm":true,"key":true,"grid":true}`)
	result := job["result"].(map[string]any)["tracks"].([]any)[0].(map[string]any)
	if result["bpm"].(map[string]any)["status"] != "written" || result["grid"].(map[string]any)["status"] != "written" || result["key"].(map[string]any)["key"] != 1.0 {
		t.Fatalf("result=%+v", result)
	}
	if bpm, key := storedTempo(t, d, 1); bpm != 125 || key != 1 {
		t.Fatalf("bpm=%d key=%d", bpm, key)
	}
	grid := requestAPI(t, s, http.MethodGet, "/v1/tracks/1/beatgrid", "")
	if grid.Code != http.StatusOK || !strings.Contains(grid.Body.String(), `"sampleRate":44100`) {
		t.Fatalf("grid=%d %s", grid.Code, grid.Body)
	}
	if _, err := history.Undo(context.Background(), lib, job["history_id"].(string), history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	if bpm, key := storedTempo(t, d, 1); bpm != 90 || key != 4 {
		t.Fatalf("undo left bpm=%d key=%d", bpm, key)
	}
	if w := requestAPI(t, s, http.MethodGet, "/v1/tracks/1/beatgrid", ""); w.Body.String() != "{\"grid\":null}\n" {
		t.Fatalf("undo left grid %s", w.Body)
	}
}

func TestTrackAnalyzePreviewReportsReplacementWithoutDecodingOrWriting(t *testing.T) {
	s, lib, d := nativeAPI(t)
	if _, err := d.Exec("UPDATE Track SET key=-1 WHERE id=1; UPDATE Track SET isBeatGridLocked=1 WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	s.config.CheckSystem = func(context.Context, []string) (*systemcheck.Report, error) {
		return &systemcheck.Report{Checks: map[string]systemcheck.Result{systemcheck.EngineDesktop: {Status: "ok", Running: new(true)}}}, nil
	}
	t.Setenv("PATH", t.TempDir())
	job := runAPIJob(t, s, "track.analyze", `{"identifiers":["1","2","1"],"bpm":true,"key":true,"grid":true,"missing_only":true,"dry_run":true}`)
	tracks := job["result"].(map[string]any)["tracks"].([]any)
	if len(tracks) != 2 {
		t.Fatalf("tracks=%+v", tracks)
	}
	first := tracks[0].(map[string]any)
	if first["track_id"] != 1.0 || first["replaces_bpm"] != true ||
		first["before"].(map[string]any)["bpm"] != 90.0 ||
		first["bpm"].(map[string]any)["status"] != "kept" ||
		first["key"].(map[string]any)["status"] != "planned" ||
		first["grid"].(map[string]any)["status"] != "planned" {
		t.Fatalf("grid replacement=%+v", first)
	}
	second := tracks[1].(map[string]any)
	if second["track_id"] != 2.0 || second["replaces_bpm"] != nil ||
		second["key"].(map[string]any)["status"] != "kept" ||
		second["grid"].(map[string]any)["status"] != "locked" {
		t.Fatalf("locked grid=%+v", second)
	}
	assertUndoCoverage(t, job["result"], undocoverage.Of(undocoverage.RestoresValues(1, undocoverage.UnitTrack)))
	if bpm, key := storedTempo(t, d, 1); bpm != 90 || key != -1 {
		t.Fatalf("preview wrote bpm=%d key=%d", bpm, key)
	}
	if grid := requestAPI(t, s, http.MethodGet, "/v1/tracks/1/beatgrid", ""); grid.Body.String() != "{\"grid\":null}\n" {
		t.Fatalf("preview wrote grid %s", grid.Body)
	}
	if entries, err := history.List(lib); err != nil || len(entries) != 0 || job["history_id"] != nil {
		t.Fatalf("preview history: %+v / %v, job=%+v", entries, err, job)
	}
}

func TestTrackAnalyzeRefusesChangedReviewAndAppliesFreshReview(t *testing.T) {
	s, _, d := nativeAPI(t)
	review := func() string {
		job := runAPIJob(t, s, "track.analyze", `{"identifiers":["1"],"key":true,"dry_run":true}`)
		return job["result"].(map[string]any)["plan_token"].(string)
	}
	apply := func(token string) map[string]any {
		request := fmt.Sprintf(`{"identifiers":["1"],"key":true,"plan_token":%q}`, token)
		return awaitAPIJob(t, s, submitAPIJob(t, s, "track.analyze", request))
	}
	token := review()
	if _, err := d.Exec("UPDATE Track SET key=8 WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	stale := apply(token)
	if stale["error"].(map[string]any)["code"] != "track_analyze_plan_stale" || stale["history_id"] != nil {
		t.Fatalf("stale review=%+v", stale)
	}
	if _, key := storedTempo(t, d, 1); key != 8 {
		t.Fatalf("stale review wrote key=%d", key)
	}
	fresh := apply(review())
	if fresh["history_id"] == nil {
		t.Fatalf("reviewed write=%+v", fresh)
	}
	if _, key := storedTempo(t, d, 1); key != 1 {
		t.Fatalf("reviewed write key=%d", key)
	}
}

func TestTrackAnalyzeRechecksDesktopBeforeEachTrack(t *testing.T) {
	s, lib, d := nativeAPI(t)
	var checks atomic.Int32
	s.config.CheckSystem = func(ctx context.Context, names []string) (*systemcheck.Report, error) {
		// The job's own check and the first track's write pass; Desktop then starts.
		if checks.Add(1) > 2 {
			return &systemcheck.Report{Checks: map[string]systemcheck.Result{systemcheck.EngineDesktop: {Status: "ok", Running: new(true)}}}, nil
		}
		return desktopClosed(ctx, names)
	}
	job := awaitAPIJob(t, s, submitAPIJob(t, s, "track.analyze", `{"identifiers":["1","2"],"bpm":true}`))
	if job["error"].(map[string]any)["code"] != "engine_desktop_running" {
		t.Fatalf("job=%+v", job)
	}
	first, _ := storedTempo(t, d, 1)
	second, _ := storedTempo(t, d, 2)
	if first+second != 125+90 {
		t.Fatalf("exactly one track should be written: %d %d", first, second)
	}
	entries, err := history.List(lib)
	if err != nil || len(entries) != 1 {
		t.Fatalf("the partial write must keep its undo record: %v %v", entries, err)
	}
}

func TestTrackAnalyzeValidatesParameters(t *testing.T) {
	s, _, _ := nativeAPI(t)
	for _, body := range []string{`{"identifiers":["1"]}`, `{"identifiers":["1"],"bpm":true,"bpm_range":"10-20"}`, `{"identifiers":[],"bpm":true}`} {
		if w := requestAPI(t, s, http.MethodPost, "/v1/operations/track.analyze", body); w.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body)
		}
	}
}

func TestGridEditsPreviewAndSaveUndoably(t *testing.T) {
	s, lib, d := nativeAPI(t)
	if w := requestAPI(t, s, http.MethodPost, "/v1/tracks/1/beatgrid/edits", `{"edit":"shift","seconds":0.01}`); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "beatgrid_missing") {
		t.Fatalf("missing grid: %d %s", w.Code, w.Body)
	}
	runAPIJob(t, s, "track.analyze", `{"identifiers":["1"],"grid":true}`)
	saved := requestAPI(t, s, http.MethodGet, "/v1/tracks/1/beatgrid", "").Body.String()
	for body, code := range map[string]string{
		`not json`:                           "beatgrid_edit_invalid",
		`{"edit":"warp"}`:                    "beatgrid_edit_invalid",
		`{"edit":"tempo","bpm":400}`:         "beatgrid_tempo_range",
		`{"edit":"shift","seconds":1,"x":1}`: "beatgrid_edit_invalid",
	} {
		if w := requestAPI(t, s, http.MethodPost, "/v1/tracks/1/beatgrid/edits", body); w.Code < 400 || !strings.Contains(w.Body.String(), code) {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	preview := requestAPI(t, s, http.MethodPost, "/v1/tracks/1/beatgrid/edits", `{"edit":"tempo","bpm":126}`)
	if preview.Code != http.StatusOK {
		t.Fatalf("preview=%d %s", preview.Code, preview.Body)
	}
	var edited struct {
		Grid struct {
			BPM     float64           `json:"bpm"`
			Anchors []json.RawMessage `json:"anchors"`
		} `json:"grid"`
	}
	if err := json.Unmarshal(preview.Body.Bytes(), &edited); err != nil || math.Abs(edited.Grid.BPM-126) > 1e-6 {
		t.Fatalf("preview=%s err=%v", preview.Body, err)
	}
	// Previews never write; chained edits start from the supplied draft.
	if requestAPI(t, s, http.MethodGet, "/v1/tracks/1/beatgrid", "").Body.String() != saved {
		t.Fatal("preview changed the saved grid")
	}
	anchors, _ := json.Marshal(edited.Grid.Anchors)
	chained := requestAPI(t, s, http.MethodPost, "/v1/tracks/1/beatgrid/edits", fmt.Sprintf(`{"anchors":%s,"edit":"scale","factor":0.5}`, anchors))
	if !strings.Contains(chained.Body.String(), `"bpm":63`) {
		t.Fatalf("chained=%s", chained.Body)
	}
	job := runAPIJob(t, s, "track.grid.update", fmt.Sprintf(`{"identifier":"1","anchors":%s}`, anchors))
	if bpm, _ := storedTempo(t, d, 1); bpm != 126 {
		t.Fatalf("saved bpm=%d", bpm)
	}
	reset := requestAPI(t, s, http.MethodPost, "/v1/tracks/1/beatgrid/edits", `{"edit":"reset"}`)
	if !strings.Contains(reset.Body.String(), `"bpm":125`) {
		t.Fatalf("reset=%s", reset.Body)
	}
	if _, err := history.Undo(context.Background(), lib, job["history_id"].(string), history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	if requestAPI(t, s, http.MethodGet, "/v1/tracks/1/beatgrid", "").Body.String() != saved {
		t.Fatal("undo did not restore the analyzed grid")
	}
	failed := awaitAPIJob(t, s, submitAPIJob(t, s, "track.grid.update", `{"identifier":"1","anchors":[{"sample":0,"beat":0,"beatsUntilNext":1},{"sample":10,"beat":1}]}`))
	if failed["error"].(map[string]any)["code"] != "beatgrid_tempo_range" {
		t.Fatalf("failed=%+v", failed)
	}
	missing := awaitAPIJob(t, s, submitAPIJob(t, s, "track.grid.update", `{"identifier":"99","anchors":[{"sample":0,"beat":0,"beatsUntilNext":1},{"sample":22050,"beat":1}]}`))
	if missing["error"].(map[string]any)["code"] != "not_found" {
		t.Fatalf("missing=%+v", missing)
	}
	if w := requestAPI(t, s, http.MethodPost, "/v1/operations/track.grid.update", `{"identifier":"1","anchors":[]}`); w.Code != http.StatusBadRequest {
		t.Fatalf("empty anchors: %d", w.Code)
	}
}

func TestImportsAnalyzeAddedTracks(t *testing.T) {
	s, lib, d := nativeAPI(t)
	source := filepath.Join(t.TempDir(), "new.mp3")
	testaudio.Write(t, source)
	beatPCM(t, source+".pcm")
	added := runAPIJob(t, s, "track.add", fmt.Sprintf(`{"paths":[%q],"analyze":true}`, source))
	item := added["result"].([]any)[0].(map[string]any)
	analyzed := item["analysis"].(map[string]any)
	if analyzed["grid"].(map[string]any)["status"] != "written" || analyzed["key"].(map[string]any)["status"] != "written" {
		t.Fatalf("added=%+v", item)
	}
	if bpm, key := storedTempo(t, d, int(item["track_id"].(float64))); bpm != 125 || key != 1 {
		t.Fatalf("bpm=%d key=%d", bpm, key)
	}
	plain := runAPIJob(t, s, "track.add", fmt.Sprintf(`{"paths":[%q]}`, filepath.Join(lib, "two.mp3")))
	if _, ok := plain["result"].([]any)[0].(map[string]any)["analysis"]; ok {
		t.Fatalf("analysis ran without being requested: %+v", plain)
	}
	if w := requestAPI(t, s, http.MethodPost, "/v1/operations/track.add", `{"paths":["x"],"bpm_range":"88-175"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("range without analysis: %d", w.Code)
	}

	t.Setenv("FAKE_PCM", source+".pcm")
	store := staging.New(lib)
	ctx := context.Background()
	staged, err := store.Create(ctx, staging.Item{Kind: "track", Title: "Staged", Artist: "Artist", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := store.Directory(ctx, staged.ID)
	if err != nil {
		t.Fatal(err)
	}
	testaudio.Write(t, filepath.Join(dir, "audio.mp3"))
	staged.AudioPath = staged.ID + "/audio.mp3"
	if err := store.Update(ctx, *staged); err != nil {
		t.Fatal(err)
	}
	imported := runAPIJob(t, s, "staging.import", fmt.Sprintf(`{"ids":[%q],"analyze":true,"bpm_range":"58-115"}`, staged.ID))
	entry := imported["result"].(map[string]any)["imported"].([]any)[0].(map[string]any)
	if bpm := entry["analysis"].(map[string]any)["bpm"].(map[string]any)["bpm"].(float64); math.Abs(bpm-62.5) > 0.05 {
		t.Fatalf("imported=%+v", entry)
	}
}

func TestFetchMixAnalyzesImportedTracks(t *testing.T) {
	s, lib, d := nativeAPI(t)
	t.Setenv("FAKE_PCM", filepath.Join(lib, "one.mp3.pcm"))
	metadata := testaudio.Metadata(`{"format":{"tags":{"title":"Imported mix track"}},"streams":[]}`)
	s.config.ToolRunner = func(ctx context.Context, tool string, args ...string) ([]byte, error) {
		if tool == "ffprobe" {
			return metadata(ctx, tool, args...)
		}
		index := slices.Index(args, "--out-dir")
		target := slices.Index(args, "--progress-target")
		if tool != "fetch-mix" || index < 0 || target < 0 {
			return nil, fmt.Errorf("unexpected tool %s %v", tool, args)
		}
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", strings.TrimPrefix(args[target+1], "tcp://"))
		if err != nil {
			return nil, err
		}
		if err := conn.Close(); err != nil {
			return nil, err
		}
		output := filepath.Join(args[index+1], "download.mp3")
		testaudio.Write(t, output)
		return fmt.Appendf(nil, `{"status":"success","title":"Mix","tracks":[{"index":1,"title":"Song","status":"completed","output_file":%q}]}`, output), nil
	}
	for _, op := range s.acquisitionOperations() {
		s.operations[op.Name] = op
	}
	job := runAPIJob(t, s, "mix.fetch", `{"query":"Mix","import":true,"analyze":true}`)
	report := job["result"].(map[string]any)["import"].(map[string]any)
	entries := report["imported"].([]any)
	historyID, _ := job["history_id"].(string)
	if len(entries) != 1 || len(report["failed"].([]any)) != 0 || historyID == "" {
		t.Fatalf("acquisition import: %+v", job)
	}
	entry := entries[0].(map[string]any)
	results := entry["analysis"].(map[string]any)
	for _, field := range []string{"bpm", "key", "grid"} {
		if results[field].(map[string]any)["status"] != "written" {
			t.Fatalf("%s was not saved: %+v", field, entry)
		}
	}
	trackID := int(entry["track_id"].(float64))
	if bpm, key := storedTempo(t, d, trackID); bpm != 125 || key != 1 {
		t.Fatalf("bpm=%d key=%d", bpm, key)
	}
	if _, err := history.Undo(t.Context(), lib, historyID, history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	// Undo replaces the database snapshot, so reopen it before checking rows.
	restored, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	var added int
	if err := restored.QueryRow("SELECT COUNT(*) FROM Track WHERE id=?", trackID).Scan(&added); err != nil || added != 0 {
		t.Fatalf("undo left %d imported tracks: %v", added, err)
	}
}

func TestLockedGridsRefuseEditsAndSaves(t *testing.T) {
	s, _, d := nativeAPI(t)
	runAPIJob(t, s, "track.analyze", `{"identifiers":["1"],"grid":true}`)
	saved := requestAPI(t, s, http.MethodGet, "/v1/tracks/1/beatgrid", "")
	var body struct {
		Grid struct {
			Anchors json.RawMessage `json:"anchors"`
		} `json:"grid"`
	}
	if err := json.Unmarshal(saved.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec("UPDATE Track SET isBeatGridLocked=1 WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	if w := requestAPI(t, s, http.MethodPost, "/v1/tracks/1/beatgrid/edits", `{"edit":"scale","factor":2}`); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "beatgrid_locked") {
		t.Fatalf("edit=%d %s", w.Code, w.Body)
	}
	job := awaitAPIJob(t, s, submitAPIJob(t, s, "track.grid.update", fmt.Sprintf(`{"identifier":"1","anchors":%s}`, body.Grid.Anchors)))
	if job["error"].(map[string]any)["code"] != "beatgrid_locked" {
		t.Fatalf("job=%+v", job)
	}
}

func TestImportsKeepTheirEntriesWhenDesktopStopsAnalysis(t *testing.T) {
	s, _, _ := nativeAPI(t)
	source := filepath.Join(t.TempDir(), "late.mp3")
	testaudio.Write(t, source)
	beatPCM(t, source+".pcm")
	var checks atomic.Int32
	s.config.CheckSystem = func(ctx context.Context, names []string) (*systemcheck.Report, error) {
		// The import's own check passes; Desktop starts before analysis writes.
		if checks.Add(1) > 1 {
			return &systemcheck.Report{Checks: map[string]systemcheck.Result{systemcheck.EngineDesktop: {Status: "ok", Running: new(true)}}}, nil
		}
		return desktopClosed(ctx, names)
	}
	job := awaitAPIJob(t, s, submitAPIJob(t, s, "track.add", fmt.Sprintf(`{"paths":[%q],"analyze":true}`, source)))
	if job["error"].(map[string]any)["code"] != "engine_desktop_running" {
		t.Fatalf("job=%+v", job)
	}
	added := job["result"].([]any)[0].(map[string]any)
	if added["track_id"] == nil || added["analysis"] != nil {
		t.Fatalf("added=%+v", added)
	}
}

// importSources writes a beat track and a silent track outside the library.
func importSources(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	beat, silent := filepath.Join(dir, "beat.mp3"), filepath.Join(dir, "silent.mp3")
	for _, path := range []string{beat, silent} {
		testaudio.Write(t, path)
	}
	beatPCM(t, beat+".pcm")
	if err := os.WriteFile(silent+".pcm", make([]byte, 4*30*analysis.SampleRate), 0o644); err != nil {
		t.Fatal(err)
	}
	return beat, silent
}

func TestImportAnalysisFillsTheSecondHalfOfProgressAndReportsFailuresPerEntry(t *testing.T) {
	s, _, _ := nativeAPI(t)
	beat, silent := importSources(t)
	job := runAPIJob(t, s, "track.add", fmt.Sprintf(`{"paths":[%q,%q],"analyze":true}`, beat, silent))
	entries := job["result"].([]any)
	if entries[1].(map[string]any)["analysis"].(map[string]any)["grid"].(map[string]any)["error"].(map[string]any)["code"] != "no_beat" {
		t.Fatalf("silent entry=%+v", entries[1])
	}
	w := requestAPI(t, s, http.MethodGet, "/v1/jobs/"+job["id"].(string)+"/events", "")
	last := -1.0
	var imports, analyses []float64
	for _, line := range strings.Split(w.Body.String(), "\n") {
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		var event struct {
			Type    string  `json:"type"`
			Phase   string  `json:"phase"`
			Percent float64 `json:"percent"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data:"))), &event); err != nil {
			t.Fatal(err)
		}
		if event.Percent < last {
			t.Fatalf("progress went backwards: %v after %v", event.Percent, last)
		}
		last = event.Percent
		if event.Type == "complete" {
			continue
		}
		switch event.Phase {
		case "track.add":
			imports = append(imports, event.Percent)
		case "analyze":
			analyses = append(analyses, event.Percent)
		}
	}
	if len(imports) == 0 || len(analyses) != 2 || imports[len(imports)-1] > 50 || analyses[0] < 50 || last != 100 {
		t.Fatalf("imports=%v analyses=%v last=%v", imports, analyses, last)
	}
}

func TestCancellingAnImportDuringAnalysisKeepsItsImports(t *testing.T) {
	s, _, _ := nativeAPI(t)
	beat, other := importSources(t)
	beatPCM(t, other+".pcm")
	var id atomic.Value
	var checks atomic.Int32
	s.config.CheckSystem = func(ctx context.Context, names []string) (*systemcheck.Report, error) {
		// The import's own check and the first analysis write pass; cancellation arrives before the second write.
		if checks.Add(1) == 3 {
			requestAPI(t, s, http.MethodPost, "/v1/jobs/"+id.Load().(string)+"/cancel", "")
		}
		return desktopClosed(ctx, names)
	}
	jobID := submitAPIJob(t, s, "track.add", fmt.Sprintf(`{"paths":[%q,%q],"analyze":true}`, beat, other))
	id.Store(jobID)
	job := awaitAPIJob(t, s, jobID)
	if job["state"] != "cancelled" {
		t.Fatalf("job=%+v", job)
	}
	entries := job["result"].([]any)
	analyzed := 0
	for _, entry := range entries {
		if entry.(map[string]any)["analysis"] != nil {
			analyzed++
		}
	}
	if len(entries) != 2 || analyzed != 1 {
		t.Fatalf("entries=%+v", entries)
	}
}

func TestTrackAnalyzeExcludeAndComputedReviewReuseCacheWithoutRedecoding(t *testing.T) {
	s, lib, d := nativeAPI(t)
	if _, err := d.Exec("UPDATE Track SET bpm=70, bpmAnalyzed=70, key=-1 WHERE id=1; UPDATE Track SET bpm=125, bpmAnalyzed=125, key=4 WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	// 1. Fast fill-missing preview flags BPM replacement and tempo fold without decoding.
	fast := runAPIJob(t, s, "track.analyze", `{"identifiers":["1","2"],"bpm":true,"key":true,"grid":true,"missing_only":true,"dry_run":true,"exclude":["1#grid","2"]}`)
	fastTracks := fast["result"].(map[string]any)["tracks"].([]any)
	t1 := fastTracks[0].(map[string]any)
	if t1["replaces_bpm"] != true || t1["tempo_folded"] != true || t1["key"].(map[string]any)["status"] != "planned" || t1["grid"].(map[string]any)["status"] != "excluded" {
		t.Fatalf("fast track 1=%+v", t1)
	}
	t2 := fastTracks[1].(map[string]any)
	if t2["grid"].(map[string]any)["status"] != "excluded" {
		t.Fatalf("fast track 2=%+v", t2)
	}

	// 2. Compute audio preview ("Check new tempos" / "Re-analyze and review") decodes audio and caches under review_id.
	// Works even while Desktop is running and writes nothing.
	s.config.CheckSystem = func(context.Context, []string) (*systemcheck.Report, error) {
		return &systemcheck.Report{Checks: map[string]systemcheck.Result{systemcheck.EngineDesktop: {Status: "ok", Running: new(true)}}}, nil
	}
	computed := runAPIJob(t, s, "track.analyze", `{"identifiers":["1","2"],"bpm":true,"key":true,"grid":true,"missing_only":false,"dry_run":true,"compute":true,"exclude":["1#grid","1#bpm"]}`)
	compResult := computed["result"].(map[string]any)
	reviewID, _ := compResult["review_id"].(string)
	if reviewID == "" {
		t.Fatalf("missing review_id: %+v", compResult)
	}
	compTracks := compResult["tracks"].([]any)
	ct1 := compTracks[0].(map[string]any)
	if ct1["computed"] != true || ct1["tempo_folded"] != true || ct1["grid"].(map[string]any)["status"] != "excluded" || ct1["grid"].(map[string]any)["bpm"] == nil || ct1["key"].(map[string]any)["status"] != "planned" {
		t.Fatalf("computed track 1=%+v", ct1)
	}
	if bpm, key := storedTempo(t, d, 1); bpm != 70 || key != -1 {
		t.Fatalf("computed preview mutated track 1: bpm=%d key=%d", bpm, key)
	}
	if entries, err := history.List(lib); err != nil || len(entries) != 0 {
		t.Fatalf("computed preview wrote history: %+v %v", entries, err)
	}

	// 3. Remove ffmpeg from PATH: re-reviewing with updated exclusions AND applying MUST reuse cached audio!
	t.Setenv("PATH", t.TempDir())
	reReviewed := runAPIJob(t, s, "track.analyze", fmt.Sprintf(`{"identifiers":["1","2"],"bpm":true,"key":true,"grid":true,"missing_only":false,"dry_run":true,"review_id":%q,"exclude":["1#grid","1#bpm","2"]}`, reviewID))
	reResult := reReviewed["result"].(map[string]any)
	planToken := reResult["plan_token"].(string)
	if reResult["tracks"].([]any)[0].(map[string]any)["computed"] != true {
		t.Fatalf("re-review did not reuse cache: %+v", reResult)
	}

	// Changing bpm_range discards the old review_id cache.
	otherRange := runAPIJob(t, s, "track.analyze", fmt.Sprintf(`{"identifiers":["1"],"bpm":true,"dry_run":true,"bpm_range":"58-115","review_id":%q}`, reviewID))
	if otherRange["result"].(map[string]any)["tracks"].([]any)[0].(map[string]any)["computed"] == true {
		t.Fatalf("different bpm_range reused stale cache: %+v", otherRange)
	}

	// 4. Apply with plan_token + review_id + exclude (with Desktop closed, still no ffmpeg on PATH!).
	s.config.CheckSystem = desktopClosed
	applied := runAPIJob(t, s, "track.analyze", fmt.Sprintf(`{"identifiers":["1","2"],"bpm":true,"key":true,"grid":true,"missing_only":false,"plan_token":%q,"review_id":%q,"exclude":["1#grid","1#bpm","2"]}`, planToken, reviewID))
	// Track 1 had key written while BPM & grid stayed untouched; track 2 was excluded completely.
	if bpm, key := storedTempo(t, d, 1); bpm != 70 || key != 1 {
		t.Fatalf("track 1 after excluded apply: bpm=%d key=%d", bpm, key)
	}
	if bpm, key := storedTempo(t, d, 2); bpm != 125 || key != 4 {
		t.Fatalf("track 2 should remain untouched: bpm=%d key=%d", bpm, key)
	}
	if w := requestAPI(t, s, http.MethodGet, "/v1/tracks/1/beatgrid", ""); w.Body.String() != "{\"grid\":null}\n" {
		t.Fatalf("excluded grid was written: %s", w.Body)
	}
	// Verify streamed result events were emitted on phase "analyze".
	events := requestAPI(t, s, http.MethodGet, "/v1/jobs/"+applied["id"].(string)+"/events", "")
	if !strings.Contains(events.Body.String(), `"type":"result"`) || !strings.Contains(events.Body.String(), `"phase":"analyze"`) {
		t.Fatalf("missing streamed track result events: %s", events.Body)
	}
}

func TestTrackAnalyzeValidatesExcludeAndCompute(t *testing.T) {
	s, _, _ := nativeAPI(t)
	for _, body := range []string{
		`{"identifiers":["1"],"bpm":true,"compute":true}`,
		`{"identifiers":["1"],"bpm":true,"dry_run":true,"exclude":[""]}`,
		`{"identifiers":["1"],"bpm":true,"dry_run":true,"exclude":["abc"]}`,
		`{"identifiers":["1"],"bpm":true,"dry_run":true,"exclude":["1#tempo"]}`,
	} {
		if w := requestAPI(t, s, http.MethodPost, "/v1/operations/track.analyze", body); w.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	// Excluding BPM while writing beat grid fails with invalid_parameters.
	job := awaitAPIJob(t, s, submitAPIJob(t, s, "track.analyze", `{"identifiers":["1"],"bpm":true,"grid":true,"dry_run":true,"exclude":["1#bpm"]}`))
	if job["state"] != "failed" || job["error"].(map[string]any)["code"] != "invalid_parameters" {
		t.Fatalf("excluding bpm with grid: %+v", job)
	}
}

func TestTrackAnalysisStatusReadsAllLibraryTracks(t *testing.T) {
	s, lib, d := nativeAPI(t)
	if _, err := d.Exec("UPDATE Track SET bpmAnalyzed=0, key=-1, isBeatGridLocked=1 WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	runAPIJob(t, s, "track.analyze", `{"identifiers":["1"],"grid":true}`)
	job := runAPIJob(t, s, "track.analysis.status", `{}`)
	got := job["result"].([]any)
	if len(got) != 2 {
		t.Fatalf("status=%+v", got)
	}
	first := got[0].(map[string]any)
	second := got[1].(map[string]any)
	if first["track_id"] != 1.0 || first["bpm"] != true || first["key"] != true || first["grid"] != true || first["grid_locked"] != false {
		t.Fatalf("first=%+v", first)
	}
	if second["track_id"] != 2.0 || second["bpm"] != false || second["key"] != false || second["grid"] != false || second["grid_locked"] != true {
		t.Fatalf("second=%+v", second)
	}
	if entries, err := history.List(lib); err != nil || len(entries) != 1 {
		t.Fatalf("status read mutated history: %+v %v", entries, err)
	}
}
