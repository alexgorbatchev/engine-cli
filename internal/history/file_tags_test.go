package history

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	if err := edit("title=Outside title", "album_artist=Outside artist", "label=Outside label", "comment=Outside comment"); err != nil {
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
		"comment":      {Field: "comment", From: "Outside comment"},
		"label":        {Field: "label", From: "Outside label"},
		"title":        {Field: "title", From: "Outside title", To: "Earlier title"},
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
	// The old writer inverted the original change and lost the external
	// values. The retained file snapshot still contains the external edit.
	dir, err := storeDir(lib)
	if err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(lib, path)
	if err != nil {
		t.Fatal(err)
	}
	undo.LegacyFileChanges, err = json.Marshal([]map[string]any{{
		"path":   filepath.ToSlash(relative),
		"fields": []FieldChange{{Field: "title", From: "Engine title", To: "Earlier title"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := writeEntry(dir, undo); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, record.ID+".json")); err != nil {
		t.Fatal(err)
	}
	redo, err := ReviewUndo(t.Context(), lib, UndoRequest{IDs: []string{undo.ID}})
	if err != nil {
		t.Fatal(err)
	}
	expected := []FieldChange{
		{Field: "album_artist", From: "Earlier artist", To: "Outside artist"},
		{Field: "comment", To: "Outside comment"},
		{Field: "label", To: "Outside label"},
		{Field: "title", From: "Earlier title", To: "Outside title"},
	}
	if len(redo.Files) != 1 || redo.Files[0].FileTags == nil || !redo.Files[0].FileTags.Available ||
		!slices.Equal(redo.Files[0].FileTags.Changes, expected) {
		t.Fatalf("legacy Redo tag review = %+v, want %+v", redo.Files, expected)
	}
	if !bytes.Equal(read(), before) {
		t.Fatal("Redo review modified the file")
	}
	if _, err := Undo(t.Context(), lib, undo.ID, UndoOptions{PlanToken: redo.PlanToken}); err != nil {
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

func TestUndoReviewSeparatesFileOverwriteFromMatchingEmbeddedTags(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("FFmpeg is required for a real tagged file")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("FFprobe is required for an embedded tag comparison")
	}
	lib, _, path := fixture(t)
	write := func(ctx context.Context, frequency, title string) error {
		cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-loglevel", "error", "-y",
			"-f", "lavfi", "-i", "sine=d=0.25:f="+frequency, "-metadata", "title="+title, path)
		return cmd.Run()
	}
	if err := write(t.Context(), "330", "Starting title"); err != nil {
		t.Fatal(err)
	}
	first, err := Run(t.Context(), lib, "track.tags.edit", ScopeCollection, []string{path}, func(ctx context.Context) error {
		return write(ctx, "330", "Temporary title")
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Run(t.Context(), lib, "track.tags.edit", ScopeCollection, []string{path}, func(ctx context.Context) error {
		return write(ctx, "440", "Starting title")
	}); err != nil {
		t.Fatal(err)
	}
	review, err := ReviewUndo(t.Context(), lib, UndoRequest{IDs: []string{first.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if len(review.Conflicts) != 1 || review.Conflicts[0].Kind != "file" {
		t.Fatalf("expected one file overwrite, got %+v", review.Conflicts)
	}
	tags := review.Conflicts[0].FileTags
	if tags == nil || !tags.Available || len(tags.Changes) != 0 {
		t.Fatalf("expected the readable tags to match, got %+v", tags)
	}
}
