package track

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/history"
)

func noOtherLibraries(context.Context) (map[string][]string, []string, error) { return nil, nil, nil }

func removeTrack(ctx context.Context, database *sql.DB, libDir, identifier string, deleteFile bool) (*Removal, error) {
	remover, err := NewRemover(ctx, database, libDir, deleteFile, noOtherLibraries)
	if err != nil {
		return nil, err
	}
	removal, err := remover.Remove(ctx, identifier)
	remover.Finish(ctx)
	return removal, err
}

// removalFixture stores each path as a track, numbered from 1.
func removalFixture(t *testing.T, stored ...string) (*sql.DB, string) {
	t.Helper()
	d, lib, _ := createTestDB(t)
	for i, path := range stored {
		if _, err := d.Exec(`INSERT INTO Track(id,path,title) VALUES(?,?,'Song')`, i+1, path); err != nil {
			t.Fatal(err)
		}
	}
	return d, lib
}

func writeRemovalAudio(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func trackCount(t *testing.T, d *sql.DB, id int) (count int) {
	t.Helper()
	if err := d.QueryRow(`SELECT COUNT(*) FROM Track WHERE id=?`, id).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// Every name of one file counts as the same file, whichever the retained track uses.
func TestRemoveKeepsAFileARetainedTrackReachesByAnotherName(t *testing.T) {
	for _, tt := range []struct {
		name, other string
		link        func(lib, song string) error
	}{
		{"same stored path", "Music/song.mp3", func(string, string) error { return nil }},
		{"other spelling", "Music/../Music/song.mp3", func(string, string) error { return nil }},
		{"symbolic link", "link.mp3", func(lib, song string) error { return os.Symlink(song, filepath.Join(lib, "link.mp3")) }},
		{"linked folder", "Linked/song.mp3", func(lib, song string) error { return os.Symlink(filepath.Dir(song), filepath.Join(lib, "Linked")) }},
		{"hard link", "hard.mp3", func(lib, song string) error { return os.Link(song, filepath.Join(lib, "hard.mp3")) }},
	} {
		for _, removed := range []string{"1", "2"} {
			t.Run(tt.name+" removing "+removed, func(t *testing.T) {
				d, lib := removalFixture(t, "Music/song.mp3", tt.other)
				song, other := filepath.Join(lib, "Music", "song.mp3"), filepath.Join(lib, tt.other)
				writeRemovalAudio(t, song)
				if err := tt.link(lib, song); err != nil {
					t.Skipf("links unavailable: %v", err)
				}
				removal, err := removeTrack(t.Context(), d, lib, removed, true)
				if err != nil {
					t.Fatal(err)
				}
				want := &Removal{TrackID: 1, Title: "Song", File: FileShared, SharedTracks: []int64{2}, path: song}
				if removed == "2" {
					want.TrackID, want.SharedTracks, want.path = 2, []int64{1}, other
				}
				if !reflect.DeepEqual(removal, want) || !exists(song) || !exists(other) {
					t.Fatalf("removal %+v, song kept %v, other name kept %v", removal, exists(song), exists(other))
				}
			})
		}
	}
}

func TestRemoveDeletesEveryNameOnlyWithTheLastTrack(t *testing.T) {
	d, lib := removalFixture(t, "a.mp3", "b.mp3", "Linked/a.mp3")
	a, b := filepath.Join(lib, "a.mp3"), filepath.Join(lib, "b.mp3")
	writeRemovalAudio(t, a)
	if err := errors.Join(os.Link(a, b), os.Symlink(lib, filepath.Join(lib, "Linked"))); err != nil {
		t.Skipf("links unavailable: %v", err)
	}
	var removals []*Removal
	entry, err := history.Run(t.Context(), lib, "track.rm", history.ScopeCollection, nil, func(ctx context.Context) error {
		remover, err := NewRemover(ctx, d, lib, true, noOtherLibraries)
		if err != nil {
			return err
		}
		for _, id := range []string{"1", "2", "3"} {
			removal, err := remover.Remove(ctx, id)
			if err != nil {
				return err
			}
			removals = append(removals, removal)
			if id != "3" && (!exists(a) || !exists(b)) {
				t.Errorf("deleted with track %s", id)
			}
		}
		if exists(a) || exists(b) {
			t.Error("waited for the request to end")
		}
		remover.Finish(ctx)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, removal := range removals {
		if removal.File != FileDeleted || len(removal.SharedTracks) != 0 {
			t.Errorf("removal %d = %+v", i, removal)
		}
	}
	if exists(a) || exists(b) {
		t.Fatal("removed audio remains")
	}
	// The second spelling of a.mp3 must not be recorded as an absent file.
	if len(entry.Before.Files) != 2 {
		t.Fatalf("preserved %v", entry.Before.Files)
	}
	if _, err := history.Undo(t.Context(), lib, entry.ID, history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	if !exists(a) || !exists(b) || trackCount(t, d, 1)+trackCount(t, d, 2)+trackCount(t, d, 3) != 3 {
		t.Fatal("undo left removed audio or tracks")
	}
}

func TestReviewedRemovalUndoUsesPhysicalDirectoryEntry(t *testing.T) {
	database, library := removalFixture(t, "placeholder.mp3")
	external := t.TempDir()
	subfolder := filepath.Join(external, "sub")
	if err := os.Mkdir(subfolder, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(library, "linked")
	if err := os.Symlink(subfolder, link); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}
	stored := link + string(os.PathSeparator) + ".." + string(os.PathSeparator) + "song.mp3"
	if _, err := database.Exec("UPDATE Track SET path=? WHERE id=1", stored); err != nil {
		t.Fatal(err)
	}
	actual := filepath.Join(external, "song.mp3")
	alternate := filepath.Join(library, "song.mp3")
	writeRemovalAudio(t, actual)
	if err := os.WriteFile(alternate, []byte("other audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantActual, wantAlternate := "audio", "other audio"
	if runtime.GOOS == "windows" {
		actual, alternate = alternate, actual
		wantActual, wantAlternate = wantAlternate, wantActual
	}
	if data, err := os.ReadFile(stored); err != nil || string(data) != wantActual {
		t.Fatalf("stored path resolves to %q err=%v, want %q", data, err, wantActual)
	}
	ctx := t.Context()
	remover, err := NewRemover(ctx, database, library, true, noOtherLibraries)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{"1"}
	preview, err := remover.Preview(ctx, ids, "")
	if err != nil || preview.FileCount != 1 || preview.TotalBytes != int64(len(wantActual)) {
		t.Fatalf("preview=%+v err=%v", preview, err)
	}
	if _, err = remover.Preview(ctx, ids, preview.PlanToken); err != nil {
		t.Fatal(err)
	}
	entry, err := history.Run(ctx, library, "track.rm", history.ScopeCollection, nil, func(ctx context.Context) error {
		removal, err := remover.Remove(ctx, ids[0])
		remover.Finish(ctx)
		if err == nil && removal.File != FileDeleted {
			t.Errorf("audio outcome=%q", removal.File)
		}
		return err
	})
	if err != nil || trackCount(t, database, 1) != 0 || exists(actual) {
		t.Fatalf("remove err=%v, audio remains=%v", err, exists(actual))
	}
	undo, err := history.Undo(ctx, library, entry.ID, history.UndoOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(actual); err != nil || string(data) != wantActual || trackCount(t, database, 1) != 1 {
		t.Errorf("undo left wrong audio=%q err=%v", data, err)
	}
	if _, err = history.Undo(ctx, library, undo.ID, history.UndoOptions{}); err != nil || trackCount(t, database, 1) != 0 || exists(actual) {
		t.Errorf("redo err=%v, audio remains=%v", err, exists(actual))
	}
	if data, err := os.ReadFile(alternate); err != nil || string(data) != wantAlternate {
		t.Errorf("alternate audio changed=%q err=%v", data, err)
	}
}

func TestReviewedRemovalOfSymlinkBackedAudio(t *testing.T) {
	for _, tt := range []struct {
		name, outcome string
		present       bool
	}{
		{"real target", FileDeleted, true},
		{"missing target", FileMissing, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			database, library := removalFixture(t, "link.mp3")
			audio := filepath.Join(t.TempDir(), "song.mp3")
			if tt.present {
				writeRemovalAudio(t, audio)
			}
			link := filepath.Join(library, "link.mp3")
			if err := os.Symlink(audio, link); err != nil {
				t.Skipf("symbolic links unavailable: %v", err)
			}
			check := func(rows int, listenable bool) {
				t.Helper()
				if n := trackCount(t, database, 1); n != rows {
					t.Errorf("track rows %d, want %d", n, rows)
				}
				if dest, err := os.Readlink(link); err != nil || dest != audio {
					t.Errorf("link points to %q, err %v, want %q", dest, err, audio)
				}
				if audible := exists(audio); audible != listenable {
					t.Errorf("target present %v, want %v", audible, listenable)
				}
				data, err := os.ReadFile(link)
				if listenable && (err != nil || string(data) != "audio") || !listenable && !os.IsNotExist(err) {
					t.Errorf("linked audio %q, err %v, want listenable %v", data, err, listenable)
				}
			}
			ctx := t.Context()
			remover, err := NewRemover(ctx, database, library, true, noOtherLibraries)
			if err != nil {
				t.Fatal(err)
			}
			ids := []string{"1"}
			preview, err := remover.Preview(ctx, ids, "")
			if err != nil {
				t.Fatal(err)
			}
			if tt.present && (preview.FileCount != 1 || preview.TotalBytes != 5) || !tt.present && preview.FileCount != 0 {
				t.Errorf("preview %+v", preview)
			}
			if _, err = remover.Preview(ctx, ids, preview.PlanToken); err != nil {
				t.Fatal(err)
			}
			entry, err := history.Run(ctx, library, "track.rm", history.ScopeCollection, nil, func(ctx context.Context) error {
				removal, err := remover.Remove(ctx, ids[0])
				remover.Finish(ctx)
				if err == nil && removal.File != tt.outcome {
					t.Errorf("audio outcome %q, want %q", removal.File, tt.outcome)
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			check(0, false)
			undo, err := history.Undo(ctx, library, entry.ID, history.UndoOptions{})
			if err != nil {
				t.Fatal(err)
			}
			check(1, tt.present)
			if _, err := history.Undo(ctx, library, undo.ID, history.UndoOptions{}); err != nil {
				t.Fatal(err)
			}
			check(0, false)
		})
	}
}

func TestRemoveChecksOtherLibrariesByPhysicalFile(t *testing.T) {
	d, lib := removalFixture(t, "song.mp3", "own.mp3", "gone.mp3")
	song, own := filepath.Join(lib, "song.mp3"), filepath.Join(lib, "own.mp3")
	writeRemovalAudio(t, song)
	writeRemovalAudio(t, own)
	alias := filepath.Join(t.TempDir(), "alias.mp3")
	if err := os.Link(song, alias); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	remover, err := NewRemover(t.Context(), d, lib, true, func(context.Context) (map[string][]string, []string, error) {
		return map[string][]string{"/z": {alias, alias}, "/b": {alias}, "/a": {"/elsewhere.mp3"}}, nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	paths := map[int64]string{1: song, 2: own, 3: filepath.Join(lib, "gone.mp3")}
	for _, want := range []*Removal{
		{TrackID: 1, Title: "Song", File: FileShared, SharedTracks: []int64{}, SharedWith: []string{"/b", "/z"}},
		{TrackID: 2, Title: "Song", File: FileDeleted},
		{TrackID: 3, Title: "Song", File: FileMissing},
	} {
		got, err := remover.Remove(t.Context(), string(rune('0'+want.TrackID)))
		remover.Finish(t.Context())
		want.path = paths[want.TrackID]
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("removal %+v, want %+v, %v", got, want, err)
		}
	}
	if !exists(song) || exists(own) {
		t.Fatal("kept the wrong file")
	}
}

func TestRemoveKeepsTheFileWhenItsRowStays(t *testing.T) {
	t.Run("row cannot be removed", func(t *testing.T) {
		d, lib := removalFixture(t, "song.mp3")
		song := filepath.Join(lib, "song.mp3")
		writeRemovalAudio(t, song)
		if _, err := d.Exec(`CREATE TRIGGER keep BEFORE DELETE ON Track BEGIN SELECT RAISE(ABORT,'kept'); END`); err != nil {
			t.Fatal(err)
		}
		if _, err := removeTrack(t.Context(), d, lib, "1", true); err == nil || !exists(song) {
			t.Fatalf("error %v, audio kept %v", err, exists(song))
		}
	})
	t.Run("row deletion cannot be committed", func(t *testing.T) {
		d, lib := removalFixture(t, "song.mp3")
		song := filepath.Join(lib, "song.mp3")
		writeRemovalAudio(t, song)
		d.SetMaxOpenConns(1)
		if _, err := d.Exec(`PRAGMA foreign_keys=ON; CREATE TABLE Hold(id REFERENCES Track(id) DEFERRABLE INITIALLY DEFERRED); INSERT INTO Hold VALUES(1)`); err != nil {
			t.Fatal(err)
		}
		if _, err := removeTrack(t.Context(), d, lib, "1", true); err == nil || !exists(song) || trackCount(t, d, 1) != 1 {
			t.Fatalf("error %v, audio kept %v, rows %d", err, exists(song), trackCount(t, d, 1))
		}
	})
}

// The track left the collection before its file, so a file that cannot follow
// stays and is reported.
func TestRemoveReportsAFileItCannotDelete(t *testing.T) {
	// remove runs track.rm for each track and cancels it before it finishes.
	remove := func(t *testing.T, d *sql.DB, lib string, cancelled bool, tracks ...string) (removals []*Removal) {
		t.Helper()
		_, err := history.Run(t.Context(), lib, "track.rm", history.ScopeCollection, nil, func(ctx context.Context) error {
			remover, err := NewRemover(ctx, d, lib, true, noOtherLibraries)
			if err != nil {
				return err
			}
			for _, id := range tracks {
				removal, err := remover.Remove(ctx, id)
				if err != nil {
					return err
				}
				removals = append(removals, removal)
			}
			if cancelled {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			remover.Finish(ctx)
			return ctx.Err()
		})
		if cancelled != errors.Is(err, context.Canceled) || (err != nil && !cancelled) {
			t.Fatal(err)
		}
		return removals
	}
	t.Run("folder refuses deletion", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("folder permissions do not refuse deletion here")
		}
		d, lib := removalFixture(t, "Music/song.mp3")
		song := filepath.Join(lib, "Music", "song.mp3")
		writeRemovalAudio(t, song)
		if err := os.Chmod(filepath.Dir(song), 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Dir(song), 0o755) })
		got := remove(t, d, lib, false, "1")
		if got[0].File != FileNotDeleted || !exists(song) || trackCount(t, d, 1) != 0 {
			t.Fatalf("removal %+v, audio kept %v, rows %d", got[0], exists(song), trackCount(t, d, 1))
		}
	})
	t.Run("cancelled after the rows", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("folder permissions do not restrict access here")
		}
		// The unresolved path of track 2 leaves song.mp3 to the end of the request.
		d, lib := removalFixture(t, "song.mp3", "Locked/other.mp3")
		song, locked := filepath.Join(lib, "song.mp3"), filepath.Join(lib, "Locked")
		writeRemovalAudio(t, song)
		if err := os.Mkdir(locked, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
		got := remove(t, d, lib, true, "1", "2")
		if got[0].File != FileNotDeleted || got[1].File != FileUnverified || !exists(song) || trackCount(t, d, 1)+trackCount(t, d, 2) != 0 {
			t.Fatalf("removals %+v %+v, audio kept %v", got[0], got[1], exists(song))
		}
	})
}

// A request that stops settles what it already removed.
func TestFinishSettlesEachFileOnce(t *testing.T) {
	d, lib := removalFixture(t, "song.mp3", "song.mp3", "song.mp3")
	writeRemovalAudio(t, filepath.Join(lib, "song.mp3"))
	remover, err := NewRemover(t.Context(), d, lib, true, noOtherLibraries)
	if err != nil {
		t.Fatal(err)
	}
	var removals []*Removal
	for _, id := range []string{"1", "2"} {
		removal, err := remover.Remove(t.Context(), id)
		if err != nil || removal.File != "" {
			t.Fatalf("settled early: %+v %v", removal, err)
		}
		removals = append(removals, removal)
	}
	remover.Finish(t.Context())
	for i, removal := range removals {
		if removal.File != FileShared || !reflect.DeepEqual(removal.SharedTracks, []int64{3}) {
			t.Errorf("removal %d = %+v", i, removal)
		}
	}
}

func TestRemoverRefusesToDeleteWithoutTheCompleteCheck(t *testing.T) {
	d, lib := removalFixture(t, "song.mp3")
	if _, err := NewRemover(t.Context(), nil, lib, false, nil); err == nil {
		t.Error("accepted no database")
	}
	if _, err := NewRemover(t.Context(), d, lib, true, nil); err == nil {
		t.Error("accepted no library check")
	}
	if _, err := NewRemover(t.Context(), d, lib, true, func(context.Context) (map[string][]string, []string, error) {
		return nil, nil, errors.New("unreadable")
	}); err == nil {
		t.Error("ignored a failed library check")
	}
	cancelled, cancel := context.WithCancel(t.Context())
	if _, err := NewRemover(cancelled, d, lib, true, func(context.Context) (map[string][]string, []string, error) {
		cancel()
		return map[string][]string{"/peer": {"/song.mp3"}}, nil, nil
	}); !errors.Is(err, context.Canceled) {
		t.Errorf("cancellation: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := NewRemover(t.Context(), d, lib, true, noOtherLibraries); err == nil {
		t.Error("ignored an unreadable collection")
	}
}
