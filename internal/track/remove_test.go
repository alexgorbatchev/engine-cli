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
	return remover.Remove(ctx, identifier)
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
				want := &Removal{TrackID: 1, Title: "Song", File: FileShared, SharedTracks: []int64{2}}
				if removed == "2" {
					want.TrackID, want.SharedTracks = 2, []int64{1}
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
			if id != "3" && (removals[0].File != FileShared || !exists(a) || !exists(b)) {
				t.Errorf("after track %s: %+v", id, removals[0])
			}
		}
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
	if _, err := history.Undo(t.Context(), lib, entry.ID, history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	if !exists(a) || !exists(b) || trackCount(t, d, 1)+trackCount(t, d, 2)+trackCount(t, d, 3) != 3 {
		t.Fatal("undo left removed audio or tracks")
	}
}

// The removed track's own name goes last and once, so failing on another name
// leaves the track's audio where it was.
func TestFilesToDeleteOrdersNames(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink(dir, filepath.Join(dir, "Linked")); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}
	own, hard := filepath.Join(dir, "own.mp3"), filepath.Join(dir, "hard.mp3")
	got := filesToDelete([]string{filepath.Join(dir, "Linked", "own.mp3"), hard, filepath.Join(dir, "Linked", "hard.mp3"), own}, own)
	if want := []string{hard, own}; !reflect.DeepEqual(got, want) {
		t.Fatalf("names %v, want %v", got, want)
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
	for _, want := range []*Removal{
		{TrackID: 1, Title: "Song", File: FileShared, SharedTracks: []int64{}, SharedWith: []string{"/b", "/z"}},
		{TrackID: 2, Title: "Song", File: FileDeleted},
		{TrackID: 3, Title: "Song", File: FileMissing},
	} {
		got, err := remover.Remove(t.Context(), string(rune('0'+want.TrackID)))
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("removal %+v, want %+v, %v", got, want, err)
		}
	}
	if !exists(song) || exists(own) {
		t.Fatal("kept the wrong file")
	}
}

func TestRemoveKeepsTheRowAndEveryFileWhenItCannotFinish(t *testing.T) {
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
	t.Run("file cannot be deleted", func(t *testing.T) {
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
		if _, err := removeTrack(t.Context(), d, lib, "1", true); err == nil || !exists(song) || trackCount(t, d, 1) != 1 {
			t.Fatalf("error %v, audio kept %v, rows %d", err, exists(song), trackCount(t, d, 1))
		}
	})
	t.Run("file cannot be preserved for undo", func(t *testing.T) {
		d, lib := removalFixture(t, "link.mp3")
		link := filepath.Join(lib, "link.mp3")
		if err := os.Symlink(filepath.Join(lib, "absent.mp3"), link); err != nil {
			t.Skipf("symbolic links unavailable: %v", err)
		}
		_, err := history.Run(t.Context(), lib, "track.rm", history.ScopeCollection, nil, func(ctx context.Context) error {
			_, err := removeTrack(ctx, d, lib, "1", true)
			return err
		})
		if err == nil || !exists(link) || trackCount(t, d, 1) != 1 {
			t.Fatalf("error %v, link kept %v", err, exists(link))
		}
	})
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
