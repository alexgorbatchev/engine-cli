package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/acquire"
	"github.com/alexgorbatchev/engine-cli/internal/backup"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/staging"
	"github.com/alexgorbatchev/engine-cli/internal/systemcheck"
)

func TestVerifyRawTargetDoesNotRequireCollection(t *testing.T) {
	for _, target := range []string{"https://example.test/audio.mp3", filepath.Join(t.TempDir(), "audio.mp3")} {
		s, err := New(Config{LibraryDir: t.TempDir(), ToolRunner: func(_ context.Context, name string, args ...string) ([]byte, error) {
			if name != "fetch-track" || !slices.Equal(args, []string{"--json", "verify", "--min-bandwidth-khz", "19", "--", target}) {
				t.Fatalf("native verification: %s %v", name, args)
			}
			return []byte(`{"status":"success"}`), nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(map[string]string{"target": target})
		_, id, err := s.RunOperation(context.Background(), "track.verify", raw)
		s.Close()
		if err != nil || id != "" {
			t.Fatalf("raw verification: %s %v", id, err)
		}
	}
}

func TestVerifyBatchKeepsEngineVerdictsAndFileFailures(t *testing.T) {
	s, lib := testAPI(t)
	s.config.CheckSystem = func(context.Context, []string) (*systemcheck.Report, error) { return desktopRunning(), nil }
	s.config.ToolRunner = func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name != "fetch-track" || args[len(args)-1] != filepath.Join(lib, "song.mp3") {
			t.Fatalf("unexpected verification: %s %v", name, args)
		}
		return []byte(`{"status":"success","verification":{"meets_minimum":false,"bandwidth_hz":16000,"min_bandwidth_hz":19000}}`), nil
	}
	for _, op := range s.mediaOperations() {
		s.operations[op.Name] = op
	}
	var counts [][2]int
	ctx := progress.WithReporter(context.Background(), func(e progress.Event) {
		if e.Phase == "track.verify" && e.Processed != nil {
			counts = append(counts, [2]int{*e.Processed, *e.Total})
		}
	})
	result, id, err := s.RunOperation(ctx, "track.verify", json.RawMessage(`{"identifiers":["1","999","1"]}`))
	batch, ok := result.(*MediaBatchResult)
	if err != nil || id != "" || !ok || batch.Status != "partial" || batch.Succeeded != 2 || batch.Failed != 1 || len(batch.Results) != 3 {
		t.Fatalf("quality batch: %#v, history %q, error %v", result, id, err)
	}
	first, missing, last := batch.Results[0], batch.Results[1], batch.Results[2]
	if first["identifier"] != "1" || missing["identifier"] != "999" || missing["error_code"] == nil || last["identifier"] != "1" {
		t.Fatalf("unordered or uncoded results: %#v", batch.Results)
	}
	if report, ok := first["result"].(*acquire.TrackResult); !ok || report.Verification == nil ||
		!strings.Contains(string(mustJSON(t, report)), `"meets_minimum":false`) {
		t.Fatalf("expected native low-quality verdict: %#v", first["result"])
	}
	if !slices.Equal(counts, [][2]int{{1, 3}, {2, 3}, {3, 3}}) {
		t.Fatalf("quality progress: %v", counts)
	}
}

func TestVerifyBatchCancellationKeepsCompletedReports(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls []string
	s, err := New(Config{LibraryDir: t.TempDir(), ToolRunner: func(ctx context.Context, _ string, args ...string) ([]byte, error) {
		path := args[len(args)-1]
		calls = append(calls, path)
		if path == "cancel.mp3" {
			cancel()
			return nil, ctx.Err()
		}
		return []byte(`{"status":"success"}`), nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	value, id, err := s.RunOperation(ctx, "track.verify", json.RawMessage(`{"paths":["done.mp3","cancel.mp3","remaining.mp3"]}`))
	batch, ok := value.(*MediaBatchResult)
	if !errors.Is(err, context.Canceled) || id != "" || !ok || batch.Status != "cancelled" || batch.Succeeded != 1 || batch.Failed != 0 ||
		len(batch.Results) != 1 || batch.Results[0]["path"] != "done.mp3" || !slices.Equal(calls, []string{"done.mp3", "cancel.mp3"}) {
		t.Fatalf("cancelled quality batch: %#v, calls %v, history %q, error %v", value, calls, id, err)
	}
}

func TestMediaSelectionValidationAndFailureResults(t *testing.T) {
	s, _ := testAPI(t)
	for _, raw := range []string{`{}`, `{"paths":[" "]}`, `{"identifier":"1","path":"a.mp3"}`, `{"paths":` + string(mustJSON(t, make([]string, maxMediaBatch+1))) + `}`} {
		if _, err := s.operations["track.tags.inspect"].bind(json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted invalid selection %s", raw)
		}
	}
	// Only a batch in which every file fails fails the operation, with its own code and each file's code.
	result, _, err := s.RunOperation(context.Background(), "track.tags.inspect", json.RawMessage(`{"staging_ids":["missing","also-missing"]}`))
	batch, ok := result.(*MediaBatchResult)
	if !ok || progress.ErrorCode(err) != "batch_failed" || batch.Status != "failed" || batch.Failed != 2 || batch.Succeeded != 0 || len(batch.Results) != 2 {
		t.Fatalf("all-failed result: %#v %v", result, err)
	}
	for _, entry := range batch.Results {
		if code, _ := entry["error_code"].(string); code == "" {
			t.Fatalf("uncoded file failure: %#v", entry)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err = s.tagSelection(ctx, mediaSelection{paths: []string{"a.mp3"}}, "inspect", acquire.TagOptions{})
	if batch, ok := result.(*MediaBatchResult); !errors.Is(err, context.Canceled) || !ok || batch.Status != "cancelled" || len(batch.Results) != 0 {
		t.Fatalf("cancelled batch: %#v %v", result, err)
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestRawCollectionAliasesRequireGuard(t *testing.T) {
	s, lib := testAPI(t)
	path := filepath.Join(lib, "song.mp3")
	if err := os.WriteFile(path, []byte("audio"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"original", "symlink", "hardlink"} {
		t.Run(kind, func(t *testing.T) {
			alias := path
			if kind != "original" {
				alias = filepath.Join(t.TempDir(), "alias.mp3")
				var err error
				if kind == "symlink" {
					err = os.Symlink(path, alias)
				} else {
					err = os.Link(path, alias)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			s.config.CheckSystem = func(context.Context, []string) (*systemcheck.Report, error) { return nil, errors.New("guard reached") }
			_, id, err := s.RunOperation(context.Background(), "track.tags.update", mustJSON(t, map[string]any{"paths": []string{alias}, "title": "Edit"}))
			if err == nil || !strings.Contains(err.Error(), "guard reached") || id != "" {
				t.Fatalf("alias bypassed guard: %s %v", id, err)
			}
			if _, err := s.tagItem(context.Background(), "path", alias, "update", acquire.TagOptions{}); err == nil || !strings.Contains(err.Error(), "fresh safety check") {
				t.Fatalf("changed ownership bypassed recheck: %v", err)
			}
		})
	}
	other := filepath.Join(t.TempDir(), "other.mp3")
	if err := os.WriteFile(other, []byte("audio"), 0600); err != nil {
		t.Fatal(err)
	}
	if id, err := s.collectionPath(context.Background(), other); err != nil || id != "" {
		t.Fatalf("unmanaged ownership: %s %v", id, err)
	}
	loop := filepath.Join(t.TempDir(), "loop")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mediaPathsEffect(context.Background(), []string{loop}); err == nil {
		t.Fatal("silenced filesystem error")
	}
}

func TestRawStagingPathUpdatesManifestAndUndo(t *testing.T) {
	s, lib := testAPI(t)
	ctx := context.Background()
	store := staging.New(lib)
	item, err := store.Create(ctx, staging.Item{Kind: "track", Status: "ready", Title: "Before"})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := store.Directory(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "audio.mp3")
	if err := os.WriteFile(path, []byte("audio"), 0600); err != nil {
		t.Fatal(err)
	}
	item.AudioPath = item.ID + "/audio.mp3"
	if err := store.Update(ctx, *item); err != nil {
		t.Fatal(err)
	}
	s.config.CheckSystem = func(context.Context, []string) (*systemcheck.Report, error) {
		t.Fatal("staging path invoked collection guard")
		return nil, nil
	}
	s.config.ToolRunner = func(_ context.Context, tool string, args ...string) ([]byte, error) {
		if tool == "ffmpeg" {
			return []byte("SHA256=same"), nil
		}
		if tool == "ffprobe" {
			return []byte(`{"streams":[]}`), nil
		}
		if slices.Contains(args, "inspect") {
			return []byte(`{"status":"success","results":[{"status":"success","inspection":{"title":"After"}}]}`), nil
		}
		i := slices.Index(args, "--out-dir")
		output := filepath.Join(args[i+1], "updated.mp3")
		if err := os.WriteFile(output, []byte("tagged"), 0600); err != nil {
			t.Fatal(err)
		}
		return json.Marshal(map[string]any{"status": "success", "results": []map[string]any{{"status": "success", "output_file": output}}})
	}
	_, id, err := s.RunOperation(ctx, "track.tags.update", mustJSON(t, map[string]any{"path": path, "title": "After"}))
	if err != nil || id == "" {
		t.Fatalf("staged path: %s %v", id, err)
	}
	updated, err := store.Inspect(ctx, item.ID)
	if err != nil || updated.Title != "After" || updated.AudioPath == item.AudioPath {
		t.Fatalf("manifest not updated: %#v %v", updated, err)
	}
	if _, err := history.Undo(ctx, lib, id, history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	updated, err = store.Inspect(ctx, item.ID)
	if err != nil || updated.Title != "Before" || updated.AudioPath != item.AudioPath {
		t.Fatalf("manifest undo: %#v %v", updated, err)
	}
}

func TestMediaCatalogReportsCompoundEffects(t *testing.T) {
	s, _ := testAPI(t)
	for _, name := range []string{"track.verify", "track.tags.update", "track.fetch", "mix.fetch"} {
		op := s.operations[name]
		if op.ParameterEffects["auto_install"] != "system" {
			t.Fatalf("%s hides installed-tool mutation", name)
		}
	}
	op := s.operations["track.verify"]
	for _, auto := range []bool{false, true} {
		bound, err := op.bind(mustJSON(t, map[string]any{"target": "https://example.test/audio", "auto_install": auto}))
		if err != nil || bound.effect != "read" {
			t.Fatalf("verify changed base effect: %#v %v", bound, err)
		}
	}
	retry := s.operations["staging.retry"]
	bound, err := retry.bind(json.RawMessage(`{"id":"saved"}`))
	if err != nil || bound.effect != "staging" || retry.Parameters["skip_install"] != "bool" || !slices.Equal(retry.AdditionalEffects, []string{"system"}) {
		t.Fatalf("retry effects %#v %#v %v", retry, bound, err)
	}
}

func TestRawCollectionMutationSnapshotsMetadataAndUndo(t *testing.T) {
	s, lib := testAPI(t)
	s.config.NoBackup = false
	path := filepath.Join(lib, "song.mp3")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	s.config.ToolRunner = func(_ context.Context, tool string, args ...string) ([]byte, error) {
		switch tool {
		case "ffmpeg":
			return []byte("SHA256=same"), nil
		case "ffprobe":
			return []byte(`{"format":{"duration":"180","bit_rate":"320000","tags":{"title":"After","artist":"Artist"}},"streams":[{"codec_type":"audio","codec_name":"mp3"}]}`), nil
		default:
			i := slices.Index(args, "--out-dir")
			output := filepath.Join(args[i+1], "updated.mp3")
			if err := os.WriteFile(output, []byte("tagged"), 0600); err != nil {
				t.Fatal(err)
			}
			return json.Marshal(map[string]any{"status": "success", "results": []map[string]any{{"status": "success", "output_file": output}}})
		}
	}
	_, id, err := s.RunOperation(context.Background(), "track.tags.update", mustJSON(t, map[string]any{"path": path, "title": "After"}))
	if err != nil || id == "" {
		t.Fatalf("managed path: %s %v", id, err)
	}
	list, err := backup.ListBackups(lib, "")
	if err != nil || len(list) != 1 {
		t.Fatalf("missing safety snapshot: %#v %v", list, err)
	}
	read := func() string {
		value, err := s.database(context.Background(), func(d *sql.DB) (any, error) {
			var title string
			err := d.QueryRow("SELECT title FROM Track WHERE id=1").Scan(&title)
			return title, err
		})
		if err != nil {
			t.Fatal(err)
		}
		return value.(string)
	}
	if title := read(); title != "After" {
		t.Fatalf("collection metadata not updated: %s", title)
	}
	// The tag write lands in place: the file keeps its path and mode, and no copy is left beside it.
	assertOnlyFile := func(want string) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil || string(data) != want {
			t.Fatalf("file=%q want %q: %v", data, want, err)
		}
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("mode=%v %v", info, err)
		}
		if audio, _ := filepath.Glob(filepath.Join(lib, "*.mp3")); len(audio) != 1 {
			t.Fatalf("audio files %v", audio)
		}
		var stored string
		if _, err := s.database(context.Background(), func(d *sql.DB) (any, error) {
			return nil, d.QueryRow("SELECT path FROM Track WHERE id=1").Scan(&stored)
		}); err != nil || stored != "song.mp3" {
			t.Fatalf("stored path %q %v", stored, err)
		}
	}
	assertOnlyFile("tagged")
	if _, err := history.Undo(context.Background(), lib, id, history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	if title := read(); title != "Curated title" {
		t.Fatalf("collection undo failed: %s", title)
	}
	// Undo restores the previous bytes at the same path.
	assertOnlyFile("original")
}

func TestTagBatchPreservesOrderAndPerItemFailures(t *testing.T) {
	s, lib := testAPI(t)
	s.config.ToolRunner = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		return json.Marshal(map[string]any{"status": "success", "results": []map[string]any{{"status": "success", "input_file": args[len(args)-1]}}})
	}
	for _, op := range s.mediaOperations() {
		s.operations[op.Name] = op
	}
	// One missing track leaves the batch partial: the operation succeeds and the failed file carries its code.
	var counts [][2]int
	ctx := progress.WithReporter(context.Background(), func(e progress.Event) {
		if e.Phase == "track.tags.inspect" && e.Processed != nil {
			counts = append(counts, [2]int{*e.Processed, *e.Total})
		}
	})
	result, id, err := s.RunOperation(ctx, "track.tags.inspect", json.RawMessage(`{"identifiers":["1","999","1"]}`))
	if err != nil || id != "" {
		t.Fatalf("batch inspect: %s %v", id, err)
	}
	data, _ := json.Marshal(result)
	var batch struct {
		Status    string `json:"status"`
		Succeeded int    `json:"succeeded"`
		Failed    int    `json:"failed"`
		Results   []struct {
			Identifier string          `json:"identifier"`
			Error      string          `json:"error"`
			ErrorCode  string          `json:"error_code"`
			Result     json.RawMessage `json:"result"`
		} `json:"results"`
	}
	if err := json.Unmarshal(data, &batch); err != nil {
		t.Fatal(err)
	}
	if batch.Status != "partial" || batch.Succeeded != 2 || batch.Failed != 1 || len(batch.Results) != 3 || batch.Results[0].Identifier != "1" || batch.Results[0].ErrorCode != "" || batch.Results[1].Identifier != "999" || batch.Results[1].Error == "" || batch.Results[1].ErrorCode == "" || batch.Results[2].Identifier != "1" || !strings.Contains(string(batch.Results[2].Result), filepath.Join(lib, "song.mp3")) {
		t.Fatalf("ordered results: %s", data)
	}
	if err := result.(*MediaBatchResult).Err(); progress.ErrorCode(err) != "batch_partial" {
		t.Fatalf("partial batch hid its failures from the CLI: %v", err)
	}
	// Every file, failed ones included, advances the progress line.
	if !slices.Equal(counts, [][2]int{{1, 3}, {2, 3}, {3, 3}}) {
		t.Fatalf("file batch progress counts=%v", counts)
	}
}

func TestRawTagBatchPartialSuccessAndUndo(t *testing.T) {
	lib := t.TempDir()
	dir := t.TempDir()
	good, bad := filepath.Join(dir, "good.mp3"), filepath.Join(dir, "bad.mp3")
	for _, path := range []string{good, bad} {
		if err := os.WriteFile(path, []byte("original"), 0640); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0640); err != nil {
			t.Fatal(err)
		}
	}
	s, err := New(Config{LibraryDir: lib, ToolRunner: func(_ context.Context, tool string, args ...string) ([]byte, error) {
		if tool == "ffmpeg" {
			return []byte("SHA256=identical-packets"), nil
		}
		if filepath.Base(args[len(args)-1]) == filepath.Base(bad) {
			return nil, errors.New("source unavailable")
		}
		index := slices.Index(args, "--out-dir")
		if index < 0 {
			t.Fatalf("no private output directory: %v", args)
		}
		output := filepath.Join(args[index+1], "tagged.mp3")
		if err := os.WriteFile(output, []byte("tagged"), 0600); err != nil {
			t.Fatal(err)
		}
		return json.Marshal(map[string]any{"status": "success", "results": []map[string]any{{"status": "success", "output_file": output}}})
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	raw, _ := json.Marshal(map[string]any{"paths": []string{good, bad}, "title": "Edited"})
	result, id, err := s.RunOperation(context.Background(), "track.tags.update", raw)
	if err != nil || id == "" {
		t.Fatalf("partial operation: %s %v", id, err)
	}
	data, _ := json.Marshal(result)
	if !strings.Contains(string(data), "source unavailable") || !strings.Contains(string(data), `"error_code":"operation_failed"`) || !strings.Contains(string(data), `"status":"partial"`) {
		t.Fatalf("lost per-item error: %s", data)
	}
	for _, tc := range []struct{ path, want string }{{good, "tagged"}, {bad, "original"}} {
		got, err := os.ReadFile(tc.path)
		if err != nil || string(got) != tc.want {
			t.Fatalf("%s = %q, %v", tc.path, got, err)
		}
	}
	info, _ := os.Stat(good)
	if info.Mode().Perm() != 0640 {
		t.Fatalf("changed permissions: %v", info.Mode())
	}
	if _, err := history.Undo(context.Background(), lib, id, history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(good)
	if err != nil || string(got) != "original" {
		t.Fatalf("undo %q %v", got, err)
	}
}
