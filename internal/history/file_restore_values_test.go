package history

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
)

// fileTagWrite runs one recorded file tag write: it replaces the file's bytes
// and records the tag values it wrote.
func fileTagWrite(t *testing.T, lib, file, bytes string, fields ...FieldChange) *Entry {
	t.Helper()
	entry, err := Run(t.Context(), lib, "track.tags.edit", ScopeCollection, []string{file}, func(ctx context.Context) error {
		if err := os.WriteFile(file, []byte(bytes), 0o600); err != nil {
			return err
		}
		if len(fields) == 0 {
			return nil
		}
		return RecordFileChange(ctx, FileChange{Path: file, TrackID: 1, Title: "Original", Fields: fields})
	})
	if err != nil {
		t.Fatal(err)
	}
	return entry
}

// tagsByBytes reads tags the way ffprobe would, keyed by the file's bytes.
func tagsByBytes(t *testing.T, tags map[string]map[string]string) func(context.Context, string) (map[string]string, error) {
	return func(_ context.Context, path string) (map[string]string, error) {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		found, ok := tags[string(data)]
		if !ok {
			t.Fatalf("no tags for %q", data)
		}
		return found, nil
	}
}

func TestForcedUndoRecordsTheValuesItRestoresForRedo(t *testing.T) {
	ctx := t.Context()
	lib, _, file := fixture(t)
	first := fileTagWrite(t, lib, file, "v1", FieldChange{Field: "title", From: "A", To: "B"})
	fileTagWrite(t, lib, file, "v2", FieldChange{Field: "title", From: "B", To: "C"}, FieldChange{Field: "comment", From: "", To: "X"})

	undone, err := Undo(ctx, lib, first.ID, UndoOptions{Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(file); string(data) != "original audio" {
		t.Fatalf("forced undo file=%q", data)
	}
	restored := []FieldChange{{Field: "title", From: "C", To: "A"}, {Field: "comment", From: "X", To: ""}}
	if len(undone.FileChanges) != 1 || undone.FileChanges[0].FieldsUnknown || !slices.Equal(undone.FileChanges[0].Fields, restored) {
		t.Fatalf("undo recorded %+v, want %+v", undone.FileChanges, restored)
	}
	redo, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{undone.ID}})
	if err != nil {
		t.Fatal(err)
	}
	reapplied := []FieldChange{{Field: "title", From: "A", To: "C"}, {Field: "comment", From: "", To: "X"}}
	if len(redo.Files) != 1 || redo.Files[0].Title != "Original" || !slices.Equal(redo.Files[0].Fields, reapplied) {
		t.Fatalf("redo files=%+v, want fields %+v", redo.Files, reapplied)
	}
}

