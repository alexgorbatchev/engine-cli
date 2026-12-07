package history

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func TestUndoMoveRetainsAudioWhenOriginalDirectoryIsUnwritable(t *testing.T) {
	for _, test := range []struct {
		name   string
		remove bool
	}{
		{name: "cannot recreate directory", remove: true},
		{name: "cannot publish into directory"},
	} {
		t.Run(test.name, func(t *testing.T) {
			lib, _, moved := fixture(t)
			parent := filepath.Join(lib, "crate")
			dir := filepath.Join(parent, "retired")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			original := filepath.Join(dir, filepath.Base(moved))
			if err := os.Rename(moved, original); err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			entry, err := Run(ctx, lib, "move", ScopeCollection, nil, func(ctx context.Context) error {
				return MoveFile(ctx, original, moved)
			})
			if err != nil {
				t.Fatal(err)
			}
			unwritable := dir
			if test.remove {
				if err := os.Remove(dir); err != nil {
					t.Fatal(err)
				}
				unwritable = parent
			}
			smartlistRestrict(t, unwritable, 0o500)
			result, err := Undo(ctx, lib, entry.ID, UndoOptions{})
			if !errors.Is(err, os.ErrPermission) {
				t.Fatalf("undo into unwritable directory = %+v, %v", result, err)
			}
			assertAudioBytes(t, moved, "original audio")
			entries, err := List(lib)
			if err != nil || len(entries) == 0 {
				t.Fatalf("move history = %+v, %v", entries, err)
			}
			prior := entries[len(entries)-1]
			if prior.ID != entry.ID || prior.State != "complete" || prior.UndoneBy != "" {
				t.Fatalf("failed undo changed original receipt: %+v", prior)
			}
			if !test.remove {
				failed := entries[0]
				if len(entries) != 2 || failed.State != "failed" || failed.UndoOf != entry.ID ||
					len(failed.Moves) != 1 || failed.Moves[0].Done {
					t.Fatalf("failed move publication receipt = %+v", failed)
				}
			}
			if _, err := os.Stat(original); !os.IsNotExist(err) {
				t.Fatalf("failed undo published original path: %v", err)
			}
			if err := os.Chmod(unwritable, 0o700); err != nil {
				t.Fatal(err)
			}
			if _, err := Undo(ctx, lib, entry.ID, UndoOptions{}); err != nil {
				t.Fatal(err)
			}
			assertAudioBytes(t, original, "original audio")
			if _, err := os.Stat(moved); !os.IsNotExist(err) {
				t.Fatalf("successful undo retained moved file: %v", err)
			}
		})
	}
}

func TestUndoRefusesToReplaceAnUnreviewedDatabase(t *testing.T) {
	for _, action := range []string{"create", "remove"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			lib, database, _ := fixture(t)
			if err := database.Close(); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(lib, "Database2", "m.db")
			snapshot := filepath.Join(t.TempDir(), "original.db")
			if err := copyDatabase(ctx, path, snapshot); err != nil {
				t.Fatal(err)
			}
			var change func(context.Context) error
			if action == "create" {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				change = func(ctx context.Context) error { return copyDatabase(ctx, snapshot, path) }
			} else {
				change = func(context.Context) error { return os.Remove(path) }
			}
			entry, err := Run(ctx, lib, "database."+action, ScopeCollection, nil, change)
			if err != nil {
				t.Fatal(err)
			}
			if action == "remove" {
				if err := copyDatabase(ctx, snapshot, path); err != nil {
					t.Fatal(err)
				}
			}
			live, err := db.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := live.Exec("UPDATE Track SET title='Later database'"); err != nil {
				live.Close()
				t.Fatal(err)
			}
			if err := live.Close(); err != nil {
				t.Fatal(err)
			}
			before, err := fingerprint(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{entry.ID}})
			if err != nil || !review.Blocked || review.DatabaseWide != (action == "create") || len(review.Conflicts) != 1 ||
				review.Conflicts[0].Kind != "database" || !review.Conflicts[0].Blocking || review.Conflicts[0].Path != "" {
				t.Fatalf("replacement review = %+v, %v", review, err)
			}
			if result, err := Undo(ctx, lib, entry.ID, UndoOptions{}); result != nil || progress.ErrorCode(err) != UndoConflictCode {
				t.Fatalf("undo of replaced database = %+v, %v", result, err)
			}
			after, err := fingerprint(ctx, path)
			if err != nil || before != after {
				t.Fatalf("refused undo changed live database: %s → %s, %v", before, after, err)
			}
			assertHistoryEntry(t, lib, entry.ID, "complete")
		})
	}
}
