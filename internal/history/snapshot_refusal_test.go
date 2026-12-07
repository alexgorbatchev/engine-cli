package history

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/companion"
	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func TestHistoryRefusesReplacementWhenExplicitDatabaseCannotBePreserved(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"directory", "cannot preserve non-regular database"},
		{"corrupt", "preserving affected database"},
		{"inaccessible", "permission denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lib, live, audio := fixture(t)
			external := t.TempDir()
			path := filepath.Join(external, "external-state.db")
			const contents = "existing external data"
			if tc.name == "directory" {
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.name == "inaccessible" {
				smartlistRestrict(t, external, 0o600)
			}
			entry, err := Run(t.Context(), lib, "replacement", ScopeFiles, []string{audio}, func(ctx context.Context) error {
				if err := PreserveDatabase(ctx, path); err != nil {
					return err
				}
				t.Fatal("replacement reached an unprotected database")
				return nil
			})
			if entry != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("unprotected replacement = %+v, %v", entry, err)
			}
			if tc.name == "inaccessible" {
				if err := os.Chmod(external, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "directory" {
				if info, err := os.Stat(path); err != nil || !info.IsDir() {
					t.Fatalf("external directory after refusal = %v, %v", info, err)
				}
			} else {
				assertAudioBytes(t, path, contents)
			}
			assertAudioBytes(t, audio, "original audio")
			if title := queryText(t, live, "SELECT title FROM Track WHERE id=1"); title != "Original" {
				t.Fatalf("live title = %q", title)
			}
			if entries, err := List(lib); err != nil || len(entries) != 0 {
				t.Fatalf("history after refused replacement = %+v, %v", entries, err)
			}
		})
	}
}

func TestHistoryKeepsBeforeWhenEnrolledDatabaseCannotBeSnapshottedAfterWrite(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"directory", "cannot capture non-regular database"},
		{"corrupt replacement", "file is not a database"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			lib, _, audio := fixture(t)
			path := filepath.Join(lib, "external-state.db")
			if err := copyDatabase(ctx, filepath.Join(lib, "Database2", "m.db"), path); err != nil {
				t.Fatal(err)
			}
			entry, err := Run(ctx, lib, "replacement", ScopeFiles, []string{audio}, func(ctx context.Context) error {
				if err := PreserveDatabase(ctx, path); err != nil {
					return err
				}
				if err := os.Remove(path); err != nil {
					return err
				}
				if err := os.WriteFile(audio, []byte("changed audio"), 0o600); err != nil {
					return err
				}
				if tc.name == "directory" {
					return os.Mkdir(path, 0o700)
				}
				return os.WriteFile(path, []byte("invalid native replacement"), 0o600)
			})
			if entry == nil || err == nil || !strings.Contains(err.Error(), "operation history is pending") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("unusable after snapshot = %+v, %v", entry, err)
			}
			assertHistoryEntry(t, lib, entry.ID, "pending")
			assertAudioBytes(t, audio, "changed audio")
			if review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{entry.ID}}); review != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("review without a usable after snapshot = %+v, %v", review, err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{entry.ID}})
			if err != nil || review.Blocked || len(review.Stores) != 1 || review.Stores[0] != "external-state" {
				t.Fatalf("recovery review after clearing obstruction = %+v, %v", review, err)
			}
			if _, err := Undo(ctx, lib, entry.ID, UndoOptions{Force: true, PlanToken: review.PlanToken}); err != nil {
				t.Fatal(err)
			}
			restored, err := db.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer restored.Close()
			if title := queryText(t, restored, "SELECT title FROM Track"); title != "Original" {
				t.Fatalf("recovered database title = %q", title)
			}
			assertAudioBytes(t, audio, "original audio")
		})
	}
}