func TestForcedUndoReadsRestoredValuesAcrossAnOutsideEdit(t *testing.T) {
	ctx := t.Context()
	lib, _, file := fixture(t)
	first := fileTagWrite(t, lib, file, "v1", FieldChange{Field: "title", From: "A", To: "B"})
	if err := os.WriteFile(file, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	readTags := tagsByBytes(t, map[string]map[string]string{
		"original audio": {"title": "A", "artist": "Artist"},
		"outside":        {"title": "B", "artist": "Outside artist"},
	})
	undone, err := Undo(ctx, lib, first.ID, UndoOptions{Force: true, ReadFileTags: readTags})
	if err != nil {
		t.Fatal(err)
	}
	restored := []FieldChange{{Field: "title", From: "B", To: "A"}, {Field: "artist", From: "Outside artist", To: "Artist"}}
	if len(undone.FileChanges) != 1 || !slices.Equal(undone.FileChanges[0].Fields, restored) {
		t.Fatalf("undo recorded %+v, want %+v", undone.FileChanges, restored)
	}
}

func TestFileConflictNamesAnOutsideEditBetweenRecordedWrites(t *testing.T) {
	ctx := t.Context()
	lib, _, file := fixture(t)
	first := fileTagWrite(t, lib, file, "v1", FieldChange{Field: "title", From: "A", To: "B"})
	// An external tagger edits Artist, then Engine writes Genre over its bytes.
	if err := os.WriteFile(file, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	second := fileTagWrite(t, lib, file, "v2", FieldChange{Field: "genre", From: "House", To: "Techno"})
	readTags := tagsByBytes(t, map[string]map[string]string{
		"original audio": {"title": "A", "artist": "Artist", "genre": "House"},
		"v2":             {"title": "B", "artist": "Outside artist", "genre": "Techno"},
	})
	review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{first.ID}, ReadFileTags: readTags})
	if err != nil {
		t.Fatal(err)
	}
	if len(review.Conflicts) != 1 || review.Conflicts[0].Later == nil || review.Conflicts[0].Later.ID != second.ID {
		t.Fatalf("conflicts=%+v", review.Conflicts)
	}
	wantFields := []FieldChange{{Field: "artist", From: "Artist", To: "Outside artist"}, {Field: "genre", From: "House", To: "Techno"}}
	wantRestores := []FieldChange{
		{Field: "title", From: "B", To: "A"},
		{Field: "artist", From: "Outside artist", To: "Artist"},
		{Field: "genre", From: "Techno", To: "House"},
	}
	if !slices.Equal(review.Conflicts[0].Fields, wantFields) || !slices.Equal(review.Conflicts[0].Restores, wantRestores) {
		t.Fatalf("fields=%+v restores=%+v", review.Conflicts[0].Fields, review.Conflicts[0].Restores)
	}
}

func TestFileConflictWithMismatchedRecordedValuesReadsTheFiles(t *testing.T) {
	ctx := t.Context()
	lib, _, file := fixture(t)
	first := fileTagWrite(t, lib, file, "v1", FieldChange{Field: "title", From: "A", To: "B"})
	// The later record claims to start Title from a value the first did not write.
	fileTagWrite(t, lib, file, "v2", FieldChange{Field: "title", From: "Elsewhere", To: "C"})
	readTags := tagsByBytes(t, map[string]map[string]string{
		"original audio": {"title": "A", "artist": "Artist"},
		"v2":             {"title": "C", "artist": "Other"},
	})
	review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{first.ID}, ReadFileTags: readTags})
	if err != nil {
		t.Fatal(err)
	}
	if len(review.Conflicts) != 1 || !slices.Equal(review.Conflicts[0].Fields, []FieldChange{{Field: "title", From: "B", To: "C"}, {Field: "artist", From: "Artist", To: "Other"}}) {
		t.Fatalf("conflicts=%+v", review.Conflicts)
	}
}

func unreadableTags(context.Context, string) (map[string]string, error) {
	return nil, errors.New("unreadable")
}

// forcedUndoWithUnknownValues forces the undo of a title write over an outside
// edit whose file cannot be read, so the undo records fields_unknown.
func forcedUndoWithUnknownValues(t *testing.T, lib, file, outside string) *Entry {
	t.Helper()
	first := fileTagWrite(t, lib, file, "v1", FieldChange{Field: "title", From: "A", To: "B"})
	if err := os.WriteFile(file, []byte(outside), 0o600); err != nil {
		t.Fatal(err)
	}
	undone, err := Undo(t.Context(), lib, first.ID, UndoOptions{Force: true, ReadFileTags: unreadableTags})
	if err != nil {
		t.Fatal(err)
	}
	if len(undone.FileChanges) != 1 || !undone.FileChanges[0].FieldsUnknown || len(undone.FileChanges[0].Fields) != 0 {
		t.Fatalf("undo recorded %+v, want unknown values", undone.FileChanges)
	}
	return undone
}

