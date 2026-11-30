package history

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
)

// sizeRecord records one same-size file tags edit of the fixture's track and
// returns its plan, with the collection image the undo would publish.
func sizeRecord(t *testing.T) (lib, dir string, e *Entry, plan *undoPlan) {
	t.Helper()
	lib, d, song := fixture(t)
	if _, err := d.Exec("ALTER TABLE Track ADD COLUMN fileBytes INTEGER; UPDATE Track SET fileBytes=14"); err != nil {
		t.Fatal(err)
	}
	e, err := Run(t.Context(), lib, "track.tags.edit", ScopeCollection, []string{song}, func(context.Context) error {
		if _, err := d.Exec("UPDATE Track SET title='Changed' WHERE id=1"); err != nil {
			return err
		}
		return os.WriteFile(song, []byte("changed. audio"), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	if dir, err = storeDir(lib); err != nil {
		t.Fatal(err)
	}
	plan, cleanup, err := prepareUndo(t.Context(), lib, dir, e, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	return lib, dir, e, plan
}

func execDatabase(t *testing.T, path, query string) {
	t.Helper()
	d, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Exec(query); err != nil {
		t.Fatal(err)
	}
}

// A record whose saved evidence cannot be read plans no undo, rather than one
// that restores the file and leaves its row describing another.
func TestRestoredSizesRefuseUnreadableEvidence(t *testing.T) {
	overwrite := func(t *testing.T, path string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("no database"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tests := map[string]func(t *testing.T, lib, dir string, e *Entry, plan *undoPlan){
		"readable": nil,
		"collection after the write is missing": func(t *testing.T, _, _ string, e *Entry, _ *undoPlan) {
			for _, saved := range e.After.Databases {
				if err := os.Remove(saved.Path); err != nil {
					t.Fatal(err)
				}
			}
		},
		"collection after the write is damaged": func(t *testing.T, _, _ string, e *Entry, _ *undoPlan) {
			for _, saved := range e.After.Databases {
				overwrite(t, saved.Path)
			}
		},
		"collection before the write is damaged": func(t *testing.T, _, _ string, e *Entry, _ *undoPlan) {
			for _, saved := range e.Before.Databases {
				overwrite(t, saved.Path)
			}
		},
		"collection before the write has no tracks": func(t *testing.T, _, _ string, e *Entry, _ *undoPlan) {
			for _, saved := range e.Before.Databases {
				execDatabase(t, saved.Path, "DROP TABLE Track")
			}
		},
		"saved file is missing": func(t *testing.T, lib, dir string, _ *Entry, plan *undoPlan) {
			if err := os.Remove(filepath.Join(dir, "objects", plan.files[filepath.Join(lib, "song.mp3")].Hash)); err != nil {
				t.Fatal(err)
			}
		},
		"written file is unreadable": func(t *testing.T, lib, dir string, e *Entry, plan *undoPlan) {
			delete(plan.expectedFiles, filepath.Join(lib, "song.mp3"))
			written := e.After.Files[filepath.Join(lib, "song.mp3")].Hash
			if err := os.Symlink(written, filepath.Join(dir, "objects", written)); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, damage := range tests {
		t.Run(name, func(t *testing.T) {
			lib, dir, e, plan := sizeRecord(t)
			if damage != nil {
				damage(t, lib, dir, e, plan)
			}
			sizes, err := restoredSizes(t.Context(), lib, dir, e, plan)
			if damage == nil {
				if err != nil || len(sizes) != 1 || sizes[0] != (restoredSize{track: 1, stored: "song.mp3", bytes: 14}) {
					t.Fatalf("sizes %+v, %v", sizes, err)
				}
			} else if err == nil {
				t.Fatalf("planned %+v from unreadable evidence", sizes)
			}
		})
	}
}

// A write stores the size of the file it wrote, so a row that recorded another
// size was changed by something else, even as the file's only changed row.
func TestRestoredSizesSkipARowThatStoresAnotherSize(t *testing.T) {
	lib, dir, e, plan := sizeRecord(t)
	engine := filepath.Join(lib, "Database2", "m.db")
	execDatabase(t, e.After.Databases[engine].Path, "UPDATE Track SET fileBytes=20")
	if sizes, err := restoredSizes(t.Context(), lib, dir, e, plan); err != nil || len(sizes) != 0 {
		t.Fatalf("sizes %+v, %v", sizes, err)
	}
}

// An image that cannot take the size is an error, so the undo never publishes
// the file without it.
func TestSetRestoredSizesRefusesAnUnusableImage(t *testing.T) {
	tests := map[string]func(t *testing.T, image string){
		"missing": func(t *testing.T, image string) {
			if err := os.Remove(image); err != nil {
				t.Fatal(err)
			}
		},
		"damaged": func(t *testing.T, image string) {
			if err := os.WriteFile(image, []byte("no database"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"without tracks": func(t *testing.T, image string) { execDatabase(t, image, "DROP TABLE Track") },
	}
	for name, damage := range tests {
		t.Run(name, func(t *testing.T) {
			lib, dir, e, plan := sizeRecord(t)
			sizes, err := restoredSizes(t.Context(), lib, dir, e, plan)
			if err != nil {
				t.Fatal(err)
			}
			image := plan.databases[filepath.Join(lib, "Database2", "m.db")]
			if err := setRestoredSizes(t.Context(), image, sizes); err != nil {
				t.Fatal(err)
			}
			damage(t, image)
			if err := setRestoredSizes(t.Context(), image, sizes); err == nil {
				t.Fatal("sized an unusable image")
			}
		})
	}
}
