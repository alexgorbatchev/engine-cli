package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
)

// The health check reports a problem with a track's audio exactly when the
// audio route refuses the same track.
func TestAPIVerifyAgreesWithTrackAudio(t *testing.T) {
	s, lib := testAPI(t)
	external := t.TempDir()
	for _, path := range []string{
		filepath.Join(lib, "Music", "in.mp3"),
		filepath.Join(filepath.Dir(lib), "beside", "beside.mp3"),
		filepath.Join(external, "external.mp3"),
		filepath.Join(external, "unreadable.mp3"),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("audio"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct{ name, stored, issue string }{
		{"in folder", "Music/in.mp3", ""},
		{"beside folder", "../beside/beside.mp3", ""},
		{"absolute", filepath.Join(external, "external.mp3"), ""},
		{"relative missing", "Music/gone.mp3", "missing_on_disk"},
		{"absolute missing", filepath.Join(external, "gone.mp3"), "missing_on_disk"},
	}
	data, err := os.ReadFile(filepath.Join("..", "fixturecapture", "testdata", "desktop-5.1.0-paths", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Libraries []struct {
			StoredPaths []struct{ Path string }
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Libraries) != 2 {
		t.Fatalf("libraries=%d, want 2", len(fixture.Libraries))
	}
	for _, captured := range fixture.Libraries {
		for _, track := range captured.StoredPaths {
			path := filepath.Join(lib, filepath.FromSlash(track.Path))
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("audio"), 0o600); err != nil {
				t.Fatal(err)
			}
			cases = append(cases, struct{ name, stored, issue string }{"Desktop " + track.Path, track.Path, ""})
		}
	}
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		// Reading the file's details still works; only opening it is refused.
		unreadable := filepath.Join(external, "unreadable.mp3")
		if err := os.Chmod(unreadable, 0); err != nil {
			t.Fatal(err)
		}
		cases = append(cases, struct{ name, stored, issue string }{"unreadable", unreadable, "audio_unreadable"})
	}
	switch runtime.GOOS {
	case "linux":
		cases = append(cases, struct{ name, stored, issue string }{"unmounted volume", "/run/media/engine-cli/absent-volume/song.mp3", "volume_not_mounted"})
	case "darwin":
		cases = append(cases, struct{ name, stored, issue string }{"unmounted volume", "/Volumes/engine-cli-absent-volume/song.mp3", "volume_not_mounted"})
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			d, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
			if err != nil {
				t.Fatal(err)
			}
			_, updateErr := d.Exec(`UPDATE Track SET path=? WHERE id=1`, test.stored)
			if err := d.Close(); err != nil || updateErr != nil {
				t.Fatal(err, updateErr)
			}
			audio := requestAPI(t, s, http.MethodGet, "/v1/tracks/1/audio", "").Code
			job := awaitAPIJob(t, s, submitAPIJob(t, s, "library.verify", `{}`))
			report, ok := job["result"].(map[string]any)
			if !ok {
				t.Fatalf("job=%+v", job)
			}
			var found []string
			issues, _ := report["issues"].([]any)
			for _, value := range issues {
				issue := value.(map[string]any)
				if issue["trackId"] == 1.0 {
					found = append(found, issue["type"].(string))
				}
			}
			if test.issue == "" {
				if audio != http.StatusOK || len(found) != 0 {
					t.Fatalf("audio=%d issues=%v", audio, found)
				}
				return
			}
			if audio != http.StatusNotFound || len(found) != 1 || found[0] != test.issue {
				t.Fatalf("audio=%d issues=%v, want 404 and %s", audio, found, test.issue)
			}
		})
	}
}
