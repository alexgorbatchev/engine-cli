package history

import (
	"context"
	"errors"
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

func TestUndoRestoresRemovedAudioOnlyAfterItsDirectoryBecomesWritable(t *testing.T) {
	for _, interrupted := range []bool{false, true} {
		name := "undo a completed edit"
		if interrupted {
			name = "recover an interrupted edit"
		}
		t.Run(name, func(t *testing.T) {
			lib, live, audio := fixture(t)
			ctx := t.Context()
			music := filepath.Join(lib, "Music")
			if err := os.Mkdir(music, 0o700); err != nil {
				t.Fatal(err)
			}
			removed := filepath.Join(music, "track.mp3")
			if err := os.Rename(audio, removed); err != nil {
				t.Fatal(err)
			}
			entry, err := Run(ctx, lib, "track.edit", ScopeCollection, []string{removed}, func(ctx context.Context) error {
				if _, err := live.ExecContext(ctx, "UPDATE Track SET title='Edited' WHERE id=1"); err != nil {
					return err
				}
				if err := os.Remove(removed); err != nil {
					return err
				}
				if interrupted {
					return RequireRecovery(ctx)
				}
				return nil
			})
			state := "complete"
			if interrupted {
				state = "pending"
				if progress.ErrorCode(err) != RecoveryRequiredCode {
					t.Fatalf("interrupted edit = %+v, %v", entry, err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			assertHistoryEntry(t, lib, entry.ID, state)
			review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{entry.ID}})
			if err != nil || review.Blocked || len(review.Files) != 1 || review.Files[0].Action != "restore" {
				t.Fatalf("restore review = %+v, %v", review, err)
			}
			smartlistRestrict(t, music, 0o500)
			options := UndoOptions{Force: interrupted, PlanToken: review.PlanToken}
			if result, err := Undo(ctx, lib, entry.ID, options); result != nil || !errors.Is(err, os.ErrPermission) {
				t.Fatalf("restore into read-only directory = %+v, %v", result, err)
			}
			assertHistoryEntry(t, lib, entry.ID, state)
			if contents, err := os.ReadDir(music); err != nil || len(contents) != 0 {
				t.Fatalf("failed restore left files: %v, %v", contents, err)
			}
			if title := queryText(t, live, "SELECT title FROM Track WHERE id=1"); title != "Edited" {
				t.Fatalf("failed restore changed title to %q", title)
			}
			if err := os.Chmod(music, 0o700); err != nil {
				t.Fatal(err)
			}
			restored, err := Undo(ctx, lib, entry.ID, options)
			if err != nil || restored.State != "complete" || restored.UndoOf != entry.ID {
				t.Fatalf("retry restore = %+v, %v", restored, err)
			}
			assertAudioBytes(t, removed, "original audio")
			if title := queryText(t, live, "SELECT title FROM Track WHERE id=1"); title != "Original" {
				t.Fatalf("restored title = %q", title)
			}
		})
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
	for _, selector := range []string{
		`Track`, `:["SQLITE_INTEGER:1"]`, `Track:[]`, `Track:["SQLITE_INTEGER:x"]`, `Track:["SQLITE_FLOAT:x"]`,
		`Track:["SQLITE_TEXT:x"]`, `Track:["SQLITE_BLOB:x"]`, `Track:["unknown:1"]`,
	} {
		if _, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{edit.ID}, Exclude: []string{selector}}); progress.ErrorCode(err) != "invalid_parameters" {
			t.Fatalf("selector %s: %v", selector, err)
		}
	}
	if result, err := Undo(ctx, lib, edit.ID, UndoOptions{Force: true, Exclude: []string{`Track:["SQLITE_INTEGER", "SQLITE_BLOB:0"]`}}); result != nil || progress.ErrorCode(err) != "invalid_parameters" {
		t.Fatalf("undo with malformed selector = %+v, %v", result, err)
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

func TestUndoGroupRefusesOverlappingFileChangesBeforePreparing(t *testing.T) {
	lib, db, file := fixture(t)
	ctx := context.Background()
	var ids []string
	for _, value := range []string{"First edit", "Second edit"} {
		edit, err := Run(ctx, lib, "track.edit", ScopeCollection, []string{file}, func(context.Context) error {
			if _, err := db.Exec("UPDATE Track SET title=? WHERE id=1", value); err != nil {
				return err
			}
			return os.WriteFile(file, []byte(value), 0o600)
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, edit.ID)
	}
	if result, err := ReviewUndo(ctx, lib, UndoRequest{IDs: ids, Force: true}); result != nil ||
		progress.ErrorCode(err) != UndoConflictCode || !strings.Contains(err.Error(), "change the same file") {
		t.Fatalf("overlapping review = %+v, %v", result, err)
	}
	if result, err := Undo(ctx, lib, "", UndoOptions{IDs: ids, Force: true, Prepare: func(context.Context) error {
		t.Fatal("overlapping group reached preparation")
		return nil
	}}); result != nil || progress.ErrorCode(err) != UndoConflictCode {
		t.Fatalf("overlapping undo = %+v, %v", result, err)
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != "Second edit" {
		t.Fatalf("live audio = %q, %v", got, err)
	}
	if title := queryText(t, db, "SELECT title FROM Track WHERE id=1"); title != "Second edit" {
		t.Fatalf("live title = %q", title)
	}
	assertTwoCompletedEdits(t, lib, ids[0], ids[1])
}

func TestUndoGroupRestoresDisjointFilesAndRefusesAPartiallyPreparedPlan(t *testing.T) {
	for _, damaged := range []bool{false, true} {
		name := "restores both files and Redo"
		if damaged {
			name = "older audio snapshot missing"
		}
		t.Run(name, func(t *testing.T) {
			lib, db, file := fixture(t)
			ctx := context.Background()
			secondFile := filepath.Join(lib, "another.mp3")
			if err := os.WriteFile(secondFile, []byte("another audio"), 0o600); err != nil {
				t.Fatal(err)
			}
			first, err := Run(ctx, lib, "track.edit", ScopeCollection, []string{file}, func(context.Context) error {
				if _, err := db.Exec("UPDATE Track SET title='Edited' WHERE id=1"); err != nil {
					return err
				}
				return os.WriteFile(file, []byte("edited audio"), 0o600)
			})
			if err != nil {
				t.Fatal(err)
			}
			moved := filepath.Join(lib, "moved.mp3")
			second, err := Run(ctx, lib, "track.move", ScopeCollection, nil, func(ctx context.Context) error {
				if _, err := db.Exec("UPDATE Playlist SET title='Changed' WHERE id=1"); err != nil {
					return err
				}
				return MoveFile(ctx, secondFile, moved)
			})
			if err != nil {
				t.Fatal(err)
			}
			if damaged {
				dir, err := storeDir(lib)
				if err != nil {
					t.Fatal(err)
				}
				object := filepath.Join(dir, "objects", first.Before.Files[file].Hash)
				if err := os.Remove(object); err != nil {
					t.Fatal(err)
				}
			}
			ids := []string{first.ID, second.ID}
			review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: ids})
			if damaged {
				if review != nil || err == nil || !strings.Contains(err.Error(), "is missing or damaged") {
					t.Fatalf("damaged review = %+v, %v", review, err)
				}
				if result, err := Undo(ctx, lib, "", UndoOptions{IDs: ids, Force: true}); result != nil || err == nil ||
					!strings.Contains(err.Error(), "is missing or damaged") {
					t.Fatalf("damaged undo = %+v, %v", result, err)
				}
				assertTwoCompletedEdits(t, lib, first.ID, second.ID)
			} else {
				if err != nil {
					t.Fatal(err)
				}
				undo, err := Undo(ctx, lib, "", UndoOptions{IDs: ids, PlanToken: review.PlanToken})
				if err != nil {
					t.Fatal(err)
				}
				if got, err := os.ReadFile(file); err != nil || string(got) != "original audio" {
					t.Fatalf("restored audio = %q, %v", got, err)
				}
				if got, err := os.ReadFile(secondFile); err != nil || string(got) != "another audio" {
					t.Fatalf("restored move = %q, %v", got, err)
				}
				if title := queryText(t, db, "SELECT title FROM Track WHERE id=1"); title != "Original" {
					t.Fatalf("restored title = %q", title)
				}
				if status, err := UndoStatus(lib, review.PlanToken); err != nil || status.State != "applied" || status.HistoryID != undo.ID {
					t.Fatalf("group receipt = %+v, %v", status, err)
				}
				if _, err := Undo(ctx, lib, undo.ID, UndoOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := os.ReadFile(file); err != nil || string(got) != "edited audio" {
				t.Fatalf("live edited audio = %q, %v", got, err)
			}
			if got, err := os.ReadFile(moved); err != nil || string(got) != "another audio" {
				t.Fatalf("live moved audio = %q, %v", got, err)
			}
			if title := queryText(t, db, "SELECT title FROM Track WHERE id=1"); title != "Edited" {
				t.Fatalf("live track title = %q", title)
			}
			if title := queryText(t, db, "SELECT title FROM Playlist WHERE id=1"); title != "Changed" {
				t.Fatalf("live playlist title = %q", title)
			}
		})
	}
}

func assertTwoCompletedEdits(t *testing.T, lib, first, second string) {
	t.Helper()
	entries, err := List(lib)
	if err != nil || len(entries) != 2 || entries[0].ID != second || entries[1].ID != first ||
		entries[0].State != "complete" || entries[1].State != "complete" {
		t.Fatalf("history = %+v, %v", entries, err)
	}
}

func TestUndoLeavesExternalChangesMadeWhilePreparing(t *testing.T) {
	for _, target := range []string{"audio", "audio path", "database"} {
		t.Run(target, func(t *testing.T) {
			lib, db, file := fixture(t)
			ctx := t.Context()
			edit, err := Run(ctx, lib, "track.edit", ScopeCollection, []string{file}, func(context.Context) error {
				if _, err := db.Exec("UPDATE Track SET title='Edited' WHERE id=1"); err != nil {
					return err
				}
				return os.WriteFile(file, []byte("edited audio"), 0o600)
			})
			if err != nil {
				t.Fatal(err)
			}
			review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{edit.ID}})
			if err != nil {
				t.Fatal(err)
			}
			wantTitle, wantAudio := "Edited", "edited audio"
			var wantError string
			result, undoErr := Undo(ctx, lib, edit.ID, UndoOptions{PlanToken: review.PlanToken, Prepare: func(context.Context) error {
				switch target {
				case "audio":
					wantError, wantAudio = "file changed while preparing undo", "external audio"
					return os.WriteFile(file, []byte(wantAudio), 0o600)
				case "audio path":
					wantError = "no longer a regular file"
					if err := os.Rename(file, file+".retained"); err != nil {
						return err
					}
					return os.Mkdir(file, 0o700)
				case "database":
					wantError, wantTitle = "database changed while preparing undo", "External edit"
					_, err := db.Exec("UPDATE Track SET title=? WHERE id=1", wantTitle)
					return err
				default:
					t.Fatalf("unknown fixture %q", target)
					return nil
				}
			}})
			if result != nil || undoErr == nil || wantError == "" || !strings.Contains(undoErr.Error(), wantError) {
				t.Fatalf("Undo accepted changed %s: %+v, %v", target, result, undoErr)
			}
			if target == "audio path" {
				if info, err := os.Stat(file); err != nil || !info.IsDir() {
					t.Fatalf("Undo replaced external directory: %v, %v", info, err)
				}
				file += ".retained"
			}
			if got, err := os.ReadFile(file); err != nil || string(got) != wantAudio {
				t.Fatalf("live audio = %q, %v", got, err)
			}
			if got := queryText(t, db, "SELECT title FROM Track WHERE id=1"); got != wantTitle {
				t.Fatalf("live title = %q, want %q", got, wantTitle)
			}
			assertHistoryEntry(t, lib, edit.ID, "complete")
			if status, err := UndoStatus(lib, review.PlanToken); err != nil || status.State != "not_applied" {
				t.Fatalf("refused Undo outcome = %+v, %v", status, err)
			}
		})
	}
}
