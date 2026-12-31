package api

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/track"
)

func TestFileCoverWritesACollectionFileChosenByPathInASymlinkedLibrary(t *testing.T) {
	s, lib := testAPI(t)
	s.config.CheckSystem = allowDesktopCheck
	// The library path crosses a symlinked directory, as every path below macOS /var does.
	parent := filepath.Join(t.TempDir(), "music")
	if err := os.Symlink(filepath.Dir(lib), parent); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(parent, filepath.Base(lib))
	s.config.LibraryDir = link
	song := filepath.Join(lib, "song.mp3")
	if err := os.WriteFile(song, []byte("original"), 0o640); err != nil {
		t.Fatal(err)
	}
	var upload bytes.Buffer
	if err := jpeg.Encode(&upload, image.NewRGBA(image.Rect(0, 0, 40, 24)), nil); err != nil {
		t.Fatal(err)
	}
	s.config.ToolRunner = func(ctx context.Context, tool string, args ...string) ([]byte, error) {
		switch {
		case tool == "ffmpeg" && slices.Contains(args, "hash"):
			return []byte("SHA256=same"), nil
		case tool == "ffmpeg" && strings.Contains(strings.Join(args, " "), "min(iw"):
			return upload.Bytes(), nil
		case tool == "ffmpeg":
			return coverRunner(t)(ctx, tool, args...)
		case tool == "ffprobe":
			return []byte(`{"streams":[{"codec_type":"audio","codec_name":"mp3"}]}`), nil
		case slices.Contains(args, "inspect"):
			return json.Marshal(map[string]any{"status": "success", "results": []map[string]any{{"status": "success", "inspection": map[string]any{}}}})
		}
		outputPath := filepath.Join(args[slices.Index(args, "--out-dir")+1], "tagged.mp3")
		if err := os.WriteFile(outputPath, []byte("new cover"), 0o600); err != nil {
			t.Fatal(err)
		}
		return json.Marshal(map[string]any{"status": "success", "results": []map[string]any{{"status": "success", "output_file": outputPath}}})
	}
	review, _, err := s.RunOperation(t.Context(), track.FileCoverOperation, mustJSON(t, map[string]any{
		"paths": []string{filepath.Join(link, "song.mp3")}, "artwork_image": upload.Bytes(), "shape": "keep", "dry_run": true,
	}))
	if err != nil {
		t.Fatal(err)
	}
	plan := review.(*track.FileCoverPlan)
	if !plan.CanApply || plan.Tracks[0].TrackID != 1 {
		t.Fatalf("plan %+v", plan.Tracks)
	}
	written, _, err := s.RunOperation(t.Context(), track.FileCoverOperation, mustJSON(t, map[string]any{"plan_token": plan.PlanToken}))
	if err != nil || written.(*track.FileCoverResult).Succeeded != 1 {
		t.Fatalf("write %+v: %v", written, err)
	}
	if data, err := os.ReadFile(song); err != nil || string(data) != "new cover" {
		t.Fatalf("file = %q, %v", data, err)
	}
}
