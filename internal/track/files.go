package track

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

// MaxListedFiles caps recursive file listings so a broad root never hangs the API.
const MaxListedFiles = 2000

// FileEntry is one audio or image file in a confined folder listing.
type FileEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Size int64  `json:"size"`
}

// FileListing lists child folders and matching files inside allowed roots.
type FileListing struct {
	Roots     []FolderRoot `json:"roots"`
	Path      string       `json:"path"`
	Parent    string       `json:"parent,omitempty"`
	Folders   []Folder     `json:"folders"`
	Files     []FileEntry  `json:"files"`
	Truncated bool         `json:"truncated,omitempty"`
}

var audioExtensions = map[string]bool{
	".mp3":  true,
	".flac": true,
	".wav":  true,
	".aiff": true,
	".aif":  true,
	".m4a":  true,
	".aac":  true,
	".ogg":  true,
	".opus": true,
	".alac": true,
	".wma":  true,
}

var imageExtensions = map[string]bool{
	".jpg":  true,
	".jpeg": true,
	".png":  true,
	".gif":  true,
}

// IsSupportedAudioPath reports whether path has a recognized audio file extension.
func IsSupportedAudioPath(path string) bool {
	return audioExtensions[strings.ToLower(filepath.Ext(path))]
}

// IsSupportedImagePath reports whether path has a recognized cover image extension.
func IsSupportedImagePath(path string) bool {
	return imageExtensions[strings.ToLower(filepath.Ext(path))]
}

// ClassifyAudioPath validates an audio path on disk and maps common input mistakes
// to stable error codes instead of generic tool failures.
func ClassifyAudioPath(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		switch {
		case errors.Is(err, os.ErrNotExist):
			return &progress.Error{Code: "file_not_found", Cause: fmt.Errorf("file not found: %s", path)}
		case errors.Is(err, os.ErrPermission):
			return &progress.Error{Code: "permission_denied", Cause: fmt.Errorf("permission denied: %s", path)}
		default:
			return err
		}
	}
	if info.IsDir() {
		return &progress.Error{Code: "path_is_directory", Cause: fmt.Errorf("path is a folder: %s", path)}
	}
	if !info.Mode().IsRegular() {
		return &progress.Error{Code: "unsupported_audio_format", Cause: fmt.Errorf("path is not a regular audio file: %s", path)}
	}
	if !IsSupportedAudioPath(path) {
		return &progress.Error{Code: "unsupported_audio_format", Cause: fmt.Errorf("unsupported audio format: %s", filepath.Base(path))}
	}
	return nil
}

// ListFiles lists folders and matching files ("audio" or "image") under path,
// confined to roots against path escape and symlinks. When recursive is true,
// Files holds matching files under path and its non-hidden subfolders, capped at MaxListedFiles.
func ListFiles(roots []FolderRoot, path, kind string, recursive bool) (*FileListing, error) {
	if kind == "" {
		kind = "audio"
	}
	if kind != "audio" && kind != "image" {
		return nil, fmt.Errorf("kind must be audio or image")
	}
	if len(roots) == 0 {
		return nil, &progress.Error{Code: "folder_outside_roots", Cause: errors.New("no folder is available to browse")}
	}
	if path == "" {
		path = roots[0].Path
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, &progress.Error{Code: "file_not_found", Cause: err}
		}
		if errors.Is(err, os.ErrPermission) {
			return nil, &progress.Error{Code: "permission_denied", Cause: err}
		}
		return nil, err
	}
	root, ok := rootOf(roots, real)
	if !ok {
		return nil, &progress.Error{Code: "folder_outside_roots", Cause: errors.New("the folder is outside the library and Music folders")}
	}
	info, err := os.Stat(real)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, &progress.Error{Code: "not_a_directory", Cause: fmt.Errorf("%s is not a folder", path)}
	}
	matches := IsSupportedAudioPath
	if kind == "image" {
		matches = IsSupportedImagePath
	}
	listing := &FileListing{Roots: roots, Path: real, Folders: []Folder{}, Files: []FileEntry{}}
	if real != root.Path {
		listing.Parent = filepath.Dir(real)
	}
	entries, err := os.ReadDir(real)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		child := filepath.Join(real, entry.Name())
		childReal, err := filepath.EvalSymlinks(child)
		if err != nil {
			continue
		}
		if _, inside := rootOf(roots, childReal); !inside {
			continue
		}
		childInfo, err := os.Stat(childReal)
		if err != nil {
			continue
		}
		if childInfo.IsDir() {
			listing.Folders = append(listing.Folders, Folder{Name: entry.Name(), Path: childReal})
		} else if childInfo.Mode().IsRegular() && matches(childReal) && !recursive {
			listing.Files = append(listing.Files, FileEntry{Name: entry.Name(), Path: childReal, Size: childInfo.Size()})
		}
	}
	sort.Slice(listing.Folders, func(i, j int) bool {
		return strings.ToLower(listing.Folders[i].Name) < strings.ToLower(listing.Folders[j].Name)
	})
	if recursive {
		if err := collectFilesRecursive(roots, real, matches, listing); err != nil {
			return nil, err
		}
	}
	sort.Slice(listing.Files, func(i, j int) bool {
		return strings.ToLower(listing.Files[i].Path) < strings.ToLower(listing.Files[j].Path)
	})
	return listing, nil
}

func collectFilesRecursive(roots []FolderRoot, start string, matches func(string) bool, listing *FileListing) error {
	var walk func(dir string, visited map[string]bool) error
	walk = func(dir string, visited map[string]bool) error {
		if visited[dir] {
			return nil
		}
		visited[dir] = true
		entries, err := os.ReadDir(dir)
		if err != nil {
			if errors.Is(err, fs.ErrPermission) {
				return nil
			}
			return err
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			child := filepath.Join(dir, entry.Name())
			childReal, err := filepath.EvalSymlinks(child)
			if err != nil {
				continue
			}
			if _, inside := rootOf(roots, childReal); !inside {
				continue
			}
			info, err := os.Stat(childReal)
			if err != nil {
				continue
			}
			if info.IsDir() {
				if err := walk(childReal, visited); err != nil {
					return err
				}
				if listing.Truncated {
					return nil
				}
				continue
			}
			if info.Mode().IsRegular() && matches(childReal) {
				if len(listing.Files) >= MaxListedFiles {
					listing.Truncated = true
					return nil
				}
				listing.Files = append(listing.Files, FileEntry{Name: entry.Name(), Path: childReal, Size: info.Size()})
			}
		}
		return nil
	}
	return walk(start, map[string]bool{})
}
