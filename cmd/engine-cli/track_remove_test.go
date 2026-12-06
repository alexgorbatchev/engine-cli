package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/state"
)

// sharedRemovalLibrary stores one file as tracks 1 to 3, and remembers the
// library and each other library in the returned state database.
func sharedRemovalLibrary(t *testing.T, others ...string) (lib, song, statePath string) {
	t.Helper()
	lib = createTestLibrary(t)
	song = filepath.Join(lib, "shared.mp3")
	if err := os.WriteFile(song, []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	storeSharedSong(t, lib, song, 101, 102, 103)
	statePath = filepath.Join(t.TempDir(), "state.db")
	store, err := state.Open(statePath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, path := range append(others, lib) {
		if err := store.Remember(t.Context(), path); err != nil {
			t.Fatal(err)
		}
	}
	return lib, song, statePath
}

func storeSharedSong(t *testing.T, lib, song string, ids ...int) {
	t.Helper()
	d, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, id := range ids {
		if _, err := d.Exec(`INSERT INTO Track(id,path,title) VALUES(?,?,'Shared')`, id, song); err != nil {
			t.Fatal(err)
		}
	}
}

func requireOutput(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, text := range want {
		if !strings.Contains(out, text) {
			t.Fatalf("output misses %q:\n%s", text, out)
		}
	}
}

func TestTrackRmReportsWhatHappenedToTheAudioFile(t *testing.T) {
	t.Setenv("AGENT", "0")
	lib, song, statePath := sharedRemovalLibrary(t)
	// A library selected by a relative path is still itself, not another library.
	t.Chdir(filepath.Dir(lib))
	remove := func(ids ...string) string {
		t.Helper()
		out, err := executeCommand(append([]string{"-l", filepath.Base(lib), "track", "rm", "--delete-file", "--state-db", statePath}, ids...)...)
		if err != nil {
			t.Fatalf("track rm: %v\n%s", err, out)
		}
		return out
	}
	requireOutput(t, remove("101"), `Removed track "Shared" [id:101]`, "Kept audio file: still in use", "Used by track [id:102]", "Used by track [id:103]")
	if _, err := os.Stat(song); err != nil {
		t.Fatalf("deleted shared audio: %v", err)
	}
	out := remove("102", "103")
	if strings.Count(out, "Deleted audio file from disk") != 2 {
		t.Fatalf("the last removal did not decide both files:\n%s", out)
	}
	if _, err := os.Stat(song); !os.IsNotExist(err) {
		t.Fatalf("kept unused audio: %v", err)
	}
	storeSharedSong(t, lib, song, 104)
	requireOutput(t, remove("104"), "Audio file was already missing")
}

func TestTrackRmKeepsAudioOtherKnownLibrariesMayUse(t *testing.T) {
	peer := createTestLibrary(t)
	offline := filepath.Join(t.TempDir(), "offline")
	for _, tt := range []struct {
		name, library, file string
		human, agent        string
	}{
		{"used", peer, "shared", "Used by library " + displayPath(peer), "shared_with: " + displayPath(peer)},
		{"unreadable", offline, "unverified", "Could not read library " + displayPath(offline), "unavailable: " + displayPath(offline)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("AGENT", "0")
			lib, song, statePath := sharedRemovalLibrary(t, tt.library)
			if tt.library == peer {
				storeSharedSong(t, peer, song, 101)
			}
			out, err := executeCommand("-l", lib, "track", "rm", "101", "102", "--delete-file", "--state-db", statePath)
			if err != nil {
				t.Fatal(err)
			}
			requireOutput(t, out, "Kept audio file", tt.human)
			t.Setenv("AGENT", "1")
			out, err = executeCommand("-l", lib, "track", "rm", "103", "--delete-file", "--state-db", statePath)
			if err != nil {
				t.Fatal(err)
			}
			requireOutput(t, out, "deleted_track_id: 103", "deleted_file: false", "file: "+tt.file, tt.agent)
			if _, err := os.Stat(song); err != nil {
				t.Fatalf("deleted audio: %v", err)
			}
		})
	}
}

// A non-regular target must stay untouched, while a dangling link has no audio to delete.
func TestTrackRmReportsAFileItCouldNotDelete(t *testing.T) {
	t.Setenv("AGENT", "0")
	lib, song, statePath := sharedRemovalLibrary(t)
	directories := []string{t.TempDir(), t.TempDir()}
	targets := append(directories, filepath.Join(lib, "absent.mp3"))
	links := []string{filepath.Join(lib, "link1.mp3"), filepath.Join(lib, "link2.mp3"), filepath.Join(lib, "dangling.mp3")}
	for i, link := range links {
		if err := os.Symlink(targets[i], link); err != nil {
			t.Skipf("symbolic links unavailable: %v", err)
		}
		storeSharedSong(t, lib, link, 201+i)
	}
	remove := func(ids ...string) string {
		t.Helper()
		out, err := executeCommand(append([]string{"-l", lib, "track", "rm", "--delete-file", "--state-db", statePath}, ids...)...)
		if err != nil {
			t.Fatalf("track rm: %v\n%s", err, out)
		}
		return out
	}
	requireOutput(t, remove("201", "101", "102", "103"), `Removed track "Shared" [id:201]`, "Kept audio file: could not be deleted", "Deleted audio file from disk")
	t.Setenv("AGENT", "1")
	requireOutput(t, remove("202"), "deleted_track_id: 202", "deleted_file: false", "file: not_deleted")
	requireOutput(t, remove("203"), "deleted_track_id: 203", "deleted_file: false", "file: missing")
	for _, dir := range directories {
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("removed the directory target: %v", err)
		}
	}
	if _, err := os.Stat(song); !os.IsNotExist(err) {
		t.Fatalf("kept unused audio: %v", err)
	}
	for _, link := range links {
		if _, err := os.Lstat(link); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTrackRmStopsAndReportsCompletedRemovals(t *testing.T) {
	lib, song, statePath := sharedRemovalLibrary(t)
	t.Setenv("AGENT", "1")
	out, err := executeCommand("-l", lib, "track", "rm", "101", "999", "102", "103", "--delete-file", "--state-db", statePath)
	if err == nil {
		t.Fatalf("removed an unknown track:\n%s", out)
	}
	requireOutput(t, out, "deleted_track_id: 101", "file: shared", "shared_track_id: 102")
	if _, err := os.Stat(song); err != nil || strings.Contains(out, "deleted_track_id: 102") {
		t.Fatalf("continued after the failure: %v\n%s", err, out)
	}
}

func TestTrackRmRefusesToDeleteAudioWithoutTheKnownLibraries(t *testing.T) {
	lib, song, _ := sharedRemovalLibrary(t)
	damaged := filepath.Join(t.TempDir(), "state.db")
	if err := os.WriteFile(damaged, []byte("not a database, but long enough to be read as one"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := executeCommand("-l", lib, "track", "rm", "101", "102", "103", "--delete-file", "--state-db", damaged); err == nil {
		t.Fatalf("deleted audio without the known libraries:\n%s", out)
	}
	if _, err := os.Stat(song); err != nil {
		t.Fatal(err)
	}
}
