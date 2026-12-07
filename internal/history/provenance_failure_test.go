package history

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func TestUndoKeepsSeparateLaterColumnOwnersWithLegacyTrackKeys(t *testing.T) {
	ctx := t.Context()
	lib, live, _ := fixture(t)
	if _, err := live.Exec(`ALTER TABLE Track DROP COLUMN originDatabaseUuid;
		ALTER TABLE Track DROP COLUMN originTrackId;
		ALTER TABLE Track ADD COLUMN album TEXT NOT NULL DEFAULT 'Original album';
		ALTER TABLE Track ADD COLUMN genre TEXT NOT NULL DEFAULT 'Original genre';
		INSERT INTO Track(id,title,path) VALUES (2,'Other track','other.mp3')`); err != nil {
		t.Fatal(err)
	}
	edit := func(statement string) string {
		t.Helper()
		entry, err := Run(ctx, lib, "track.edit", ScopeCollection, nil, func(ctx context.Context) error {
			_, err := live.ExecContext(ctx, statement)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return entry.ID
	}
	first := edit(`UPDATE Track SET title='Batch title',album='Batch album',genre='Batch genre' WHERE id=1`)
	newTitle := edit(`UPDATE Track SET title='Later title' WHERE id=1`)
	newAlbum := edit(`UPDATE Track SET album='Later album' WHERE id=1`)
	other := edit(`UPDATE Track SET title='Later other track' WHERE id=2`)
	if outcome, err := Undo(ctx, lib, first, UndoOptions{}); outcome != nil || progress.ErrorCode(err) != UndoConflictCode {
		t.Fatalf("undo without conflict resolution: %+v, %v", outcome, err)
	}
	review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{first}})
	if err != nil || review.Blocked || len(review.Conflicts) != 1 || len(review.Changes) != 1 {
		t.Fatalf("conflicting track review = %+v, %v", review, err)
	}
	conflict := review.Conflicts[0]
	if conflict.TrackID != 1 || len(conflict.Fields) != 2 || conflict.Fields[0].Field != "title" || conflict.Fields[1].Field != "album" {
		t.Fatalf("conflict fields = %+v", conflict)
	}
	if change := review.Changes[0]; change.TrackID != 1 || len(change.Fields) != 1 || change.Fields[0].Field != "genre" {
		t.Fatalf("independently restorable change = %+v", change)
	}
	if _, err := Undo(ctx, lib, first, UndoOptions{KeepLater: true, PlanToken: review.PlanToken}); err != nil {
		t.Fatal(err)
	}
	if got := queryText(t, live, `SELECT title || ':' || album || ':' || genre FROM Track WHERE id=1`); got != "Later title:Later album:Original genre" {
		t.Fatalf("undo did not preserve both later column owners: %q", got)
	}
	if got := queryText(t, live, `SELECT title FROM Track WHERE id=2`); got != "Later other track" {
		t.Fatalf("undo changed the unrelated track: %q", got)
	}
	entries, err := List(lib)
	if err != nil || len(entries) != 5 {
		t.Fatalf("history = %+v, %v", entries, err)
	}
	for i, id := range []string{other, newAlbum, newTitle} {
		if entry := entries[i+1]; entry.ID != id || entry.State != "complete" || entry.UndoneBy != "" {
			t.Fatalf("undo changed a later receipt: %+v", entry)
		}
	}
}

