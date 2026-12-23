package libraryops

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
)

// addTrack stores another track and, like Engine DJ Desktop's schema, allows a
// path only once in the collection.
func addTrack(t *testing.T, library, path string) {
	t.Helper()
	d, err := db.Open(filepath.Join(library, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err = d.Exec("CREATE UNIQUE INDEX IF NOT EXISTS unique_track_path ON Track(path)"); err != nil {
		t.Fatal(err)
	}
	if _, err = d.Exec("INSERT INTO Track(path,title) VALUES(?,'Another reference')", path); err != nil {
		t.Fatal(err)
	}
}

func storedPaths(t *testing.T, library string) []string {
	t.Helper()
	d, err := db.Open(filepath.Join(library, "Database2", "m.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	rows, err := d.Query("SELECT path FROM Track ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	paths := []string{}
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return paths
}

func TestAggregateGivesEveryTrackOfOneFileItsOwnMedia(t *testing.T) {
	for _, mode := range []string{"copy", "move"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			media := filepath.Join(t.TempDir(), "song.mp3")
			writeMedia(t, media)
			source := fixture(t, media)
			relative, err := filepath.Rel(source, media)
			if err != nil {
				t.Fatal(err)
			}
			addTrack(t, source, filepath.ToSlash(relative))
			before := storedPaths(t, source)
			opts := Options{Path: source, Action: "aggregate", Mode: mode, SharedMode: "copy"}
			plan, err := Preview(ctx, opts, nil)
			if err != nil {
				t.Fatal(err)
			}
			opts.PlanToken = plan.PlanToken
			entry, err := history.Run(ctx, source, "library.media.aggregate", history.ScopeCollection, nil, func(ctx context.Context) error { return Apply(ctx, opts, nil) })
			if err != nil {
				t.Fatal(err)
			}
			gathered := storedPaths(t, source)
			if len(gathered) != 2 || gathered[0] == gathered[1] {
				t.Fatalf("gathered paths %q", gathered)
			}
			for _, path := range gathered {
				content, err := os.ReadFile(filepath.Join(source, filepath.FromSlash(path)))
				if err != nil || string(content) != "unchanged audio packets" || !strings.HasPrefix(path, "Media/") {
					t.Fatalf("gathered %q: %q %v", path, content, err)
				}
			}
			if _, err = os.Stat(media); os.IsNotExist(err) != (mode == "move") {
				t.Fatalf("%s left the source in the wrong state: %v", mode, err)
			}
			if want := int64(2 * len("unchanged audio packets")); plan.RequiredBytes != want {
				t.Fatalf("required bytes %d, want %d", plan.RequiredBytes, want)
			}
			if _, err = history.Undo(ctx, source, entry.ID, history.UndoOptions{}); err != nil {
				t.Fatal(err)
			}
			if after := storedPaths(t, source); !slices.Equal(after, before) {
				t.Fatalf("undo restored %q, want %q", after, before)
			}
			if _, err = os.Stat(media); err != nil {
				t.Fatalf("undo lost the source: %v", err)
			}
		})
	}
}

// caseAlias names media by another letter case, or skips where the filesystem
// keeps the two spellings apart.
func caseAlias(t *testing.T, media string) string {
	t.Helper()
	alias := filepath.Join(filepath.Dir(media), strings.ToUpper(filepath.Base(media)))
	if _, err := os.Stat(alias); err != nil {
		t.Skip("this filesystem distinguishes letter case")
	}
	return alias
}

func TestAggregateProtectsFilesAnotherLibrarySpellsDifferently(t *testing.T) {
	media := filepath.Join(t.TempDir(), "song.mp3")
	writeMedia(t, media)
	alias := caseAlias(t, media)
	source, peer := fixture(t, media), fixture(t, alias)
	known := []Library{{Path: peer, Name: "Peer"}}
	plan, err := Preview(context.Background(), Options{Path: source, Action: "aggregate", Mode: "move", SharedMode: "copy"}, known)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Files[0].Action != "copy" || len(plan.AffectedLibraries) != 1 {
		t.Fatalf("a file the peer uses would move: %+v", plan)
	}
	shared, _, err := SharedWith(context.Background(), media, source, known)
	if err != nil || len(shared) != 1 {
		t.Fatalf("shared=%+v err=%v", shared, err)
	}
}

func TestAggregateMovesDifferentlySpelledTracksOfOneFile(t *testing.T) {
	ctx := context.Background()
	media := filepath.Join(t.TempDir(), "song.mp3")
	writeMedia(t, media)
	alias := caseAlias(t, media)
	source := fixture(t, media)
	addTrack(t, source, alias)
	opts := Options{Path: source, Action: "aggregate", Mode: "move", SharedMode: "copy"}
	plan, err := Preview(ctx, opts, nil)
	if err != nil {
		t.Fatal(err)
	}
	opts.PlanToken = plan.PlanToken
	if _, err = history.Run(ctx, source, "library.media.aggregate", history.ScopeCollection, nil, func(ctx context.Context) error { return Apply(ctx, opts, nil) }); err != nil {
		t.Fatal(err)
	}
	for _, path := range storedPaths(t, source) {
		if _, err := os.Stat(filepath.Join(source, filepath.FromSlash(path))); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMoveLibraryRefusesTwoTracksOfOneFile(t *testing.T) {
	source := fixture(t, "Music/song.mp3")
	media := filepath.Join(source, "Music", "song.mp3")
	writeMedia(t, media)
	addTrack(t, source, media)
	opts := Options{Path: source, Action: "move", Destination: filepath.Join(t.TempDir(), "moved")}
	plan, err := Preview(context.Background(), opts, nil)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Applicable || !slices.Contains(plan.Warnings, "duplicate_track_files") {
		t.Fatalf("a move that cannot store both paths is offered: %+v", plan)
	}
}
