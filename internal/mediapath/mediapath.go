// Package mediapath locates the audio file a track's stored path names.
package mediapath

import (
	"errors"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
)

// Resolve joins a relative stored path to the library directory and returns an
// absolute stored path unchanged. It reads nothing from disk.
func Resolve(libraryDir, stored string) string {
	if !filepath.IsAbs(stored) {
		stored = filepath.Join(libraryDir, stored)
	}
	return stored
}

// VolumeNotMounted reports whether an absent file lies on an attached volume
// that is not mounted. Only locations where the system itself creates and
// removes the volume's folder count: elsewhere, such as a folder under /mnt, an
// unmounted volume looks the same as a deleted folder.
func VolumeNotMounted(path string) bool {
	root := volumeRoot(runtime.GOOS, filepath.Clean(path), isUser)
	if root == "" {
		return false
	}
	_, err := os.Lstat(root)
	return errors.Is(err, fs.ErrNotExist)
}

// VolumeName returns the display name of the mounted/unmounted volume holding
// path (for example "DJ SSD" for "/Volumes/DJ SSD/Music/a.mp3" or "D:" on Windows),
// or "" when path is not on an attached volume root.
func VolumeName(path string) string {
	return volumeName(runtime.GOOS, filepath.Clean(path), isUser)
}

func volumeName(goos, path string, isUser func(string) bool) string {
	root := volumeRoot(goos, path, isUser)
	if root == "" {
		return ""
	}
	if goos == "windows" {
		return strings.TrimSuffix(root, `\`)
	}
	parts := strings.Split(strings.TrimRight(root, "/"), "/")
	return parts[len(parts)-1]
}

// volumeRoot returns the folder the system creates when it mounts the attached
// volume holding path, or "" when path is not on one.
func volumeRoot(goos, path string, isUser func(string) bool) string {
	switch goos {
	case "darwin":
		return mountFolder(path, "/Volumes/", 1)
	case "linux":
		if root := mountFolder(path, "/run/media/", 2); root != "" {
			return root
		}
		// Desktops mount at /media/<user>/<volume>; other tools at /media/<volume>.
		root := mountFolder(path, "/media/", 1)
		if owner := strings.TrimPrefix(root, "/media/"); owner != "" && isUser(owner) {
			return mountFolder(path, "/media/", 2)
		}
		return root
	case "windows":
		if volume := filepath.VolumeName(path); volume != "" {
			return volume + `\`
		}
	}
	return ""
}

// mountFolder returns the folder depth levels below parent that holds path, or
// "" when path is not inside such a folder.
func mountFolder(path, parent string, depth int) string {
	rest, ok := strings.CutPrefix(path, parent)
	if !ok {
		return ""
	}
	names := strings.Split(rest, "/")
	if len(names) <= depth {
		return ""
	}
	return parent + strings.Join(names[:depth], "/")
}

func isUser(name string) bool {
	_, err := user.Lookup(name)
	return err == nil
}