func TestConflictedRedoOfAnUndoWithUnknownValuesSaysSo(t *testing.T) {
	ctx := t.Context()
	lib, _, file := fixture(t)
	undone := forcedUndoWithUnknownValues(t, lib, file, "outside")
	// Engine writes Genre on exactly the bytes the undo restored.
	fileTagWrite(t, lib, file, "v2", FieldChange{Field: "genre", From: "House", To: "Techno"})

	redo, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{undone.ID}, ReadFileTags: unreadableTags})
	if err != nil {
		t.Fatal(err)
	}
	if len(redo.Conflicts) != 1 {
		t.Fatalf("conflicts=%+v", redo.Conflicts)
	}
	c := redo.Conflicts[0]
	if !c.FieldsUnknown || len(c.Fields) != 0 || len(c.Restores) != 0 {
		t.Fatalf("redo conflict claims known values: %+v", c)
	}
	forced, err := Undo(ctx, lib, undone.ID, UndoOptions{Force: true, ReadFileTags: unreadableTags})
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(file); string(data) != "outside" {
		t.Fatalf("forced redo file=%q", data)
	}
	if len(forced.FileChanges) != 1 || !forced.FileChanges[0].FieldsUnknown || len(forced.FileChanges[0].Fields) != 0 {
		t.Fatalf("forced redo recorded %+v, want unknown values", forced.FileChanges)
	}
}

func TestConflictedRedoOfAnUndoWithUnknownValuesReadsTheFiles(t *testing.T) {
	ctx := t.Context()
	lib, _, file := fixture(t)
	undone := forcedUndoWithUnknownValues(t, lib, file, "outside")
	// Another tagger edits the restored file, then Engine writes Genre.
	if err := os.WriteFile(file, []byte("retagged"), 0o600); err != nil {
		t.Fatal(err)
	}
	fileTagWrite(t, lib, file, "v3", FieldChange{Field: "genre", From: "House", To: "Techno"})
	readTags := tagsByBytes(t, map[string]map[string]string{
		"outside": {"title": "B", "artist": "Outside artist", "genre": "House"},
		"v3":      {"title": "A", "artist": "Artist", "genre": "Techno"},
	})

	redo, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{undone.ID}, ReadFileTags: readTags})
	if err != nil {
		t.Fatal(err)
	}
	if len(redo.Conflicts) != 1 || redo.Conflicts[0].FieldsUnknown {
		t.Fatalf("conflicts=%+v", redo.Conflicts)
	}
	// What the undo wrote is unknown; the file now and the bytes Redo restores are read.
	wantFields := []FieldChange{
		{Field: "title", To: "A", FromUnknown: true},
		{Field: "artist", To: "Artist", FromUnknown: true},
		{Field: "genre", To: "Techno", FromUnknown: true},
	}
	wantRestores := []FieldChange{
		{Field: "title", From: "A", To: "B"},
		{Field: "artist", From: "Artist", To: "Outside artist"},
		{Field: "genre", From: "Techno", To: "House"},
	}
	if c := redo.Conflicts[0]; !slices.Equal(c.Fields, wantFields) || !slices.Equal(c.Restores, wantRestores) {
		t.Fatalf("fields=%+v restores=%+v", c.Fields, c.Restores)
	}
}

func TestFileConflictOnALegacyRecordSaysTheWrittenValueIsUnknown(t *testing.T) {
	ctx := t.Context()
	lib, _, file := fixture(t)
	legacy := fileTagWrite(t, lib, file, "v1")
	if err := os.WriteFile(file, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	readTags := tagsByBytes(t, map[string]map[string]string{
		"original audio": {"title": "A", "artist": "Artist"},
		"outside":        {"title": "B", "artist": "Artist"},
	})
	review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{legacy.ID}, ReadFileTags: readTags})
	if err != nil {
		t.Fatal(err)
	}
	if len(review.Conflicts) != 1 {
		t.Fatalf("conflicts=%+v", review.Conflicts)
	}
	c := review.Conflicts[0]
	if !slices.Equal(c.Fields, []FieldChange{{Field: "title", To: "B", FromUnknown: true}}) || !slices.Equal(c.Restores, []FieldChange{{Field: "title", From: "B", To: "A"}}) {
		t.Fatalf("fields=%+v restores=%+v", c.Fields, c.Restores)
	}
}