func TestHistoryRefusesUnusableDatabaseBeforeWriting(t *testing.T) {
	for _, tc := range []struct {
		name      string
		path      string
		directory bool
		message   string
	}{
		{"corrupt Engine auxiliary database", "auxiliary.db", false, "file is not a database"},
		{"corrupt companion database", filepath.Join(".engine-cli", companion.TagsName), false, "file is not a database"},
		{"directory in place of companion database", filepath.Join(".engine-cli", companion.TagsName), true, "requires a regular database"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lib, live, audio := fixture(t)
			path := filepath.Join(lib, tc.path)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			const invalid = "unreadable SQLite image"
			if tc.directory {
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(path, []byte(invalid), 0o600); err != nil {
				t.Fatal(err)
			}
			entry, err := Run(t.Context(), lib, "track.edit", ScopeCollection, []string{audio}, func(context.Context) error {
				t.Fatal("write started before securing the database")
				return nil
			})
			if entry != nil || err == nil || !strings.Contains(err.Error(), "preserving library before operation") ||
				!strings.Contains(err.Error(), tc.message) {
				t.Fatalf("unpreservable database = %+v, %v", entry, err)
			}
			if tc.directory {
				if info, err := os.Stat(path); err != nil || !info.IsDir() {
					t.Fatalf("companion path = %v, %v", info, err)
				}
			} else {
				assertAudioBytes(t, path, invalid)
			}
			if title := queryText(t, live, "SELECT title FROM Track WHERE id=1"); title != "Original" {
				t.Fatalf("live title = %q", title)
			}
			assertAudioBytes(t, audio, "original audio")
			if entries, err := List(lib); err != nil || len(entries) != 0 {
				t.Fatalf("history after refusing the write = %+v, %v", entries, err)
			}
		})
	}
}

func TestHistoryRetainsRecoveryAfterCompanionReconciliationFails(t *testing.T) {
	for _, tc := range []struct{ name, message string }{
		{companion.TagsName, "reconciling custom tags"},
		{companion.ColorsName, "reconciling track colors"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lib, live, audio := fixture(t)
			ctx := t.Context()
			obstruction := filepath.Join(lib, ".engine-cli", tc.name)
			entry, err := Run(ctx, lib, "track.edit", ScopeCollection, []string{audio}, func(context.Context) error {
				if _, err := live.Exec("UPDATE Track SET title='Interrupted' WHERE id=1"); err != nil {
					return err
				}
				if err := os.WriteFile(audio, []byte("interrupted audio"), 0o600); err != nil {
					return err
				}
				if err := os.Mkdir(obstruction, 0o700); err != nil {
					return err
				}
				return context.Canceled
			})
			if entry == nil || progress.ErrorCode(err) != RecoveryRequiredCode || !errors.Is(err, context.Canceled) ||
				!strings.Contains(err.Error(), tc.message) {
				t.Fatalf("interrupted write = %+v, %v", entry, err)
			}
			assertHistoryEntry(t, lib, entry.ID, "pending")
			if next, err := Run(ctx, lib, "track.edit", ScopeCollection, nil, func(context.Context) error {
				t.Fatal("a new edit started while the collection was pending recovery")
				return nil
			}); next != nil || progress.ErrorCode(err) != RecoveryRequiredCode {
				t.Fatalf("next edit = %+v, %v", next, err)
			}
			if review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{entry.ID}}); review != nil ||
				err == nil || !strings.Contains(err.Error(), "reading the library to review recovery") {
				t.Fatalf("review with companion obstruction = %+v, %v", review, err)
			}
			assertAudioBytes(t, audio, "interrupted audio")
			if title := queryText(t, live, "SELECT title FROM Track WHERE id=1"); title != "Interrupted" {
				t.Fatalf("title before recovery = %q", title)
			}
			if err := os.Remove(obstruction); err != nil {
				t.Fatal(err)
			}
			review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{entry.ID}})
			if err != nil || review.Blocked || review.PlanToken == "" {
				t.Fatalf("review after removing the obstruction = %+v, %v", review, err)
			}
			if _, err := Undo(ctx, lib, entry.ID, UndoOptions{PlanToken: review.PlanToken}); progress.ErrorCode(err) != RecoveryRequiredCode {
				t.Fatalf("recovery without force = %v", err)
			}
			recovered, err := Undo(ctx, lib, entry.ID, UndoOptions{PlanToken: review.PlanToken, Force: true})
			if err != nil || recovered.State != "complete" || recovered.UndoOf != entry.ID {
				t.Fatalf("recovery receipt = %+v, %v", recovered, err)
			}
			if title := queryText(t, live, "SELECT title FROM Track WHERE id=1"); title != "Original" {
				t.Fatalf("recovered title = %q", title)
			}
			assertAudioBytes(t, audio, "original audio")
		})
	}
}

