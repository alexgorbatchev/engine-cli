package api

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func TestVerifyClassifiesPerFileAndURLFailures(t *testing.T) {
	s, lib := testAPI(t)
	folder := filepath.Join(lib, "crates")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	notes := filepath.Join(lib, "readme.txt")
	if err := os.WriteFile(notes, []byte("plain text"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(lib, "nope.mp3")
	badURL := "https://example.invalid/track.mp3"

	s.config.ToolRunner = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		target := args[len(args)-1]
		if target == badURL {
			return []byte(`{"status":"error","error":"Failed to resolve example.invalid"}`), nil
		}
		return nil, errors.New("exit status 1")
	}
	for _, op := range s.mediaOperations() {
		s.operations[op.Name] = op
	}

	raw, _ := json.Marshal(map[string]any{
		"paths": []string{missing, folder, notes, badURL},
	})
	result, _, err := s.RunOperation(context.Background(), "track.verify", raw)
	batch, ok := result.(*MediaBatchResult)
	if !ok || progress.ErrorCode(err) != "batch_failed" || len(batch.Results) != 4 {
		t.Fatalf("expected all-failed batch of 4, got %#v err=%v", result, err)
	}
	wantCodes := []string{
		"file_not_found",
		"path_is_directory",
		"unsupported_audio_format",
		"source_unreachable",
	}
	for i, want := range wantCodes {
		if got := batch.Results[i]["error_code"]; got != want {
			t.Fatalf("result[%d] error_code = %v, want %q (entry=%#v)", i, got, want, batch.Results[i])
		}
	}

	// Unreachable URL with non-JSON runner failure still maps to source_unreachable.
	s.config.ToolRunner = func(_ context.Context, _ string, _ ...string) ([]byte, error) {
		return nil, errors.New("exit status 1: dial tcp: no such host")
	}
	for _, op := range s.mediaOperations() {
		s.operations[op.Name] = op
	}
	rawURL, _ := json.Marshal(map[string]any{"target": badURL})
	if _, _, err := s.RunOperation(context.Background(), "track.verify", rawURL); progress.ErrorCode(err) != "source_unreachable" {
		t.Fatalf("expected source_unreachable for URL error, got %q (%v)", progress.ErrorCode(err), err)
	}
}

func TestVerifyCachePersistsAcrossRestartAndInvalidatesOnFileReplace(t *testing.T) {
	s, lib := testAPI(t)
	audioPath := filepath.Join(lib, "song.mp3")
	if err := os.WriteFile(audioPath, []byte("low-quality-mp3-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.config.ToolRunner = func(_ context.Context, _ string, _ ...string) ([]byte, error) {
		return []byte(`{"status":"success","verification":{"duration_seconds":180,"codec":"mp3","bitrate_bps":128000,"bandwidth_hz":16100,"min_bandwidth_hz":19000,"meets_minimum":false,"low_quality_reasons":["bandwidth_below_minimum"],"peak_dbfs":-0.5,"rms_dbfs":-9.0,"gain_offset_db":1.0}}`), nil
	}
	for _, op := range s.mediaOperations() {
		s.operations[op.Name] = op
	}

	// Before checking, track.list reports quality: null.
	beforeList := runAPIJob(t, s, "track.list", `{}`)["result"].([]any)
	firstBefore := beforeList[0].(map[string]any)
	if firstBefore["quality"] != nil {
		t.Fatalf("expected nil quality before verify, got %#v", firstBefore["quality"])
	}

	// Running track.verify records the verdict in the rebuildable cache without history.
	_, histID, err := s.RunOperation(context.Background(), "track.verify", json.RawMessage(`{"identifiers":["1"]}`))
	if err != nil || histID != "" {
		t.Fatalf("track.verify failed: hist=%q err=%v", histID, err)
	}

	// Simulate an Engine restart by creating a brand-new Server on the same library.
	restarted, err := New(Config{LibraryDir: lib})
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()

	afterList := runAPIJob(t, restarted, "track.list", `{}`)["result"].([]any)
	firstAfter := afterList[0].(map[string]any)
	q, ok := firstAfter["quality"].(map[string]any)
	if !ok || q["meets_minimum"] != false || q["bandwidth_hz"].(float64) != 16100 || q["min_bandwidth_hz"].(float64) != 19000 {
		t.Fatalf("expected persisted quality verdict after restart, got %#v", firstAfter["quality"])
	}

	// track.inspect and playlist.inspect also include cached quality.
	inspected := runAPIJob(t, restarted, "track.inspect", `{"ids":[1]}`)["result"].(map[string]any)
	inspectedItems := inspected["items"].([]any)
	inspectedData := inspectedItems[0].(map[string]any)["data"].(map[string]any)
	if inspectedData["quality"] == nil {
		t.Fatalf("expected cached quality on track.inspect, got %#v", inspectedData)
	}

	// Replacing the file's content returns the track to Unchecked (quality: null).
	if err := os.WriteFile(audioPath, []byte("upgraded-flac-replacement-bytes-different"), 0o644); err != nil {
		t.Fatal(err)
	}
	replacedList := runAPIJob(t, restarted, "track.list", `{}`)["result"].([]any)
	if replacedList[0].(map[string]any)["quality"] != nil {
		t.Fatalf("expected nil quality after file replacement, got %#v", replacedList[0].(map[string]any)["quality"])
	}
}
