package history

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func TestPlaylistUndoWithAnExcludedTitle(t *testing.T) {
	for _, tt := range []struct {
		name       string
		firstColor string
		laterColor string
		conflict   bool
	}{
		{name: "rename alone", firstColor: "Red", laterColor: "Red"},
		{name: "title is the only conflict", firstColor: "Blue", laterColor: "Blue"},
		{name: "another included field conflicts", firstColor: "Blue", laterColor: "Amber", conflict: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			lib, d, _ := fixture(t)
			ctx := t.Context()
			if _, err := d.Exec("ALTER TABLE Playlist ADD COLUMN color TEXT; UPDATE Playlist SET color='Red'; CREATE UNIQUE INDEX playlist_title ON Playlist(title)"); err != nil {
				t.Fatal(err)
			}
			firstEdit, err := Run(ctx, lib, "playlist.edit", ScopeCollection, nil, func(ctx context.Context) error {
				_, err := d.ExecContext(ctx, "UPDATE Playlist SET title='New title', color=?", tt.firstColor)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Run(ctx, lib, "playlist.edit", ScopeCollection, nil, func(ctx context.Context) error {
				if _, err := d.ExecContext(ctx, "UPDATE Playlist SET title='Later title', color=?", tt.laterColor); err != nil {
					return err
				}
				_, err := d.ExecContext(ctx, "INSERT INTO Playlist(id,title) VALUES(2,'Favorites')")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			all, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{firstEdit.ID}})
			if err != nil || len(all.Conflicts) != 1 {
				t.Fatalf("unfiltered review = %+v, err = %v", all, err)
			}
			exclude := []string{all.Conflicts[0].Entity + "#title"}
			review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{firstEdit.ID}, Exclude: exclude})
			if err != nil {
				t.Fatal(err)
			}
			if tt.conflict {
				if len(review.Conflicts) != 1 || len(review.Conflicts[0].Fields) != 1 || review.Conflicts[0].Fields[0].Field != "color" {
					t.Fatalf("filtered conflicts = %+v", review.Conflicts)
				}
				if _, err := Undo(ctx, lib, firstEdit.ID, UndoOptions{Exclude: exclude}); progress.ErrorCode(err) != UndoConflictCode {
					t.Fatalf("expected refusal for included color, got %v", err)
				}
			} else {
				if len(review.Conflicts) != 0 {
					t.Fatalf("filtered conflicts = %+v", review.Conflicts)
				}
				if tt.firstColor == "Red" {
					if len(review.Changes) != 0 {
						t.Fatalf("filtered changes = %+v", review.Changes)
					}
				} else if len(review.Changes) != 1 || len(review.Changes[0].Fields) != 1 || review.Changes[0].Fields[0].Field != "color" {
					t.Fatalf("filtered changes = %+v", review.Changes)
				}
			}
			if _, err := Undo(ctx, lib, firstEdit.ID, UndoOptions{Exclude: exclude, Force: tt.conflict}); err != nil {
				t.Fatal(err)
			}
			var title, color string
			err = d.QueryRow("SELECT title, color FROM Playlist WHERE id=1").Scan(&title, &color)
			if err != nil || title != "Later title" || color != "Red" {
				t.Fatalf("title = %q, color = %q, err = %v", title, color, err)
			}
		})
	}
}

func TestForcedPlaylistUndoRefusesANameNowUsedByAnotherPlaylist(t *testing.T) {
	lib, d, audio := fixture(t)
	ctx := t.Context()
	if _, err := d.Exec("ALTER TABLE Playlist ADD COLUMN color TEXT; UPDATE Playlist SET color='Red'; CREATE UNIQUE INDEX playlist_title ON Playlist(title)"); err != nil {
		t.Fatal(err)
	}
	edit, err := Run(ctx, lib, "playlist.edit", ScopeCollection, []string{audio}, func(ctx context.Context) error {
		if _, err := d.ExecContext(ctx, "UPDATE Playlist SET title='Title from edit', color='Blue' WHERE id=1"); err != nil {
			return err
		}
		return os.WriteFile(audio, []byte("edited audio"), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec("UPDATE Playlist SET title='Later title', color='Amber' WHERE id=1; INSERT INTO Playlist VALUES(2,'Favorites','Green')"); err != nil {
		t.Fatal(err)
	}
	exclude := []string{selector("Playlist", []any{int64(1)}) + "#color"}
	review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{edit.ID}, Exclude: exclude})
	if err != nil || len(review.Conflicts) != 1 || len(review.Conflicts[0].Fields) != 1 ||
		review.Conflicts[0].Fields[0].Field != "title" || review.Conflicts[0].Restores != nil {
		t.Fatalf("review of unavailable playlist name = %+v, %v", review, err)
	}
	if result, err := Undo(ctx, lib, edit.ID, UndoOptions{
		Force: true, Exclude: exclude, PlanToken: review.PlanToken, Prepare: func(context.Context) error {
			t.Fatal("invalid restoration reached preparation")
			return nil
		},
	}); result != nil || err == nil || !strings.Contains(err.Error(), "UNIQUE constraint failed: Playlist.title") {
		t.Fatalf("undo with an occupied playlist name = %+v, %v", result, err)
	}
	if got := queryText(t, d, "SELECT title || ':' || color FROM Playlist WHERE id=1"); got != "Later title:Amber" {
		t.Fatalf("edited playlist = %q", got)
	}
	if got := queryText(t, d, "SELECT title || ':' || color FROM Playlist WHERE id=2"); got != "Favorites:Green" {
		t.Fatalf("other playlist = %q", got)
	}
	assertAudioBytes(t, audio, "edited audio")
	assertHistoryEntry(t, lib, edit.ID, "complete")
}

func TestForcedUndoCannotRestoreDeletedPlaylistUnderAnOccupiedName(t *testing.T) {
	lib, d, audio := fixture(t)
	ctx := t.Context()
	if _, err := d.Exec("CREATE UNIQUE INDEX playlist_title ON Playlist(title)"); err != nil {
		t.Fatal(err)
	}
	edit, err := Run(ctx, lib, "playlist.rename", ScopeCollection, []string{audio}, func(ctx context.Context) error {
		if _, err := d.ExecContext(ctx, "UPDATE Playlist SET title='Renamed' WHERE id=1"); err != nil {
			return err
		}
		return os.WriteFile(audio, []byte("edited audio"), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec("DELETE FROM Playlist WHERE id=1; INSERT INTO Playlist VALUES(2,'Favorites')"); err != nil {
		t.Fatal(err)
	}
	result, err := Undo(ctx, lib, edit.ID, UndoOptions{Force: true, Prepare: func(context.Context) error {
		t.Fatal("failed row restore reached preparation")
		return nil
	}})
	if result != nil || err == nil || !strings.Contains(err.Error(), "UNIQUE constraint failed: Playlist.title") {
		t.Fatalf("undo with an occupied playlist name = %+v, %v", result, err)
	}
	if count := queryText(t, d, "SELECT count(*) FROM Playlist WHERE id=1"); count != "0" {
		t.Fatalf("undo restored a deleted playlist: count = %q", count)
	}
	if title := queryText(t, d, "SELECT title FROM Playlist WHERE id=2"); title != "Favorites" {
		t.Fatalf("new playlist title = %q", title)
	}
	assertAudioBytes(t, audio, "edited audio")
	assertHistoryEntry(t, lib, edit.ID, "complete")
}
