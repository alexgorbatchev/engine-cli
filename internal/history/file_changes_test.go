package history

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestFileChangesArePortableAndDescribeUndoConflicts(t *testing.T) {
	ctx := t.Context()
	// Recording outside an active history run is a no-op.
	if err := RecordFileChange(ctx, FileChange{Path: "ignored.mp3"}); err != nil {
		t.Fatalf("outside run: %v", err)
	}

	lib, d, file := fixture(t)
	first, err := Run(ctx, lib, "track.tags.edit", ScopeCollection, []string{file}, func(ctx context.Context) error {
		if err := os.WriteFile(file, []byte("v1"), 0o600); err != nil {
			return err
		}
		// Replacing the same path updates the entry in place.
		if err := RecordFileChange(ctx, FileChange{Path: file, TrackID: 1, Title: "Original", Fields: []FieldChange{{Field: "title", From: "A", To: "Temp"}}}); err != nil {
			return err
		}
		return RecordFileChange(ctx, FileChange{
			Path:    file,
			TrackID: 1,
			Title:   "Original",
			Fields: []FieldChange{
				{Field: "title", From: "Before", To: "First"},
				{Field: "custom", From: "old", To: "mid"},
			},
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := os.ReadFile(filepath.Join(lib, ".engine-cli", "history", first.ID+".json"))
	if err != nil || bytes.Contains(encoded, []byte(lib)) {
		t.Fatalf("history leaked absolute path: %v", err)
	}
	if first.Summary == nil || !slices.Equal(first.Summary.TrackIDs, []int64{1}) || !slices.Equal(first.Summary.TrackNames, []string{"Original"}) {
		t.Fatalf("summary=%+v", first.Summary)
	}

	// Move the library to verify FileChanges paths rebase cleanly.
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(t.TempDir(), "MovedLibrary")
	if err := os.Rename(lib, moved); err != nil {
		t.Fatal(err)
	}
	movedFile := filepath.Join(moved, "song.mp3")

	second, err := Run(ctx, moved, "track.tags.edit", ScopeCollection, []string{movedFile}, func(ctx context.Context) error {
		if err := os.WriteFile(movedFile, []byte("v2"), 0o600); err != nil {
			return err
		}
		return RecordFileChange(ctx, FileChange{
			Path:    movedFile,
			TrackID: 1,
			Title:   "Original",
			Fields: []FieldChange{
				{Field: "title", From: "First", To: "Second"},
				{Field: "custom", From: "mid", To: "new"},
			},
		})
	})
	if err != nil {
		t.Fatal(err)
	}

	review, err := ReviewUndo(ctx, moved, UndoRequest{IDs: []string{first.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if len(review.Conflicts) != 1 || review.Conflicts[0].Later == nil || review.Conflicts[0].Later.ID != second.ID {
		t.Fatalf("conflicts=%+v", review.Conflicts)
	}
	wantFields := []FieldChange{{Field: "title", From: "First", To: "Second"}, {Field: "custom", From: "mid", To: "new"}}
	wantRestores := []FieldChange{{Field: "title", From: "Second", To: "Before"}, {Field: "custom", From: "new", To: "old"}}
	if !slices.Equal(review.Conflicts[0].Fields, wantFields) || !slices.Equal(review.Conflicts[0].Restores, wantRestores) {
		t.Fatalf("fields=%+v restores=%+v", review.Conflicts[0].Fields, review.Conflicts[0].Restores)
	}

	// Clean ReviewUndo on the latest entry reports inverted ReviewFile fields, and Undo records inverted FileChanges.
	cleanReview, err := ReviewUndo(ctx, moved, UndoRequest{IDs: []string{second.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if len(cleanReview.Files) != 1 || cleanReview.Files[0].Title != "Original" || !slices.Equal(cleanReview.Files[0].Fields, []FieldChange{
		{Field: "title", From: "Second", To: "First"},
		{Field: "custom", From: "new", To: "mid"},
	}) {
		t.Fatalf("cleanReview.Files=%+v", cleanReview.Files)
	}

	// Disk-tag fallback compares saved before-object and live file when bytes changed outside history.
	if err := os.WriteFile(movedFile, []byte("outside-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	diskReview, err := ReviewUndo(ctx, moved, UndoRequest{
		IDs: []string{first.ID},
		ReadFileTags: func(_ context.Context, p string) (map[string]string, error) {
			data, err := os.ReadFile(p)
			if err != nil {
				return nil, err
			}
			if string(data) == "outside-bytes" {
				return map[string]string{"title": "Outside", "genre": "Ambient"}, nil
			}
			return map[string]string{"title": "Before", "genre": "House"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(diskReview.Conflicts) != 1 || diskReview.Conflicts[0].Later != nil || !slices.Equal(diskReview.Conflicts[0].Fields, []FieldChange{
		{Field: "title", From: "First", To: "Outside"},
		{Field: "genre", From: "House", To: "Ambient"},
	}) || !slices.Equal(diskReview.Conflicts[0].Restores, []FieldChange{
		{Field: "title", From: "Outside", To: "Before"},
		{Field: "genre", From: "Ambient", To: "House"},
	}) {
		t.Fatalf("diskReview=%+v", diskReview.Conflicts)
	}

	// A forced undo over an outside edit, with no way to read the file's tags,
	// records its values as unknown instead of the inverse of the undone write.
	undone, err := Undo(ctx, moved, first.ID, UndoOptions{Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(undone.FileChanges) != 1 || !undone.FileChanges[0].FieldsUnknown || len(undone.FileChanges[0].Fields) != 0 {
		t.Fatalf("undone.FileChanges=%+v", undone.FileChanges)
	}
	redo, err := ReviewUndo(ctx, moved, UndoRequest{IDs: []string{undone.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if len(redo.Files) != 1 || !redo.Files[0].FieldsUnknown || len(redo.Files[0].Fields) != 0 {
		t.Fatalf("redo.Files=%+v", redo.Files)
	}

	// External edits with unreadable files still report the conflict cleanly without failing the review.
	untracked := filepath.Join(moved, "untracked.mp3")
	if err := os.WriteFile(untracked, []byte("raw"), 0o600); err != nil {
		t.Fatal(err)
	}
	extEntry, err := Run(ctx, moved, "track.tags.update", ScopeFiles, []string{untracked}, func(context.Context) error {
		return os.WriteFile(untracked, []byte("step1"), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(untracked, []byte("external"), 0o600); err != nil {
		t.Fatal(err)
	}
	extReview, err := ReviewUndo(ctx, moved, UndoRequest{
		IDs: []string{extEntry.ID},
		ReadFileTags: func(context.Context, string) (map[string]string, error) {
			return nil, errors.New("probe failed")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(extReview.Conflicts) != 1 || extReview.Conflicts[0].Title != "untracked.mp3" || len(extReview.Conflicts[0].Restores) != 0 {
		t.Fatalf("extReview=%+v", extReview.Conflicts)
	}
}
