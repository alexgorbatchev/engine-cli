package track

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/testaudio"
)

// A file inside the library is stored relative to it however the caller spells the path, so the same file is one
// track and stays valid when the library moves.
func TestAddTrackStoresLibraryRelativePathForEverySpelling(t *testing.T) {
	database, libDir, _ := createTestDB(t)
	if err := os.MkdirAll(filepath.Join(libDir, "Music"), 0o700); err != nil {
		t.Fatal(err)
	}
	audio := filepath.Join(libDir, "Music", "song.mp3")
	testaudio.Write(t, audio)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(libDir, link); err != nil {
		t.Fatal(err)
	}
	t.Chdir(libDir)
	want := filepath.Join("Music", "song.mp3")
	var first int64
	for _, tt := range []struct{ name, library, file string }{
		{"file through the link", libDir, filepath.Join(link, "Music", "song.mp3")},
		{"library through the link", link, audio},
		{"relative file", libDir, "./Music/song.mp3"},
	} {
		result, err := AddTrack(context.Background(), database, tt.library, tt.file, "", false, fakeRunner(`{}`))
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if first == 0 {
			first = result.Track.ID
		}
		if result.Track.ID != first || result.Track.PathString() != want {
			t.Fatalf("%s: track %d stored as %q, want track %d as %q", tt.name, result.Track.ID, result.Track.PathString(), first, want)
		}
	}
}
