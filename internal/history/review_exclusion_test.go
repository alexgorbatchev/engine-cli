package history

import (
	"context"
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