func TestUndoRefusesUnreadableLaterTrackProvenance(t *testing.T) {
	for _, tc := range []struct {
		name         string
		damagedImage string
	}{
		{name: "before snapshot is not SQLite", damagedImage: "before"},
		{name: "after snapshot is not SQLite", damagedImage: "after"},
		{name: "after snapshot has no Track key", damagedImage: "unkeyed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lib, live, audio := fixture(t)
			ctx := t.Context()
			earlier, err := Run(ctx, lib, "track.edit", ScopeCollection, []string{audio}, func(context.Context) error {
				if _, err := live.Exec("UPDATE Track SET title='Earlier edit' WHERE id=1"); err != nil {
					return err
				}
				return os.WriteFile(audio, []byte("retained audio"), 0o600)
			})
			if err != nil {
				t.Fatal(err)
			}
			later, err := Run(ctx, lib, "track.edit", ScopeCollection, nil, func(context.Context) error {
				_, err := live.Exec("UPDATE Track SET title='Later edit' WHERE id=1")
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			main := filepath.Join(lib, "Database2", "m.db")
			damaged := later.After.Databases[main].Path
			if tc.damagedImage == "before" {
				damaged = later.Before.Databases[main].Path
			}
			wantError := "file is not a database"
			if tc.damagedImage == "unkeyed" {
				image, err := db.Open(damaged)
				if err != nil {
					t.Fatal(err)
				}
				_, editErr := image.Exec("DROP TABLE Track; CREATE TABLE Track(id INTEGER, title TEXT)")
				closeErr := image.Close()
				if editErr != nil || closeErr != nil {
					t.Fatalf("saved image edit = %v, close = %v", editErr, closeErr)
				}
				wantError = "track table without a primary key"
			} else if err := os.WriteFile(damaged, []byte("unreadable SQLite image"), 0o600); err != nil {
				t.Fatal(err)
			}
			if review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{earlier.ID}}); review != nil ||
				err == nil || !strings.Contains(err.Error(), wantError) {
				t.Fatalf("review of older edit = %+v, %v; want %q", review, err, wantError)
			}
			if result, err := Undo(ctx, lib, earlier.ID, UndoOptions{Force: true, Prepare: func(context.Context) error {
				t.Fatal("Undo reached preparation with damaged later evidence")
				return nil
			}}); result != nil || err == nil || !strings.Contains(err.Error(), wantError) {
				t.Fatalf("forced Undo of older edit = %+v, %v; want %q", result, err, wantError)
			}
			if title := queryText(t, live, "SELECT title FROM Track WHERE id=1"); title != "Later edit" {
				t.Fatalf("live title = %q", title)
			}
			assertAudioBytes(t, audio, "retained audio")
			assertTwoCompletedEdits(t, lib, earlier.ID, later.ID)
		})
	}
}

func TestReviewedUndoKeepsTrackTitleWhenLaterSnapshotIsMissing(t *testing.T) {
	lib, live, audio := fixture(t)
	ctx := t.Context()
	earlier, err := Run(ctx, lib, "track.edit", ScopeCollection, []string{audio}, func(context.Context) error {
		if _, err := live.Exec("UPDATE Track SET title='Earlier edit' WHERE id=1"); err != nil {
			return err
		}
		return os.WriteFile(audio, []byte("rewritten audio"), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	later, err := Run(ctx, lib, "track.edit", ScopeCollection, nil, func(context.Context) error {
		_, err := live.Exec("UPDATE Track SET title='Later edit' WHERE id=1")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	main := filepath.Join(lib, "Database2", "m.db")
	if err := os.Remove(later.After.Databases[main].Path); err != nil {
		t.Fatal(err)
	}
	// The live title matches the earlier write, but missing evidence prevents
	// attributing ownership of that value to it.
	if _, err := live.Exec("UPDATE Track SET title='Earlier edit' WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{earlier.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if len(review.Conflicts) != 1 || review.Conflicts[0].TrackID != 1 || review.Conflicts[0].Blocking {
		t.Fatalf("review conflicts = %+v; want one nonblocking track conflict", review.Conflicts)
	}
	if len(review.Files) != 1 || review.Files[0].Path != audio || review.Files[0].Action != "restore" {
		t.Fatalf("review files = %+v; want the independent audio restore", review.Files)
	}
	assertTwoCompletedEdits(t, lib, earlier.ID, later.ID)
	undone, err := Undo(ctx, lib, earlier.ID, UndoOptions{PlanToken: review.PlanToken, KeepLater: true})
	if err != nil {
		t.Fatal(err)
	}
	if title := queryText(t, live, "SELECT title FROM Track WHERE id=1"); title != "Earlier edit" {
		t.Fatalf("live title = %q; want the retained title", title)
	}
	assertAudioBytes(t, audio, "original audio")
	entries, err := List(lib)
	if err != nil || len(entries) != 3 ||
		entries[0].ID != undone.ID || entries[0].State != "complete" ||
		entries[1].ID != later.ID || entries[1].State != "complete" || entries[1].UndoneBy != "" ||
		entries[2].ID != earlier.ID || entries[2].UndoneBy != undone.ID {
		t.Fatalf("history = %+v, %v", entries, err)
	}
}
