package history

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

// sizedLibrary is a library whose track 1 is song.mp3 (100 bytes of "a") and
// track 2 is other.mp3 (50 bytes of "o"), each with its stored fileBytes.
type sizedLibrary struct {
	t           *testing.T
	lib         string
	d           *sql.DB
	song, other string
}

func newSizedLibrary(t *testing.T) *sizedLibrary {
	t.Helper()
	lib, d, song := fixture(t)
	l := &sizedLibrary{t: t, lib: lib, d: d, song: song, other: filepath.Join(lib, "other.mp3")}
	l.put(l.song, "a", 100)
	l.put(l.other, "o", 50)
	l.exec(`ALTER TABLE Track ADD COLUMN fileBytes INTEGER; ALTER TABLE Track ADD COLUMN lastEditTime TEXT;
		UPDATE Track SET fileBytes=100, lastEditTime='t0';
		INSERT INTO Track VALUES(2,'Other','other.mp3','origin',8,50,'t0');
		CREATE TRIGGER stamp AFTER UPDATE ON Track BEGIN UPDATE Track SET title=title||'!' WHERE id=NEW.id AND NEW.lastEditTime='stamp'; END`)
	return l
}

func (l *sizedLibrary) exec(query string, args ...any) {
	l.t.Helper()
	if _, err := l.d.Exec(query, args...); err != nil {
		l.t.Fatal(err)
	}
}

func (l *sizedLibrary) put(path, letter string, size int) {
	l.t.Helper()
	if err := os.WriteFile(path, []byte(strings.Repeat(letter, size)), 0o600); err != nil {
		l.t.Fatal(err)
	}
}

func (l *sizedLibrary) run(scope Scope, operation func(context.Context) error) *Entry {
	l.t.Helper()
	e, err := Run(l.t.Context(), l.lib, "track.tags.edit", scope, nil, operation)
	if err != nil {
		l.t.Fatal(err)
	}
	return e
}

// replace preserves and rewrites the song, as a tag write does.
func (l *sizedLibrary) replace(ctx context.Context, letter string, size int) error {
	if err := Preserve(ctx, l.song); err != nil {
		return err
	}
	l.put(l.song, letter, size)
	return nil
}

// write rewrites the song and its row in one recorded operation.
func (l *sizedLibrary) write(letter string, size int) *Entry {
	l.t.Helper()
	return l.run(ScopeCollection, func(ctx context.Context) error {
		if err := l.replace(ctx, letter, size); err != nil {
			return err
		}
		_, err := l.d.ExecContext(ctx, "UPDATE Track SET fileBytes=?, lastEditTime=? WHERE id=1", size, "t-"+letter)
		return err
	})
}

func (l *sizedLibrary) undo(id string, opts UndoOptions) *Entry {
	l.t.Helper()
	e, err := Undo(l.t.Context(), l.lib, id, opts)
	if err != nil {
		l.t.Fatal(err)
	}
	return e
}

func (l *sizedLibrary) stored(id int) (size int64) {
	l.t.Helper()
	if err := l.d.QueryRow("SELECT fileBytes FROM Track WHERE id=?", id).Scan(&size); err != nil {
		l.t.Fatal(err)
	}
	return size
}

// expect checks the song's content and that its track stores its size.
func (l *sizedLibrary) expect(letter string, size int) {
	l.t.Helper()
	data, err := os.ReadFile(l.song)
	if err != nil || string(data) != strings.Repeat(letter, size) {
		l.t.Fatalf("song holds %d bytes of %.1q (%v), want %d of %q", len(data), data, err, size, letter)
	}
	if got := l.stored(1); got != int64(size) {
		l.t.Fatalf("fileBytes %d, file %d bytes", got, size)
	}
	if got := l.stored(2); got != 50 {
		l.t.Fatalf("other track's fileBytes %d, want 50", got)
	}
}

