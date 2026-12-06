package history

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestUndoReviewShowsCurrentAndRestoredEmbeddedTags(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("FFmpeg is required for a real tagged file")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("FFprobe is required for an embedded tag comparison")
	}
	lib, _, path := fixture(t)
	ffmpeg := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "ffmpeg", append([]string{"-nostdin", "-loglevel", "error", "-y"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg: %v: %s", err, out)
		}
	}
	read := func() []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	edit := func(tags ...string) error {
		out := filepath.Join(lib, "retagged.mp3")
		args := []string{"-i", path, "-map", "0", "-c", "copy"}
		for _, tag := range tags {
			args = append(args, "-metadata", tag)
		}
		ffmpeg(append(args, out)...)
		return os.Rename(out, path)
	}
	ffmpeg("-f", "lavfi", "-i", "sine=d=0.25", "-metadata", "title=Earlier title", "-metadata", "album_artist=Earlier artist", path)
	before := read()
	record, err := Run(t.Context(), lib, "track.tags.edit", ScopeCollection, []string{path}, func(context.Context) error {
		return edit("title=Engine title")
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := edit("album_artist=Outside artist", "label=Outside label"); err != nil {
		t.Fatal(err)
	}
	external := read()
	req := UndoRequest{IDs: []string{record.ID}}
	review, err := ReviewUndo(t.Context(), lib, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(review.Conflicts) != 1 {
		t.Fatalf("expected one file conflict, got %+v", review.Conflicts)
	}
	comparison := review.Conflicts[0].FileTags
	if comparison == nil || !comparison.Available {
		t.Fatalf("embedded tags unavailable: %+v", comparison)
	}
	want := map[string]FieldChange{
		"album_artist": {Field: "album_artist", From: "Outside artist", To: "Earlier artist"},
		"label":        {Field: "label", From: "Outside label"},
		"title":        {Field: "title", From: "Engine title", To: "Earlier title"},
	}
	for _, change := range comparison.Changes {
		if expected, ok := want[change.Field]; ok {
			if change != expected {
				t.Errorf("tag change = %+v, want %+v", change, expected)
			}
			delete(want, change.Field)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing tag changes: %v (got %+v)", want, comparison.Changes)
	}
	if !bytes.Equal(read(), external) {
		t.Fatal("review changed the file")
	}

	undo, err := Undo(t.Context(), lib, record.ID, UndoOptions{Force: true, PlanToken: review.PlanToken})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(read(), before) {
		t.Fatal("Undo did not restore the bytes the comparison described")
	}
	if _, err := Undo(t.Context(), lib, undo.ID, UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(read(), external) {
		t.Fatal("Redo did not restore the external edit")
	}
}

func TestUndoReviewExplainsUnreadableEmbeddedTags(t *testing.T) {
	lib, _, path := fixture(t)
	record, err := Run(t.Context(), lib, "track.tags.edit", ScopeCollection, []string{path}, func(context.Context) error {
		return os.WriteFile(path, []byte("Engine edit"), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("outside edit"), 0o600); err != nil {
		t.Fatal(err)
	}
	review, err := ReviewUndo(t.Context(), lib, UndoRequest{IDs: []string{record.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if len(review.Conflicts) != 1 || review.Conflicts[0].FileTags == nil || review.Conflicts[0].FileTags.Available {
		t.Fatalf("expected an unavailable tag comparison, got %+v", review.Conflicts)
	}
}
