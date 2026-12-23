package verify

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
)

func TestVerifyLibraryResolvesStoredPaths(t *testing.T) {
	root := t.TempDir()
	library := filepath.Join(root, "Engine Library")
	writeAudio(t, filepath.Join(library, "Music", "in.mp3"))
	writeAudio(t, filepath.Join(root, "Music", "beside.mp3"))
	external := writeAudio(t, filepath.Join(t.TempDir(), "external.mp3"))
	directory := filepath.Join(root, "folder.mp3")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, stored string
		want         IssueType
	}{
		{"in folder", "Music/in.mp3", ""},
		{"beside folder", "../Music/beside.mp3", ""},
		{"absolute", external, ""},
		{"relative missing", "Music/gone.mp3", IssueMissingOnDisk},
		{"beside missing", "../Music/gone.mp3", IssueMissingOnDisk},
		{"absolute missing", filepath.Join(root, "gone", "gone.mp3"), IssueMissingOnDisk},
		{"unmounted volume", absentVolume(t), IssueVolumeNotMounted},
		{"unreadable", unreadableAudio(t, root), IssueAudioUnreadable},
		{"not a file", directory, IssueAudioUnreadable},
		{"no stored path", "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.stored == "" && test.name != "no stored path" {
				t.Skip("this system cannot represent the case")
			}
			report := verifyTrack(t, library, test.stored)
			counts := map[IssueType]int{
				IssueMissingOnDisk:    report.MissingOnDiskCount,
				IssueVolumeNotMounted: report.NotMountedCount,
				IssueAudioUnreadable:  report.UnreadableCount,
			}
			for issueType, count := range counts {
				want := 0
				if issueType == test.want {
					want = 1
				}
				if count != want {
					t.Errorf("%s count=%d, want %d", issueType, count, want)
				}
			}
			if test.want == "" {
				if !report.IsHealthy {
					t.Fatalf("reachable audio reported: %+v", report.Issues)
				}
				return
			}
			if report.IsHealthy || len(report.Issues) != 1 {
				t.Fatalf("issues=%+v", report.Issues)
			}
			issue := report.Issues[0]
			if issue.Type != test.want || issue.TrackID != 1 || issue.Path != test.stored {
				t.Fatalf("issue=%+v", issue)
			}
			for _, diagnostic := range []string{"permission denied", "open ", "no such file"} {
				if strings.Contains(issue.Description, diagnostic) {
					t.Fatalf("description carries the system error: %q", issue.Description)
				}
			}
		})
	}
}

func TestVerifyLibraryResolvesDesktopWrittenPaths(t *testing.T) {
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
		t.Run(captured.StoredPaths[0].Path, func(t *testing.T) {
			library := filepath.Join(t.TempDir(), "Engine Library")
			for _, track := range captured.StoredPaths {
				audio := writeAudio(t, filepath.Join(library, filepath.FromSlash(track.Path)))
				if report := verifyTrack(t, library, track.Path); !report.IsHealthy {
					t.Fatalf("reachable audio reported: %+v", report.Issues)
				}
				if err := os.Remove(audio); err != nil {
					t.Fatal(err)
				}
				if report := verifyTrack(t, library, track.Path); report.MissingOnDiskCount != 1 {
					t.Fatalf("missing audio %q not reported: %+v", track.Path, report.Issues)
				}
			}
		})
	}
}

func TestVerifyLibraryOfMostlyAbsolutePaths(t *testing.T) {
	root := t.TempDir()
	library := filepath.Join(root, "Engine Library")
	database := libraryWithTrack(t, "Music/in-0.mp3")
	tx, err := database.Begin()
	if err != nil {
		t.Fatal(err)
	}
	removed := ""
	for i := range 243 {
		stored := fmt.Sprintf("Music/in-%d.mp3", i)
		path := filepath.Join(library, filepath.FromSlash(stored))
		if i >= 8 {
			path = filepath.Join(root, "Music", fmt.Sprintf("beside-%d.mp3", i))
			stored = path
			removed = path
		}
		writeAudio(t, path)
		if i > 0 {
			if _, err := tx.Exec(`INSERT INTO Track(id,path,fileBytes) VALUES(?,?,5)`, i+1, stored); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	report, err := VerifyLibrary(t.Context(), database, library)
	if err != nil || report.TotalTracks != 243 || report.MissingOnDiskCount != 0 || !report.IsHealthy {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	if err := os.Remove(removed); err != nil {
		t.Fatal(err)
	}
	report, err = VerifyLibrary(t.Context(), database, library)
	if err != nil || report.MissingOnDiskCount != 1 || len(report.Issues) != 1 || report.Issues[0].TrackID != 243 || report.Issues[0].Path != removed {
		t.Fatalf("report=%+v err=%v", report, err)
	}
}

func TestVerifyLibraryComparesSizeOfAbsolutePath(t *testing.T) {
	library := t.TempDir()
	database := libraryWithTrack(t, writeAudio(t, filepath.Join(t.TempDir(), "external.mp3")))
	if _, err := database.Exec(`UPDATE Track SET fileBytes=99`); err != nil {
		t.Fatal(err)
	}
	report, err := VerifyLibrary(t.Context(), database, library)
	if err != nil {
		t.Fatal(err)
	}
	if report.BytesMismatchCount != 1 || report.MissingOnDiskCount != 0 || report.Issues[0].Type != IssueFileBytesMismatch {
		t.Fatalf("report=%+v", report)
	}
}

func verifyTrack(t *testing.T, library, stored string) *VerifyReport {
	t.Helper()
	report, err := VerifyLibrary(t.Context(), libraryWithTrack(t, stored), library)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func libraryWithTrack(t *testing.T, stored string) *sql.DB {
	t.Helper()
	database, err := db.Open(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := db.InitSchema(t.Context(), database); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`INSERT INTO Track(id,path,fileBytes) VALUES(1,?,5)`, stored); err != nil {
		t.Fatal(err)
	}
	return database
}

func writeAudio(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// unreadableAudio returns a file whose folder refuses access, or "" where the
// system or a privileged account ignores the permission.
func unreadableAudio(t *testing.T, root string) string {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		return ""
	}
	path := writeAudio(t, filepath.Join(root, "private", "song.mp3"))
	folder := filepath.Dir(path)
	if err := os.Chmod(folder, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(folder, 0o700); err != nil {
			t.Error(err)
		}
	})
	return path
}

// absentVolume names a file on a volume this computer does not have, or "".
func absentVolume(t *testing.T) string {
	t.Helper()
	switch runtime.GOOS {
	case "darwin":
		return "/Volumes/engine-cli-absent-volume/Music/song.mp3"
	case "linux":
		return "/run/media/engine-cli/absent-volume/Music/song.mp3"
	case "windows":
		for letter := 'Z'; letter > 'C'; letter-- {
			root := string(letter) + `:\`
			if _, err := os.Lstat(root); os.IsNotExist(err) {
				return root + `Music\song.mp3`
			}
		}
	}
	return ""
}