func TestUndoLeavesTheStoredSizeOfTheFileItLeaves(t *testing.T) {
	force, keep := UndoOptions{Force: true}, UndoOptions{KeepLater: true}
	tests := []struct {
		name string
		run  func(*sizedLibrary)
	}{
		{"plain undo of a larger file", func(l *sizedLibrary) {
			e := l.write("b", 130)
			l.undo(e.ID, UndoOptions{})
			l.expect("a", 100)
		}},
		{"plain undo of a smaller file, then redo", func(l *sizedLibrary) {
			e := l.write("b", 70)
			u := l.undo(e.ID, UndoOptions{})
			l.expect("a", 100)
			l.undo(u.ID, UndoOptions{})
			l.expect("b", 70)
		}},
		{"plain undo of a file whose row another application resized", func(l *sizedLibrary) {
			e := l.write("b", 100)
			l.exec("UPDATE Track SET fileBytes=160 WHERE id=1")
			l.undo(e.ID, UndoOptions{})
			l.expect("a", 100)
		}},
		{"plain undo of a record that only replaced the file", func(l *sizedLibrary) {
			e := l.run(ScopeCollection, func(ctx context.Context) error { return l.replace(ctx, "b", 130) })
			l.exec("UPDATE Track SET fileBytes=130 WHERE id=1")
			u := l.undo(e.ID, UndoOptions{})
			l.expect("a", 100)
			l.undo(u.ID, UndoOptions{})
			l.expect("b", 130)
		}},
		{"forced undo below a larger and a smaller write", func(l *sizedLibrary) {
			for _, later := range []int{160, 60} {
				e := l.write("b", 100)
				l.write("c", later)
				u := l.undo(e.ID, force)
				l.expect("a", 100)
				l.undo(u.ID, UndoOptions{})
				l.expect("c", later)
				l.write("a", 100)
			}
		}},
		{"two records undone oldest first", func(l *sizedLibrary) {
			first, second := l.write("b", 100), l.write("c", 160)
			l.undo(first.ID, force)
			l.expect("a", 100)
			l.undo(second.ID, force)
			l.expect("b", 100)
		}},
		{"three sizes undone out of order", func(l *sizedLibrary) {
			first, second, third := l.write("b", 130), l.write("c", 130), l.write("d", 90)
			l.undo(second.ID, force)
			l.expect("b", 130)
			l.undo(first.ID, force)
			l.expect("a", 100)
			l.undo(third.ID, force)
			l.expect("c", 130)
		}},
		{"later row edit kept while the file is restored", func(l *sizedLibrary) {
			e := l.write("b", 130)
			l.exec("UPDATE Track SET title='Later', lastEditTime='t-later' WHERE id=1")
			l.undo(e.ID, keep)
			l.expect("a", 100)
			var title, edited string
			if err := l.d.QueryRow("SELECT title, lastEditTime FROM Track WHERE id=1").Scan(&title, &edited); err != nil || title != "Later" || edited != "t-later" {
				l.t.Fatalf("kept row: title %q lastEditTime %q (%v)", title, edited, err)
			}
		}},
		{"later file kept while the row is restored", func(l *sizedLibrary) {
			e := l.write("b", 130)
			l.put(l.song, "c", 160)
			l.undo(e.ID, keep)
			l.expect("c", 160)
		}},
		{"excluded row and excluded size", func(l *sizedLibrary) {
			for _, field := range []string{"", "#fileBytes"} {
				e := l.write("b", 130)
				l.undo(e.ID, UndoOptions{Exclude: []string{selector("Track", []any{int64(1)}) + field}})
				l.expect("a", 100)
			}
		}},
		{"later deleted file restored", func(l *sizedLibrary) {
			e := l.write("b", 100)
			l.exec("UPDATE Track SET fileBytes=160 WHERE id=1")
			if err := os.Remove(l.song); err != nil {
				l.t.Fatal(err)
			}
			l.undo(e.ID, force)
			l.expect("a", 100)
		}},
		{"partial batch restores only the file it wrote", func(l *sizedLibrary) {
			refused := errors.New("second write refused")
			e, err := Run(l.t.Context(), l.lib, "track.tags.edit", ScopeCollection, nil, func(ctx context.Context) error {
				if err := l.replace(ctx, "b", 100); err != nil {
					return err
				}
				if err := Preserve(ctx, l.other); err != nil {
					return err
				}
				_, err := l.d.ExecContext(ctx, "UPDATE Track SET lastEditTime='t-b' WHERE id=1")
				return errors.Join(err, refused)
			})
			if !errors.Is(err, refused) || e.State != "failed" {
				l.t.Fatalf("batch %+v %v", e, err)
			}
			l.write("c", 160)
			l.undo(e.ID, force)
			l.expect("a", 100)
		}},
		{"records of different files undone together", func(l *sizedLibrary) {
			first := l.write("b", 100)
			second := l.run(ScopeCollection, func(ctx context.Context) error {
				if err := Preserve(ctx, l.other); err != nil {
					return err
				}
				l.put(l.other, "p", 50)
				_, err := l.d.ExecContext(ctx, "UPDATE Track SET lastEditTime='t-p' WHERE id=2")
				return err
			})
			l.exec("UPDATE Track SET fileBytes=fileBytes+7")
			l.undo("", UndoOptions{IDs: []string{first.ID, second.ID}})
			l.expect("a", 100)
		}},
		{"absolute path through a linked folder", func(l *sizedLibrary) {
			link := filepath.Join(l.t.TempDir(), "link")
			if err := os.Symlink(l.lib, link); err != nil {
				l.t.Skip(err)
			}
			l.exec("UPDATE Track SET path=? WHERE id=1", filepath.ToSlash(filepath.Join(link, "song.mp3")))
			e := l.write("b", 100)
			l.write("c", 160)
			l.undo(e.ID, force)
			l.expect("a", 100)
		}},
		{"interrupted write recovered over a row that was already wrong", func(l *sizedLibrary) {
			l.exec("UPDATE Track SET fileBytes=160 WHERE id=1")
			e, err := Run(l.t.Context(), l.lib, "track.tags.edit", ScopeCollection, nil, func(ctx context.Context) error {
				return errors.Join(l.replace(ctx, "b", 130), RequireRecovery(ctx))
			})
			if err == nil || e.After != nil {
				l.t.Fatalf("interrupted entry %+v %v", e, err)
			}
			review, err := ReviewUndo(l.t.Context(), l.lib, UndoRequest{IDs: []string{e.ID}})
			if err != nil {
				l.t.Fatal(err)
			}
			l.undo(e.ID, UndoOptions{Force: true, PlanToken: review.PlanToken})
			l.expect("a", 100)
		}},
		{"interrupted undo recovered", func(l *sizedLibrary) {
			first := l.write("b", 100)
			l.write("c", 160)
			dir, err := storeDir(l.lib)
			if err != nil {
				l.t.Fatal(err)
			}
			target := &Entry{}
			all, err := entries(dir)
			if err != nil {
				l.t.Fatal(err)
			}
			for i := range all {
				if all[i].ID == first.ID {
					target = &all[i]
				}
			}
			chain, err := prepareChain(l.t.Context(), l.lib, dir, []*Entry{target}, UndoRequest{Force: true}, false)
			if err != nil {
				l.t.Fatal(err)
			}
			defer chain.cleanup()
			e, err := runLocked(l.t.Context(), l.lib, dir, "library.undo", first.ID, ScopeCollection, nil, func(ctx context.Context) error {
				return errors.Join(chain.plan.apply(ctx, filepath.Join(dir, "objects")), RequireRecovery(ctx))
			})
			if err == nil {
				l.t.Fatal("undo was not interrupted")
			}
			l.expect("a", 100)
			l.undo(e.ID, force)
			l.expect("c", 160)
		}},
		{"file of the same name in another folder", func(l *sizedLibrary) {
			l.exec("UPDATE Track SET path='folder/song.mp3' WHERE id=2")
			e := l.write("b", 100)
			l.write("c", 160)
			l.undo(e.ID, force)
			l.expect("a", 100)
		}},
		{"moved file", func(l *sizedLibrary) {
			moved := filepath.Join(l.lib, "moved.mp3")
			e := l.run(ScopeCollection, func(ctx context.Context) error {
				if err := MoveFile(ctx, l.song, moved); err != nil {
					return err
				}
				_, err := l.d.ExecContext(ctx, "UPDATE Track SET path='moved.mp3', fileBytes=160 WHERE id=1")
				return err
			})
			l.put(moved, "b", 130)
			l.undo(e.ID, force)
			l.expect("b", 130)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { tt.run(newSizedLibrary(t)) })
	}
}

// Rows without a known size, and files an undo leaves missing, have no size to
// correct.
func TestUndoLeavesUnknownSizesAlone(t *testing.T) {
	for name, unknown := range map[string]any{"null": nil, "zero": int64(0)} {
		t.Run(name, func(t *testing.T) {
			l := newSizedLibrary(t)
			e := l.run(ScopeCollection, func(ctx context.Context) error {
				if err := l.replace(ctx, "b", 130); err != nil {
					return err
				}
				_, err := l.d.ExecContext(ctx, "UPDATE Track SET lastEditTime='t-b' WHERE id=1")
				return err
			})
			l.exec("UPDATE Track SET fileBytes=? WHERE id=1", unknown)
			l.undo(e.ID, UndoOptions{Force: true})
			var got any
			if err := l.d.QueryRow("SELECT fileBytes FROM Track WHERE id=1").Scan(&got); err != nil || got != unknown {
				t.Fatalf("unknown size %v became %v (%v)", unknown, got, err)
			}
		})
	}
	t.Run("removed file", func(t *testing.T) {
		l := newSizedLibrary(t)
		// History already stores objects, so a missing one cannot stand in for none.
		l.run(ScopeCollection, func(ctx context.Context) error { return Preserve(ctx, l.other) })
		if err := os.Remove(l.song); err != nil {
			t.Fatal(err)
		}
		e := l.run(ScopeCollection, func(ctx context.Context) error { return l.replace(ctx, "b", 130) })
		l.undo(e.ID, UndoOptions{})
		if _, err := os.Stat(l.song); !os.IsNotExist(err) || l.stored(1) != 100 {
			t.Fatalf("file %v fileBytes %d", err, l.stored(1))
		}
	})
	t.Run("kept missing file", func(t *testing.T) {
		l := newSizedLibrary(t)
		e := l.write("b", 130)
		if err := os.Remove(l.song); err != nil {
			t.Fatal(err)
		}
		l.undo(e.ID, UndoOptions{KeepLater: true})
		if _, err := os.Stat(l.song); !os.IsNotExist(err) || l.stored(1) != 100 {
			t.Fatalf("file %v fileBytes %d", err, l.stored(1))
		}
	})
}

// Correcting a size is not a track edit: triggers neither fire nor get lost,
// and a collection the undo never opened before keeps its schema.
func TestUndoCorrectsTheSizeWithoutFiringTriggers(t *testing.T) {
	l := newSizedLibrary(t)
	l.exec("UPDATE Track SET lastEditTime='stamp', title='Title' WHERE id=1")
	var before string
	if err := l.d.QueryRow("SELECT title FROM Track WHERE id=1").Scan(&before); err != nil {
		t.Fatal(err)
	}
	e := l.run(ScopeCollection, func(ctx context.Context) error { return l.replace(ctx, "b", 100) })
	l.exec("DROP TRIGGER stamp; UPDATE Track SET fileBytes=160 WHERE id=1; CREATE TRIGGER stamp AFTER UPDATE ON Track BEGIN UPDATE Track SET title=title||'!' WHERE id=NEW.id AND NEW.lastEditTime='stamp'; END")
	l.undo(e.ID, UndoOptions{})
	l.expect("a", 100)
	var title string
	var triggers int
	if err := l.d.QueryRow("SELECT (SELECT title FROM Track WHERE id=1), (SELECT COUNT(*) FROM sqlite_schema WHERE type='trigger' AND name='stamp')").Scan(&title, &triggers); err != nil || title != before || triggers != 1 {
		t.Fatalf("title %q (was %q), %d triggers, %v", title, before, triggers, err)
	}
}

// A review plans later changes as kept. Its token must still bind Undo anyway,
// and any later write to the track's collection must make it stale.
func TestUndoSizeCorrectionIsBoundToItsReview(t *testing.T) {
	for _, stale := range []bool{false, true} {
		l := newSizedLibrary(t)
		e := l.run(ScopeCollection, func(ctx context.Context) error { return l.replace(ctx, "b", 100) })
		l.write("c", 160)
		review, err := ReviewUndo(t.Context(), l.lib, UndoRequest{IDs: []string{e.ID}})
		if err != nil || len(review.Changes) != 0 || len(review.Conflicts) != 1 || review.Conflicts[0].Path != l.song {
			t.Fatalf("review %+v %v", review, err)
		}
		if stale {
			l.exec("UPDATE Track SET title='Later' WHERE id=1")
		}
		_, err = Undo(t.Context(), l.lib, e.ID, UndoOptions{Force: true, PlanToken: review.PlanToken})
		if stale {
			if err == nil {
				t.Fatal("applied a stale review")
			}
			l.expect("c", 160)
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		l.expect("a", 100)
	}
}

func TestUndoReviewListsTheSizeCorrection(t *testing.T) {
	l := newSizedLibrary(t)
	e := l.run(ScopeCollection, func(ctx context.Context) error { return l.replace(ctx, "b", 100) })
	l.exec("UPDATE Track SET fileBytes=160 WHERE id=1")
	review, err := ReviewUndo(t.Context(), l.lib, UndoRequest{IDs: []string{e.ID}})
	if err != nil || len(review.Conflicts) != 0 || len(review.Changes) != 1 || review.Changes[0].TrackID != 1 {
		t.Fatalf("review %+v %v", review, err)
	}
	if got, want := review.Changes[0].Fields, (FieldChange{Field: "fileBytes", From: int64(160), To: int64(100)}); len(got) != 1 || got[0] != want {
		t.Fatalf("fields %+v", got)
	}
	if l.stored(1) != 160 {
		t.Fatal("the review wrote the library")
	}
}

// A files-scope record never involves the collection, not even to read it.
func TestFilesScopeUndoIgnoresTheCollection(t *testing.T) {
	l := newSizedLibrary(t)
	e := l.run(ScopeFiles, func(ctx context.Context) error { return l.replace(ctx, "b", 130) })
	review, err := ReviewUndo(t.Context(), l.lib, UndoRequest{IDs: []string{e.ID}})
	if err != nil || len(review.Changes) != 0 || len(review.Files) != 1 {
		t.Fatalf("review %+v %v", review, err)
	}
	if err := l.d.Close(); err != nil {
		t.Fatal(err)
	}
	engine := filepath.Join(l.lib, "Database2", "m.db")
	if err := removeDatabase(engine); err != nil {
		t.Fatal(err)
	}
	l.put(engine, "not a database ", 100)
	l.undo(e.ID, UndoOptions{PlanToken: review.PlanToken})
	if data, err := os.ReadFile(l.song); err != nil || string(data) != strings.Repeat("a", 100) {
		t.Fatalf("song %q %v", data, err)
	}
}

// An undo of a record that changed no row refuses a collection it cannot read,
// and has no track to correct when there is no collection.
func TestUndoSizeCorrectionNeedsAReadableCollection(t *testing.T) {
	l := newSizedLibrary(t)
	e := l.run(ScopeCollection, func(ctx context.Context) error { return l.replace(ctx, "b", 130) })
	if err := l.d.Close(); err != nil {
		t.Fatal(err)
	}
	engine := filepath.Join(l.lib, "Database2", "m.db")
	if err := removeDatabase(engine); err != nil {
		t.Fatal(err)
	}
	l.put(engine, "not a database ", 100)
	if _, err := ReviewUndo(t.Context(), l.lib, UndoRequest{IDs: []string{e.ID}}); err == nil {
		t.Fatal("reviewed an unreadable collection")
	}
	if err := os.Remove(engine); err != nil {
		t.Fatal(err)
	}
	l.undo(e.ID, UndoOptions{})
	if data, err := os.ReadFile(l.song); err != nil || string(data) != strings.Repeat("a", 100) {
		t.Fatalf("song %q %v", data, err)
	}
}

// A review plans later file changes as kept and Undo anyway does not, so what
// the token binds must not depend on which files either leaves.
func TestUnchangedReviewAuthorizesUndoAnyway(t *testing.T) {
	for _, scope := range []Scope{ScopeFiles, ScopeCollection} {
		t.Run(string(scope)+" restores a deleted file", func(t *testing.T) {
			l := newSizedLibrary(t)
			l.exec("UPDATE Track SET path='elsewhere.mp3' WHERE id=1")
			e := l.run(scope, func(ctx context.Context) error { return l.replace(ctx, "b", 130) })
			l.exec("UPDATE Track SET path='song.mp3', fileBytes=130 WHERE id=1")
			if err := os.Remove(l.song); err != nil {
				t.Fatal(err)
			}
			review, err := ReviewUndo(t.Context(), l.lib, UndoRequest{IDs: []string{e.ID}})
			if err != nil || len(review.Conflicts) != 1 {
				t.Fatalf("review %+v %v", review, err)
			}
			l.undo(e.ID, UndoOptions{Force: true, PlanToken: review.PlanToken})
			if scope == ScopeCollection {
				l.expect("a", 100)
			} else if got := l.stored(1); got != 130 {
				t.Fatalf("a files-scope undo changed fileBytes to %d", got)
			}
		})
		t.Run(string(scope)+" removes an edited file", func(t *testing.T) {
			l := newSizedLibrary(t)
			if err := os.Remove(l.song); err != nil {
				t.Fatal(err)
			}
			e := l.run(scope, func(ctx context.Context) error {
				if err := Created(ctx, l.song); err != nil {
					return err
				}
				l.put(l.song, "b", 130)
				return nil
			})
			l.put(l.song, "c", 160)
			review, err := ReviewUndo(t.Context(), l.lib, UndoRequest{IDs: []string{e.ID}})
			if err != nil || len(review.Conflicts) != 1 {
				t.Fatalf("review %+v %v", review, err)
			}
			l.undo(e.ID, UndoOptions{Force: true, PlanToken: review.PlanToken})
			if _, err := os.Stat(l.song); !os.IsNotExist(err) {
				t.Fatalf("song remains: %v", err)
			}
		})
	}
}

// A row may name the audio by a link to it. The undo restores the file behind
// the link, also when nothing is there until it does.
func TestUndoCorrectsTracksThatReachTheFileThroughALink(t *testing.T) {
	for name, missing := range map[string]bool{"present": false, "missing until restored": true} {
		t.Run(name, func(t *testing.T) {
			l := newSizedLibrary(t)
			folder := filepath.Join(l.lib, "linked")
			if err := os.Mkdir(folder, 0o755); err != nil {
				t.Fatal(err)
			}
			links := map[string]string{
				filepath.Join(l.lib, "alias.mp3"):   "song.mp3",
				filepath.Join(l.lib, "twice.mp3"):   l.song,
				filepath.Join(folder, "song.mp3"):   filepath.Join("..", "twice.mp3"),
				filepath.Join(folder, "folder"):     "..",
				filepath.Join(l.lib, "loop.mp3"):    "loop.mp3",
				filepath.Join(l.lib, "nothing.mp3"): "absent.mp3",
			}
			aliases := []string{"alias.mp3", "linked/song.mp3", "linked/folder/song.mp3"}
			if !missing {
				// The parent of a linked folder is its target's, not the link's.
				if err := os.Mkdir(filepath.Join(folder, "inner"), 0o755); err != nil {
					t.Fatal(err)
				}
				links[filepath.Join(l.lib, "deep")] = filepath.Join(folder, "inner")
				links[filepath.Join(folder, "via.mp3")] = l.song
				links[filepath.Join(l.lib, "parent.mp3")] = "deep/../via.mp3"
				aliases = append(aliases, "parent.mp3")
			}
			for link, target := range links {
				if err := os.Symlink(target, link); err != nil {
					t.Skip(err)
				}
			}
			others := []string{"loop.mp3", "nothing.mp3", "gone/song.mp3"}
			for i, path := range append(aliases, others...) {
				l.exec("INSERT INTO Track VALUES(?,'Linked',?,'origin',?,130,'t0')", 10+i, path, 20+i)
			}
			e := l.write("b", 100)
			l.write("c", 130)
			if missing {
				if err := os.Remove(l.song); err != nil {
					t.Fatal(err)
				}
			}
			l.undo(e.ID, UndoOptions{Force: true})
			l.expect("a", 100)
			for i, path := range append(aliases, others...) {
				want := int64(100)
				if i >= len(aliases) {
					want = 130
				}
				if got := l.stored(10 + i); got != want {
					t.Errorf("%s stores %d, want %d", path, got, want)
				}
			}
		})
	}
}

// An undo that kept a later edit of a file recorded only the size it left on
// the row. Its redo, and the undo of that, must leave the kept file's size too.
func TestRedoLeavesTheSizeOfAFileItsUndoKept(t *testing.T) {
	// apply reviews an undo and applies exactly that review.
	apply := func(l *sizedLibrary, ids ...string) (*Entry, *UndoReview) {
		l.t.Helper()
		review, err := ReviewUndo(l.t.Context(), l.lib, UndoRequest{IDs: ids})
		if err != nil {
			l.t.Fatal(err)
		}
		return l.undo("", UndoOptions{IDs: ids, PlanToken: review.PlanToken}), review
	}
	t.Run("one record", func(t *testing.T) {
		l := newSizedLibrary(t)
		e := l.write("b", 130)
		l.put(l.song, "c", 160)
		undo, _ := apply(l, e.ID)
		l.expect("c", 160)
		redo, review := apply(l, undo.ID)
		l.expect("c", 160)
		if len(review.Conflicts) != 0 || len(review.Changes) != 0 {
			t.Fatalf("redo review %+v", review)
		}
		apply(l, redo.ID)
		l.expect("c", 160)
	})
	t.Run("file edited again", func(t *testing.T) {
		l := newSizedLibrary(t)
		e := l.write("b", 130)
		l.put(l.song, "c", 160)
		undo, _ := apply(l, e.ID)
		review, err := ReviewUndo(t.Context(), l.lib, UndoRequest{IDs: []string{undo.ID}})
		if err != nil {
			t.Fatal(err)
		}
		l.put(l.song, "d", 170)
		if _, err := Undo(t.Context(), l.lib, undo.ID, UndoOptions{PlanToken: review.PlanToken}); progress.ErrorCode(err) != UndoPlanStaleCode {
			t.Fatalf("applied a review of another file: %v", err)
		}
		redo, _ := apply(l, undo.ID)
		l.expect("d", 170)
		apply(l, redo.ID)
		l.expect("d", 170)
	})
	t.Run("file replaced by a link", func(t *testing.T) {
		l := newSizedLibrary(t)
		e := l.write("b", 130)
		l.put(l.song, "c", 160)
		undo, _ := apply(l, e.ID)
		target := filepath.Join(l.lib, "target.mp3")
		l.put(target, "d", 170)
		if err := os.Remove(l.song); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, l.song); err != nil {
			t.Skip(err)
		}
		apply(l, undo.ID)
		l.expect("d", 170)
	})
	t.Run("records undone together", func(t *testing.T) {
		l := newSizedLibrary(t)
		first := l.write("b", 130)
		second := l.run(ScopeCollection, func(ctx context.Context) error {
			_, err := l.d.ExecContext(ctx, "UPDATE Track SET title='Second' WHERE id=2")
			return err
		})
		l.put(l.song, "c", 160)
		undo, _ := apply(l, first.ID, second.ID)
		l.expect("c", 160)
		apply(l, undo.ID)
		l.expect("c", 160)
	})
	t.Run("track the undo removed", func(t *testing.T) {
		l := newSizedLibrary(t)
		added := filepath.Join(l.lib, "added.mp3")
		e := l.run(ScopeCollection, func(ctx context.Context) error {
			if err := Created(ctx, added); err != nil {
				return err
			}
			l.put(added, "b", 130)
			_, err := l.d.ExecContext(ctx, "INSERT INTO Track VALUES(3,'Added','added.mp3','origin',9,130,'t0')")
			return err
		})
		l.put(added, "c", 160)
		undo, _ := apply(l, e.ID)
		apply(l, undo.ID)
		if got := l.stored(3); got != 160 {
			t.Fatalf("fileBytes %d, file 160 bytes", got)
		}
	})
	t.Run("row an earlier undo kept", func(t *testing.T) {
		l := newSizedLibrary(t)
		e := l.write("b", 100)
		l.exec("UPDATE Track SET title='Later', lastEditTime='t-later' WHERE id=1")
		undo, _ := apply(l, e.ID)
		l.write("c", 160)
		l.undo(undo.ID, UndoOptions{Force: true})
		l.expect("b", 100)
	})
}

// A collection is copied only to correct a size.
func TestUndoCopiesNoCollectionWhoseSizesMatch(t *testing.T) {
	l := newSizedLibrary(t)
	e := l.run(ScopeCollection, func(ctx context.Context) error { return l.replace(ctx, "b", 100) })
	dir, err := storeDir(l.lib)
	if err != nil {
		t.Fatal(err)
	}
	temp := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, temp)
	}
	for size, copies := range map[int]int{100: 0, 160: 1} {
		l.exec("UPDATE Track SET fileBytes=? WHERE id=1", size)
		chain, err := prepareChain(t.Context(), l.lib, dir, []*Entry{e}, UndoRequest{}, true)
		if err != nil {
			t.Fatal(err)
		}
		found, err := filepath.Glob(filepath.Join(temp, "*", "*.db"))
		chain.cleanup()
		if err != nil || len(found) != copies {
			t.Errorf("stored size %d: copies %v (%v), want %d", size, found, err, copies)
		}
	}
}

func TestUndoSizeCorrectionRemovesItsWorkingCopy(t *testing.T) {
	l := newSizedLibrary(t)
	e := l.run(ScopeCollection, func(ctx context.Context) error { return l.replace(ctx, "b", 100) })
	l.exec("UPDATE Track SET fileBytes=160 WHERE id=1")
	temp := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, temp)
	}
	l.undo(e.ID, UndoOptions{})
	l.expect("a", 100)
	if left, err := os.ReadDir(temp); err != nil || len(left) != 0 {
		t.Fatalf("left %v %v", left, err)
	}
}
