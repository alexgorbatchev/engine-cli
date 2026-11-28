package history

import (
	"context"
	"database/sql"
	"os"
	"slices"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

// These tests undo a file tags write that took Artist B and an Album from the
// file, after later Track info saves and their undos and redos. Each Track
// column is restored or kept by which change set its current value.

func takeArtist(t *testing.T, lib string, d *sql.DB, file string) *Entry {
	t.Helper()
	e, err := Run(t.Context(), lib, fileTagsOperation, ScopeCollection, []string{file}, func(ctx context.Context) error {
		writeJSONTags(t, file, map[string]string{"title": "A", "genre": "House"}, 100)
		if _, err := d.Exec("UPDATE Track SET artist='B', album='Taken album', lastEditTime='t1' WHERE id=1"); err != nil {
			return err
		}
		return RecordFileChange(ctx, FileChange{Path: file, TrackID: 1, Fields: []FieldChange{{Field: "genre", From: "", To: "House"}}})
	})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func undoEntry(t *testing.T, lib, id string, opts UndoOptions) *Entry {
	t.Helper()
	e, err := Undo(t.Context(), lib, id, opts)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// undoBoth reviews and applies an undo of ids, reviewed or forced, and returns
// the review.
func undoBoth(t *testing.T, lib string, ids []string, force bool) *UndoReview {
	t.Helper()
	review, err := ReviewUndo(t.Context(), lib, UndoRequest{IDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	opts := UndoOptions{IDs: ids, PlanToken: review.PlanToken}
	if force {
		opts = UndoOptions{IDs: ids, Force: true}
	}
	undoEntry(t, lib, "", opts)
	return review
}

func lastEditTime(t *testing.T, d *sql.DB) string {
	t.Helper()
	var value string
	if err := d.QueryRow("SELECT lastEditTime FROM Track WHERE id=1").Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func reviewField(review *UndoReview, field string) (FieldChange, bool) {
	for _, change := range review.Changes {
		for _, f := range change.Fields {
			if f.Field == field {
				return f, true
			}
		}
	}
	return FieldChange{}, false
}

var policies = map[string]bool{"reviewed": false, "forced": true}

// A save of Artist C that was undone no longer owns Artist, so undoing the
// Take restores it although a later Comment save also changed the row.
func TestUndoOfFileTagsRestoresAColumnWhoseLaterSaveWasUndone(t *testing.T) {
	for name, force := range policies {
		t.Run(name, func(t *testing.T) {
			lib, d, file := fileBytesFixture(t)
			take := takeArtist(t, lib, d, file)
			save := trackUpdate(t, lib, d, "artist='C', lastEditTime='t2'")
			undoEntry(t, lib, save.ID, UndoOptions{})
			trackUpdate(t, lib, d, "comment='Later', lastEditTime='t3'")
			review := undoBoth(t, lib, []string{take.ID}, force)
			if f, ok := reviewField(review, "artist"); !ok || f.From != "B" || f.To != "Artist0" {
				t.Fatalf("review changes=%+v conflicts=%+v", review.Changes, review.Conflicts)
			}
			if _, artist, album, comment := trackRow(t, d); artist != "Artist0" || album != "Album0" || comment != "Later" || lastEditTime(t, d) != "t3" {
				t.Fatalf("artist %q album %q comment %q lastEditTime %q", artist, album, comment, lastEditTime(t, d))
			}
		})
	}
}

// Undoing the Take and the B → C save together, after a C → D save that was
// undone, a redo of it, and an undo of that redo. A redone D is a later edit
// of the B → C save: the review lists it and keeps it, and Undo anyway takes
// it back through that save's own undo, so the Take then restores Artist.
func TestUndoOfSeveralRecordsFollowsUndosAndRedosOfLaterSaves(t *testing.T) {
	for name, force := range policies {
		t.Run(name, func(t *testing.T) {
			for _, c := range []struct {
				name       string
				redo, undo bool
				later      bool
			}{
				{name: "undone save"},
				{name: "redone save", redo: true, later: true},
				{name: "undone redo", redo: true, undo: true},
			} {
				t.Run(c.name, func(t *testing.T) {
					lib, d, file := fileBytesFixture(t)
					take := takeArtist(t, lib, d, file)
					second := trackUpdate(t, lib, d, "artist='C', lastEditTime='t2'")
					third := trackUpdate(t, lib, d, "artist='D', lastEditTime='t3'")
					undo := undoEntry(t, lib, third.ID, UndoOptions{})
					if c.redo {
						redo := undoEntry(t, lib, undo.ID, UndoOptions{})
						if c.undo {
							undoEntry(t, lib, redo.ID, UndoOptions{})
						}
					}
					trackUpdate(t, lib, d, "comment='Later', lastEditTime='t4'")
					review := undoBoth(t, lib, []string{take.ID, second.ID}, force)
					listed := false
					for _, conflict := range review.Conflicts {
						listed = listed || (conflict.Record == second.ID && slices.Contains(conflict.Fields, FieldChange{Field: "artist", From: "C", To: "D"}))
					}
					want := "Artist0"
					if c.later && !force {
						want = "D"
					}
					if _, artist, album, comment := trackRow(t, d); listed != c.later || artist != want || album != "Album0" || comment != "Later" {
						t.Fatalf("artist %q album %q comment %q", artist, album, comment)
					}
				})
			}
		})
	}
}

// A redo of the reversed save makes it own Artist again, and undoing the redo
// gives Artist back to the Take, for a single-record undo too.
func TestUndoOfFileTagsFollowsARedoOfALaterSave(t *testing.T) {
	for name, force := range policies {
		t.Run(name, func(t *testing.T) {
			for _, undoRedo := range []bool{false, true} {
				lib, d, file := fileBytesFixture(t)
				take := takeArtist(t, lib, d, file)
				save := trackUpdate(t, lib, d, "artist='C', lastEditTime='t2'")
				redo := undoEntry(t, lib, undoEntry(t, lib, save.ID, UndoOptions{}).ID, UndoOptions{})
				want := "C"
				if undoRedo {
					undoEntry(t, lib, redo.ID, UndoOptions{})
					want = "Artist0"
				}
				trackUpdate(t, lib, d, "comment='Later', lastEditTime='t3'")
				undoBoth(t, lib, []string{take.ID}, force)
				if _, artist, album, _ := trackRow(t, d); artist != want || album != "Album0" {
					t.Fatalf("undo of redo %v: artist %q album %q", undoRedo, artist, album)
				}
			}
		})
	}
}

// Two saves whose Artist the person kept when undoing the rest of them leave
// the row as the Take wrote it, with the second save's Artist B. Undoing the
// Take meets no SQLite conflict and still keeps that Artist.
func TestUndoOfFileTagsKeepsAnArtistASelectiveUndoLeftInPlace(t *testing.T) {
	artist := "Track:" + keyIdentity([]any{int64(1)}) + "#artist"
	for name, force := range policies {
		t.Run(name, func(t *testing.T) {
			lib, d, file := fileBytesFixture(t)
			take := takeArtist(t, lib, d, file)
			first := trackUpdate(t, lib, d, "artist='C', comment='x', lastEditTime='t2'")
			undoEntry(t, lib, first.ID, UndoOptions{Exclude: []string{artist}})
			second := trackUpdate(t, lib, d, "artist='B', comment='y', lastEditTime='t3'")
			undoEntry(t, lib, second.ID, UndoOptions{Exclude: []string{artist}})
			if _, a, _, comment := trackRow(t, d); a != "B" || comment != "" || lastEditTime(t, d) != "t1" {
				t.Fatalf("before undo: artist %q comment %q lastEditTime %q", a, comment, lastEditTime(t, d))
			}
			review := undoBoth(t, lib, []string{take.ID}, force)
			if _, ok := reviewField(review, "artist"); ok || len(review.Conflicts) != 0 {
				t.Fatalf("review changes=%+v conflicts=%+v", review.Changes, review.Conflicts)
			}
			if _, a, album, _ := trackRow(t, d); a != "B" || album != "Album0" || lastEditTime(t, d) != "t0" {
				t.Fatalf("artist %q album %q lastEditTime %q", a, album, lastEditTime(t, d))
			}
		})
	}
}

// A value Engine DJ Desktop wrote, which no recorded change wrote, is kept,
// even when a later recorded change touched the row.
func TestUndoOfFileTagsKeepsAnOutsideEdit(t *testing.T) {
	for name, force := range policies {
		t.Run(name, func(t *testing.T) {
			lib, d, file := fileBytesFixture(t)
			take := takeArtist(t, lib, d, file)
			if _, err := d.Exec("UPDATE Track SET artist='Desktop' WHERE id=1"); err != nil {
				t.Fatal(err)
			}
			trackUpdate(t, lib, d, "comment='Later', lastEditTime='t2'")
			undoBoth(t, lib, []string{take.ID}, force)
			if _, artist, album, _ := trackRow(t, d); artist != "Desktop" || album != "Album0" {
				t.Fatalf("artist %q album %q", artist, album)
			}
		})
	}
}

// When a later change's saved database images are gone, history cannot say
// which columns it set. The review lists the Take's columns as later edits,
// even one whose value is the one the Take wrote; the reviewed undo keeps
// them and Undo anyway restores them.
func TestUndoOfFileTagsListsColumnsHistoryCannotAccountFor(t *testing.T) {
	for name, force := range policies {
		t.Run(name, func(t *testing.T) {
			lib, d, file := fileBytesFixture(t)
			take := takeArtist(t, lib, d, file)
			engine := take.After.Databases
			for _, set := range []string{"artist='C', lastEditTime='t2'", "artist='B', lastEditTime='t3'"} {
				later := trackUpdate(t, lib, d, set)
				for path := range engine {
					if err := os.Remove(later.After.Databases[path].Path); err != nil {
						t.Fatal(err)
					}
				}
			}
			// A direct undo, which neither keeps nor overwrites later changes, refuses.
			if _, err := Undo(t.Context(), lib, take.ID, UndoOptions{}); progress.ErrorCode(err) != UndoConflictCode {
				t.Fatalf("direct undo: %v", err)
			}
			review := undoBoth(t, lib, []string{take.ID}, force)
			var listed []string
			for _, c := range review.Conflicts {
				if c.Kind == "row" && c.Table == "Track" {
					for _, f := range c.Fields {
						listed = append(listed, f.Field)
					}
				}
			}
			slices.Sort(listed)
			if !slices.Equal(listed, []string{"album", "artist"}) {
				t.Fatalf("listed %v, conflicts=%+v", listed, review.Conflicts)
			}
			want := []string{"B", "Taken album"}
			if force {
				want = []string{"Artist0", "Album0"}
			}
			if _, artist, album, _ := trackRow(t, d); artist != want[0] || album != want[1] {
				t.Fatalf("artist %q album %q", artist, album)
			}
		})
	}
}
