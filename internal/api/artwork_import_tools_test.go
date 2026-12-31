package api

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/systemcheck"
	"github.com/alexgorbatchev/engine-cli/internal/track"
)

func allowDesktopCheck(context.Context, []string) (*systemcheck.Report, error) {
	return &systemcheck.Report{Checks: map[string]systemcheck.Result{systemcheck.EngineDesktop: {Status: "ok", Running: new(false)}}}, nil
}

func TestArtworkImportRunsTheInstalledToolsWithoutAConfiguredRunner(t *testing.T) {
	s, lib := testAPI(t)
	s.config.CheckSystem = allowDesktopCheck
	if err := os.WriteFile(filepath.Join(lib, "song.mp3"), []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	var cover bytes.Buffer
	if err := jpeg.Encode(&cover, image.NewRGBA(image.Rect(0, 0, 256, 256)), nil); err != nil {
		t.Fatal(err)
	}
	tools := t.TempDir()
	coverPath := filepath.Join(tools, "cover.jpg")
	if err := os.WriteFile(coverPath, cover.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	var master bytes.Buffer
	if err := jpeg.Encode(&master, image.NewRGBA(image.Rect(0, 0, 1400, 1400)), nil); err != nil {
		t.Fatal(err)
	}
	masterPath := filepath.Join(tools, "master.jpg")
	if err := os.WriteFile(masterPath, master.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, script := range map[string]string{
		"ffprobe": `printf '%s' '{"streams":[{"index":0,"codec_type":"audio","codec_name":"mp3"},{"index":1,"codec_type":"video","disposition":{"attached_pic":1}}]}'`,
		"ffmpeg":  `case "$*" in *scale=1400:1400*) exec cat "` + masterPath + `";; esac; exec cat "` + coverPath + `"`,
	} {
		if err := os.WriteFile(filepath.Join(tools, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", tools+string(os.PathListSeparator)+os.Getenv("PATH"))
	review, _, err := s.RunOperation(t.Context(), "track.artwork.import", mustJSON(t, map[string]any{"identifiers": []string{"1"}, "dry_run": true}))
	if err != nil {
		t.Fatal(err)
	}
	plan := review.(*track.ArtworkImportPlan)
	if !plan.CanApply || plan.Tracks[0].Error != "" {
		t.Fatalf("plan %+v", plan.Tracks)
	}
	applied, historyID, err := s.RunOperation(t.Context(), "track.artwork.import", mustJSON(t, map[string]any{"identifiers": []string{"1"}, "plan_token": plan.PlanToken}))
	if err != nil || historyID == "" || applied.(*track.ArtworkImportResult).Changed != 1 {
		t.Fatalf("apply %+v history %q: %v", applied, historyID, err)
	}
}