func TestHistoryRetainsBeforeWhenTheAfterSnapshotCannotReadAudio(t *testing.T) {
	lib, live, audio := fixture(t)
	ctx := t.Context()
	entry, err := Run(ctx, lib, "track.edit", ScopeCollection, []string{audio}, func(ctx context.Context) error {
		if _, err := live.ExecContext(ctx, "UPDATE Track SET title='Interrupted' WHERE id=1"); err != nil {
			return err
		}
		if err := os.Remove(audio); err != nil {
			return err
		}
		return os.Mkdir(audio, 0o700)
	})
	if entry == nil || err == nil || !strings.Contains(err.Error(), "operation history is pending") ||
		!strings.Contains(err.Error(), "no longer a regular file") {
		t.Fatalf("unreadable After snapshot = %+v, %v", entry, err)
	}
	assertHistoryEntry(t, lib, entry.ID, "pending")
	if title := queryText(t, live, "SELECT title FROM Track WHERE id=1"); title != "Interrupted" {
		t.Fatalf("title before recovery = %q", title)
	}
	if _, err := Undo(ctx, lib, entry.ID, UndoOptions{Force: true}); err == nil ||
		!strings.Contains(err.Error(), "no longer a regular file") {
		t.Fatalf("recovery while obstructed = %v", err)
	}
	assertHistoryEntry(t, lib, entry.ID, "pending")
	if err := os.Remove(audio); err != nil {
		t.Fatal(err)
	}
	review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{entry.ID}})
	if err != nil || review.Blocked || len(review.Files) != 1 || review.Files[0].Action != "restore" {
		t.Fatalf("recovery review = %+v, %v", review, err)
	}
	restored, err := Undo(ctx, lib, entry.ID, UndoOptions{Force: true, PlanToken: review.PlanToken})
	if err != nil || restored.UndoOf != entry.ID || restored.State != "complete" {
		t.Fatalf("recovery = %+v, %v", restored, err)
	}
	assertAudioBytes(t, audio, "original audio")
	if title := queryText(t, live, "SELECT title FROM Track WHERE id=1"); title != "Original" {
		t.Fatalf("recovered title = %q", title)
	}
}

func TestHistoryRefusesUnreadableAudioBeforeWriting(t *testing.T) {
	lib, live, audio := fixture(t)
	smartlistRestrict(t, audio, 0)
	entry, err := Run(t.Context(), lib, "track.edit", ScopeCollection, []string{audio}, func(context.Context) error {
		t.Fatal("write started without an audio snapshot")
		return nil
	})
	if entry != nil || !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "preserving library before operation") {
		t.Fatalf("unreadable audio = %+v, %v", entry, err)
	}
	if all, err := List(lib); err != nil || len(all) != 0 {
		t.Fatalf("unreadable audio created a history entry: %+v, %v", all, err)
	}
	if title := queryText(t, live, "SELECT title FROM Track WHERE id=1"); title != "Original" {
		t.Fatalf("refused edit changed the title to %q", title)
	}
	if err := os.Chmod(audio, 0o600); err != nil {
		t.Fatal(err)
	}
	assertAudioBytes(t, audio, "original audio")
}

func TestHistoryRetainsPendingEntryWhenItCannotPublishFinalRecord(t *testing.T) {
	lib, live, audio := fixture(t)
	ctx := t.Context()
	dir, err := storeDir(lib)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := Run(ctx, lib, "track.edit", ScopeCollection, []string{audio}, func(ctx context.Context) error {
		if _, err := live.ExecContext(ctx, "UPDATE Track SET title='Published' WHERE id=1"); err != nil {
			return err
		}
		if err := os.WriteFile(audio, []byte("published audio"), 0o600); err != nil {
			return err
		}
		smartlistRestrict(t, dir, 0o500)
		return nil
	})
	if entry == nil || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("unpublishable history record = %+v, %v", entry, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	assertHistoryEntry(t, lib, entry.ID, "pending")
	if title := queryText(t, live, "SELECT title FROM Track WHERE id=1"); title != "Published" {
		t.Fatalf("title before recovery = %q", title)
	}
	assertAudioBytes(t, audio, "published audio")
	review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{entry.ID}})
	if err != nil || review.Blocked || len(review.Files) != 1 || review.Files[0].Action != "restore" {
		t.Fatalf("review after publication failure = %+v, %v", review, err)
	}
	if restored, err := Undo(ctx, lib, entry.ID, UndoOptions{Force: true, PlanToken: review.PlanToken}); err != nil || restored.UndoOf != entry.ID {
		t.Fatalf("recovery after publication failure = %+v, %v", restored, err)
	}
	if title := queryText(t, live, "SELECT title FROM Track WHERE id=1"); title != "Original" {
		t.Fatalf("recovered title = %q", title)
	}
	assertAudioBytes(t, audio, "original audio")
}
