package mediapath

import (
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"testing"
)

func TestResolve(t *testing.T) {
	library := filepath.Join(t.TempDir(), "Engine Library")
	separator := string(filepath.Separator)
	external := t.TempDir() + separator + "Music" + separator + ".." + separator + "external.mp3"
	for _, test := range []struct{ name, stored, want string }{
		{"in folder", "Music/song.mp3", filepath.Join(library, "Music", "song.mp3")},
		{"beside folder", "../Music/song.mp3", filepath.Join(filepath.Dir(library), "Music", "song.mp3")},
		{"absolute", external, external},
		{"empty", "", library},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := Resolve(library, test.stored); got != test.want {
				t.Fatalf("Resolve(%q)=%q, want %q", test.stored, got, test.want)
			}
		})
	}
}

func TestVolumeRoot(t *testing.T) {
	alex := func(name string) bool { return name == "alex" }
	for _, test := range []struct{ goos, path, want string }{
		{"darwin", "/Volumes/USB/Music/song.mp3", "/Volumes/USB"},
		{"darwin", "/Volumes/song.mp3", ""},
		{"darwin", "/Users/alex/Volumes/USB/song.mp3", ""},
		{"linux", "/run/media/alex/USB/song.mp3", "/run/media/alex/USB"},
		{"linux", "/run/media/alex/song.mp3", ""},
		{"linux", "/media/alex/USB/song.mp3", "/media/alex/USB"},
		{"linux", "/media/alex/song.mp3", ""},
		{"linux", "/media/usb0/Music/song.mp3", "/media/usb0"},
		{"linux", "/media/song.mp3", ""},
		{"linux", "/mnt/usb/song.mp3", ""},
		{"linux", "/home/alex/Music/song.mp3", ""},
		{"windows", "/Music/song.mp3", ""},
		{"plan9", "/Volumes/USB/song.mp3", ""},
	} {
		t.Run(test.goos+test.path, func(t *testing.T) {
			if got := volumeRoot(test.goos, test.path, alex); got != test.want {
				t.Fatalf("volumeRoot=%q, want %q", got, test.want)
			}
		})
	}
}

func TestVolumeNotMounted(t *testing.T) {
	if path := absentVolume(t); !VolumeNotMounted(path) {
		t.Fatalf("an absent volume is reported mounted: %s", path)
	}
	if path := filepath.Join(t.TempDir(), "deleted", "song.mp3"); VolumeNotMounted(path) {
		t.Fatalf("a deleted folder is reported as an unmounted volume: %s", path)
	}
}

func TestVolumeName(t *testing.T) {
	alex := func(name string) bool { return name == "alex" }
	for _, test := range []struct{ goos, path, want string }{
		{"darwin", "/Volumes/DJ SSD/Music/song.mp3", "DJ SSD"},
		{"linux", "/run/media/alex/USB/song.mp3", "USB"},
		{"linux", "/media/alex/Sets/song.mp3", "Sets"},
		{"linux", "/home/alex/Music/song.mp3", ""},
	} {
		t.Run(test.goos+test.path, func(t *testing.T) {
			if got := volumeName(test.goos, test.path, alex); got != test.want {
				t.Fatalf("volumeName=%q, want %q", got, test.want)
			}
		})
	}
	if runtime.GOOS == "windows" {
		if got := VolumeName(`D:\Music\song.mp3`); got != "D:" {
			t.Fatalf("VolumeName returned %q for drive D:", got)
		}
	}
	if got := VolumeName(absentVolume(t)); got == "" {
		t.Fatalf("VolumeName returned empty for absent volume")
	}
}

func TestIsUser(t *testing.T) {
	current, err := user.Current()
	if err != nil {
		t.Skip("the current user has no account record")
	}
	if !isUser(current.Username) || isUser("engine-cli-no-such-user") {
		t.Fatalf("account lookup is wrong for %q", current.Username)
	}
}

// absentVolume names a file on a volume this computer does not have.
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
	t.Skip("no location on this system names an attached volume")
	return ""
}
