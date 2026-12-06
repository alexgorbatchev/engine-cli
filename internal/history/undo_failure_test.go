package history

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func TestUndoRejectsAnUnreadableSnapshotBeforePreparing(t *testing.T) {
	lib, db, file := fixture(t)
	ctx := context.Background()
	edit, err := Run(ctx, lib, "track.edit", ScopeCollection, []string{file}, func(context.Context) error {
		_, err := db.Exec("UPDATE Track SET title='Edited' WHERE id=1")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	path := edit.Before.Databases[filepath.Join(lib, "Database2", "m.db")].Path
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{edit.ID}}); err == nil || !strings.Contains(err.Error(), "saved database") {
		t.Fatalf("review error = %v", err)
	}
	if _, err := Undo(ctx, lib, edit.ID, UndoOptions{Force: true, Prepare: func(context.Context) error {
		t.Fatal("Undo reached preparation with unreadable evidence")
		return nil
	}}); err == nil || !strings.Contains(err.Error(), "saved database") {
		t.Fatalf("undo error = %v", err)
	}
	if title := queryText(t, db, "SELECT title FROM Track WHERE id=1"); title != "Edited" {
		t.Fatalf("live title = %q", title)
	}
	assertHistoryEntry(t, lib, edit.ID, "complete")
}

func TestUndoDiscardsTheAttemptWhenSavedAudioDisappearsAfterReview(t *testing.T) {
	lib, db, file := fixture(t)
	ctx := context.Background()
	edit, err := Run(ctx, lib, "track.edit", ScopeCollection, []string{file}, func(context.Context) error {
		if _, err := db.Exec("UPDATE Track SET title='Edited' WHERE id=1"); err != nil {
			return err
		}
		return os.WriteFile(file, []byte("later audio"), 0o640)
	})
	if err != nil {
		t.Fatal(err)
	}
	review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{edit.ID}})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := storeDir(lib)
	if err != nil {
		t.Fatal(err)
	}
	object := filepath.Join(dir, "objects", edit.Before.Files[file].Hash)
	result, err := Undo(ctx, lib, edit.ID, UndoOptions{PlanToken: review.PlanToken, Prepare: func(context.Context) error {
		return os.Remove(object)
	}})
	if result != nil || err == nil || !strings.Contains(err.Error(), "saved file content is missing or damaged") {
		t.Fatalf("undo after saved file vanished = %+v, %v", result, err)
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != "later audio" {
		t.Fatalf("live audio = %q, %v", got, err)
	}
	if stat, err := os.Stat(file); err != nil || stat.Mode().Perm() != 0o600 {
		t.Fatalf("live audio stat = %v, %v", stat, err)
	}
	if title := queryText(t, db, "SELECT title FROM Track WHERE id=1"); title != "Edited" {
		t.Fatalf("live title = %q", title)
	}
	assertHistoryEntry(t, lib, edit.ID, "complete")
	if status, err := UndoStatus(lib, review.PlanToken); err != nil || status.State != "not_applied" {
		t.Fatalf("failed attempt status = %+v, %v", status, err)
	}
}

func TestRecoveryRetainsPendingEntryWhenEnrolledAudioCannotBeRead(t *testing.T) {
	lib, db, file := fixture(t)
	ctx := context.Background()
	pending, err := Run(ctx, lib, "track.edit", ScopeCollection, []string{file}, func(ctx context.Context) error {
		if _, err := db.Exec("UPDATE Track SET title='Interrupted' WHERE id=1"); err != nil {
			return err
		}
		if err := os.Remove(file); err != nil {
			return err
		}
		if err := os.Mkdir(file, 0o700); err != nil {
			return err
		}
		return RequireRecovery(ctx)
	})
	if pending == nil || progress.ErrorCode(err) != RecoveryRequiredCode {
		t.Fatalf("pending operation = %+v, %v", pending, err)
	}
	if _, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{pending.ID}}); err == nil ||
		!strings.Contains(err.Error(), "reading the library to review recovery") {
		t.Fatalf("recovery review = %v", err)
	}
	if result, err := Undo(ctx, lib, pending.ID, UndoOptions{Force: true}); result != nil || err == nil ||
		!strings.Contains(err.Error(), "no longer a regular file") {
		t.Fatalf("recovery attempt = %+v, %v", result, err)
	}
	if title := queryText(t, db, "SELECT title FROM Track WHERE id=1"); title != "Interrupted" {
		t.Fatalf("failed recovery changed title to %q", title)
	}
	if stat, err := os.Stat(file); err != nil || !stat.IsDir() {
		t.Fatalf("failed recovery changed the blocking path: %v, %v", stat, err)
	}
	assertHistoryEntry(t, lib, pending.ID, "pending")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{pending.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Undo(ctx, lib, pending.ID, UndoOptions{Force: true, PlanToken: review.PlanToken}); err != nil {
		t.Fatal(err)
	}
	if title := queryText(t, db, "SELECT title FROM Track WHERE id=1"); title != "Original" {
		t.Fatalf("recovered title = %q", title)
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != "original audio" {
		t.Fatalf("recovered audio = %q, %v", got, err)
	}
}

func TestUndoRejectsInvalidSelectorsAndDuplicateRecordsWithoutWriting(t *testing.T) {
	lib, db, _ := fixture(t)
	ctx := context.Background()
	edit, err := Run(ctx, lib, "track.edit", ScopeCollection, nil, func(context.Context) error {
		_, err := db.Exec("UPDATE Track SET title='Edited' WHERE id=1")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, selector := range []string{`Track:["SQLITE_INTEGER:x"]`, `Track:["SQLITE_FLOAT:x"]`, `Track:["SQLITE_TEXT:x"]`, `Track:["SQLITE_BLOB:x"]`, `Track:["unknown:1"]`} {
		if _, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{edit.ID}, Exclude: []string{selector}}); progress.ErrorCode(err) != "invalid_parameters" {
			t.Fatalf("selector %s: %v", selector, err)
		}
	}
	field := selector("Track", []any{int64(1)}) + "#absent"
	if _, err := Undo(ctx, lib, edit.ID, UndoOptions{Force: true, Exclude: []string{field}}); err == nil ||
		!strings.Contains(err.Error(), "invalid exclude field") {
		t.Fatalf("unknown column error = %v", err)
	}
	if _, err := Undo(ctx, lib, "", UndoOptions{IDs: []string{edit.ID, edit.ID}}); err == nil ||
		!strings.Contains(err.Error(), "distinct operation IDs") {
		t.Fatalf("duplicate operation error = %v", err)
	}
	if title := queryText(t, db, "SELECT title FROM Track WHERE id=1"); title != "Edited" {
		t.Fatalf("refused plan changed title to %q", title)
	}
	assertHistoryEntry(t, lib, edit.ID, "complete")
}

func assertHistoryEntry(t *testing.T, lib, id, state string) {
	t.Helper()
	entries, err := List(lib)
	if err != nil || len(entries) != 1 || entries[0].ID != id || entries[0].State != state ||
		(entries[0].After == nil) != (state == "pending") {
		t.Fatalf("history = %+v, %v", entries, err)
	}
}
