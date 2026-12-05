package migrate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	djsync "github.com/alexgorbatchev/engine-cli/internal/migrate/sync"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/nateranda/djtools/lib"
	"github.com/nateranda/djtools/rbxml"
)

func TestContinueStoppedExportKeepsCompletedPlaylistEntries(t *testing.T) {
	source, outside := scopedFixture(t)
	first := filepath.Join(filepath.Dir(source), "relative.mp3")
	second := filepath.Join(outside, "absolute.mp3")
	target := t.TempDir()
	opts := Options{Source: source, Target: target, Playlists: []string{"2"}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx = progress.WithReporter(ctx, func(event progress.Event) {
		if event.Phase == "migrate.copy" && event.Processed != nil && *event.Processed == 1 {
			cancel()
		}
	})
	stopped, err := Export(ctx, opts)
	if !errors.Is(err, context.Canceled) || stopped == nil || stopped.Resume == nil ||
		stopped.Copied != 1 || !slices.Equal(stopped.Resume.Remaining, []int64{2}) ||
		!slices.Equal(stopped.Resume.Retained, []int64{1}) {
		t.Fatalf("stopped report: %+v, %v", stopped, err)
	}
	ctx = context.Background()
	opts.Resume = stopped.Resume
	plan, err := Review(ctx, opts)
	if err != nil || !plan.CanApply || !slices.Equal(plan.Retained, []int64{1}) ||
		plan.CopyBytes != int64(len("absolute audio")) || plan.ExportCount != 2 {
		t.Fatalf("resume review: %+v, %v", plan, err)
	}
	if _, err := Export(ctx, opts); progress.ErrorCode(err) != staleCode {
		t.Fatalf("unreviewed continuation: %v", err)
	}
	opts.PlanToken = plan.PlanToken

	before, err := os.ReadFile(stopped.XML)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stopped.XML, []byte("another export"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Export(ctx, opts); progress.ErrorCode(err) != "migrate_export_resume_changed" {
		t.Fatalf("replaced XML was accepted: %v", err)
	}
	if err := os.WriteFile(stopped.XML, before, 0644); err != nil {
		t.Fatal(err)
	}

	_, mappings := djsync.RemapLibrary(&lib.Library{Songs: []lib.Song{{Path: first}, {Path: second}}}, target)
	if err := os.WriteFile(mappings[0].TargetPath, []byte("modified"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Export(ctx, opts); progress.ErrorCode(err) != "migrate_export_resume_changed" {
		t.Fatalf("changed retained audio was accepted: %v", err)
	}
	if _, err := os.Stat(mappings[1].TargetPath); !os.IsNotExist(err) {
		t.Fatalf("remaining audio was touched after an invalid continuation: %v", err)
	}
	if err := os.WriteFile(mappings[0].TargetPath, []byte("relative"), 0644); err != nil {
		t.Fatal(err)
	}
	finished, err := Export(ctx, opts)
	if err != nil || finished.Copied != 1 || finished.Existing != 1 || finished.Resume != nil {
		t.Fatalf("finished report: %+v, %v", finished, err)
	}
	doc, err := rbxml.OpenDocument(stopped.XML)
	if err != nil || len(doc.Collection.Tracks) != 2 {
		t.Fatalf("finished XML: %+v, %v", doc, err)
	}
	root := doc.Playlists.Node
	if root.Nodes == nil || len(*root.Nodes) != 1 || (*root.Nodes)[0].Name != "House" {
		t.Fatalf("finished playlist tree: %+v", root)
	}
	house := (*root.Nodes)[0]
	if house.Nodes == nil || len(*house.Nodes) != 1 || (*house.Nodes)[0].Name != "Set" || (*house.Nodes)[0].Entries != 2 {
		t.Fatalf("finished playlist: %+v", house)
	}
}
