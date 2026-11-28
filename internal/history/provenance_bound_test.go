package history

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
)

// cycles is how many Artist saves and their undos the long history holds.
const cycles = 60

// otherTrackUpdate records one save of a track the undone record never touched.
func otherTrackUpdate(t *testing.T, lib string, d *sql.DB, comment string) {
	t.Helper()
	if _, err := Run(t.Context(), lib, "track.update", ScopeCollection, nil, func(context.Context) error {
		_, err := d.Exec("UPDATE Track SET comment=?, lastEditTime=? WHERE id=2", comment, comment)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func addOtherTrack(t *testing.T, d *sql.DB) {
	t.Helper()
	if _, err := d.Exec("INSERT INTO Track (id, title, path, originDatabaseUuid, originTrackId, fileBytes, artist, album, comment, lastEditTime) VALUES (2, 'Other', 'other.mp3', 'origin', 8, 100, 'Other artist', 'Other album', '', 't0')"); err != nil {
		t.Fatal(err)
	}
}

// Undoing a Take after a long history of Artist saves, each undone, and saves
// of another track reads each snapshot pair of the track once, never one of
// the other track's saves, and looks up one owner per column an undo changed:
// the work grows with the history, not with its square.
func TestUndoProvenanceIsLinearInALongHistory(t *testing.T) {
	lib, d, file := fileBytesFixture(t)
	addOtherTrack(t, d)
	take := takeArtist(t, lib, d, file)
	for i := range cycles {
		save := trackUpdate(t, lib, d, fmt.Sprintf("artist='C%d', lastEditTime='s%d'", i, i))
		undoEntry(t, lib, save.ID, UndoOptions{})
		otherTrackUpdate(t, lib, d, fmt.Sprintf("other %d", i))
	}
	dir, err := storeDir(lib)
	if err != nil {
		t.Fatal(err)
	}
	all, err := entries(dir)
	if err != nil {
		t.Fatal(err)
	}
	engine := filepath.Join(lib, "Database2", "m.db")
	p := newTrackProvenance(engine, all, []*Entry{take})
	decisions, err := p.decide(t.Context(), take.ID, engine, [][]any{{int64(1)}})
	if err != nil {
		t.Fatal(err)
	}
	if len(decisions) != 0 {
		t.Fatalf("decisions %+v", decisions)
	}
	if want := 1 + 2*cycles; p.opened != want {
		t.Fatalf("read %d snapshot pairs, want %d", p.opened, want)
	}
	// Each undo changes Artist and lastEditTime, one owner lookup each.
	if want := 2 * cycles; p.walked != want {
		t.Fatalf("looked up %d owners, want %d", p.walked, want)
	}
	undoBoth(t, lib, []string{take.ID}, false)
	if _, artist, album, _ := trackRow(t, d); artist != "Artist0" || album != "Album0" {
		t.Fatalf("artist %q album %q", artist, album)
	}
}

// An entry whose saved images are missing but whose recorded changes show it
// never touched the track does not make the track's columns unresolved. One
// without recorded changes might have, so it does.
func TestUndoOfFileTagsIgnoresAMissingSnapshotOfAnotherTrack(t *testing.T) {
	for _, recorded := range []bool{true, false} {
		t.Run(fmt.Sprintf("recorded %v", recorded), func(t *testing.T) {
			lib, d, file := fileBytesFixture(t)
			addOtherTrack(t, d)
			take := takeArtist(t, lib, d, file)
			otherTrackUpdate(t, lib, d, "Later")
			dir, err := storeDir(lib)
			if err != nil {
				t.Fatal(err)
			}
			all, err := entries(dir)
			if err != nil {
				t.Fatal(err)
			}
			engine := filepath.Join(lib, "Database2", "m.db")
			other := all[0]
			if err := removeDatabase(other.After.Databases[engine].Path); err != nil {
				t.Fatal(err)
			}
			if !recorded {
				other.Entities = nil
				if err := writeEntry(dir, &other); err != nil {
					t.Fatal(err)
				}
			}
			review := undoBoth(t, lib, []string{take.ID}, false)
			want := []string{"Artist0", "Album0"}
			if !recorded {
				want = []string{"B", "Taken album"}
			}
			if conflicted := len(review.Conflicts) > 0; conflicted == recorded {
				t.Fatalf("conflicts %+v", review.Conflicts)
			}
			if _, artist, album, _ := trackRow(t, d); artist != want[0] || album != want[1] {
				t.Fatalf("artist %q album %q", artist, album)
			}
		})
	}
}
