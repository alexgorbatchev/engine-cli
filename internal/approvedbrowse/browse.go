// Package approvedbrowse lists interchange locations explicitly configured by the Engine operator.
package approvedbrowse

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	ErrOutside     = errors.New("folder is outside the approved locations")
	ErrUnavailable = errors.New("approved folder is unavailable")
)

const pageSize = 100

type Place struct {
	Path string `json:"path"`
	Name string `json:"name"`
}

type Entry struct {
	Place
	Directory bool `json:"directory"`
}

type Listing struct {
	Roots   []Place `json:"roots"`
	Path    string  `json:"path,omitempty"`
	Parent  string  `json:"parent,omitempty"`
	Entries []Entry `json:"entries"`
	Next    string  `json:"next,omitempty"`
}

type approvedRoot struct {
	Place
	info  os.FileInfo
	mount uint64
}

type Locations struct {
	roots []approvedRoot
}

type Request struct {
	Kind   string
	Root   string
	Path   string
	After  string
	Search string
}

// Configure captures the identity of the configured folders and approved mounts.
// A detached or replaced directory must be approved again by restarting Engine.
func Configure(ctx context.Context, music, removable []string) *Locations {
	return configuredLocations(music, removable, func(dir *os.Root, id uint64) bool {
		return isRemovable(ctx, dir, id)
	})
}

func configuredLocations(music, removable []string, verifyVolume func(*os.Root, uint64) bool) *Locations {
	locations := &Locations{}
	for _, path := range music {
		// A drive root cannot be approved as a music folder.
		if filepath.Dir(path) != path {
			locations.add(path, nil)
		}
	}
	for _, path := range removable {
		locations.add(path, verifyVolume)
	}
	return locations
}

func (l *Locations) add(path string, verifyVolume func(*os.Root, uint64) bool) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || protectedSystemPath(path) || l.find(path) != nil {
		return
	}
	// Local configuration is trusted, but aliases to unapproved or hidden directories are not.
	physical, err := filepath.EvalSymlinks(path)
	if err != nil || physical != path {
		return
	}
	for part := path; filepath.Dir(part) != part; part = filepath.Dir(part) {
		if excludedName(filepath.Base(part)) {
			return
		}
	}
	before, err := os.Lstat(path)
	if err != nil || !before.IsDir() || excluded(before) {
		return
	}
	dir, err := os.OpenRoot(path)
	if err != nil {
		return
	}
	defer dir.Close()
	info, err := dir.Stat(".")
	if err != nil || !os.SameFile(before, info) || excluded(info) {
		return
	}
	id, err := mountID(dir, ".")
	if err == nil && (verifyVolume == nil || verifyVolume(dir, id)) {
		name := filepath.Base(path)
		if filepath.Dir(path) == path {
			name = filepath.VolumeName(path)
		}
		l.roots = append(l.roots, approvedRoot{Place{path, name}, info, id})
	}
}

func (l *Locations) find(path string) *approvedRoot {
	for i := range l.roots {
		if l.roots[i].Path == path {
			return &l.roots[i]
		}
	}
	return nil
}

func (l *Locations) List(ctx context.Context, req Request) (*Listing, error) {
	result := &Listing{Roots: []Place{}, Entries: []Entry{}}
	for _, root := range l.roots {
		result.Roots = append(result.Roots, root.Place)
	}
	if req.Root == "" && req.Path == "" && req.After == "" {
		return result, nil
	}
	root := l.find(req.Root)
	if root == nil || req.Path == "" || filepath.Clean(req.Path) != req.Path {
		return nil, ErrOutside
	}
	rel, err := filepath.Rel(root.Path, req.Path)
	if err != nil || !filepath.IsAbs(req.Path) || !filepath.IsLocal(rel) {
		return nil, ErrOutside
	}
	dir, err := root.open(rel)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	result.Path = req.Path
	if rel != "." {
		result.Parent = filepath.Dir(req.Path)
	}
	result.Entries, result.Next, err = page(ctx, dir, root.mount, req)
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (r *approvedRoot) open(rel string) (*os.Root, error) {
	dir, err := os.OpenRoot(r.Path)
	if err != nil {
		return nil, ErrUnavailable
	}
	info, statErr := dir.Stat(".")
	id, mountErr := mountID(dir, ".")
	if statErr != nil || mountErr != nil || !os.SameFile(info, r.info) || id != r.mount || excluded(info) {
		dir.Close()
		return nil, ErrUnavailable
	}
	if rel == "." {
		return dir, nil
	}
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		child, err := openChild(dir, part, r.mount)
		dir.Close()
		if err != nil {
			return nil, err
		}
		dir = child
	}
	return dir, nil
}

func openChild(parent *os.Root, name string, mount uint64) (*os.Root, error) {
	if excludedName(name) {
		return nil, ErrOutside
	}
	before, err := parent.Lstat(name)
	if err != nil {
		return nil, ErrUnavailable
	}
	if !before.IsDir() || excluded(before) {
		return nil, ErrOutside
	}
	child, err := parent.OpenRoot(name)
	if err != nil {
		return nil, ErrUnavailable
	}
	after, statErr := child.Stat(".")
	id, mountErr := mountID(child, ".")
	if statErr != nil || mountErr != nil || !os.SameFile(before, after) || id != mount || excluded(after) {
		child.Close()
		return nil, ErrOutside
	}
	return child, nil
}

func page(ctx context.Context, dir *os.Root, mount uint64, req Request) ([]Entry, string, error) {
	file, err := dir.Open(".")
	if err != nil {
		return nil, "", ErrUnavailable
	}
	defer file.Close()
	entries := make([]Entry, 0, pageSize+1)
	search := strings.ToLower(req.Search)
	for {
		if err := ctx.Err(); err != nil {
			return nil, "", err
		}
		batch, err := file.ReadDir(128)
		if err != nil && err != io.EOF {
			return nil, "", ErrUnavailable
		}
		for _, entry := range batch {
			name := entry.Name()
			if name <= req.After || excludedName(name) || !strings.Contains(strings.ToLower(name), search) || len(entries) > pageSize && name >= entries[pageSize].Name {
				continue
			}
			info, err := dir.Lstat(name)
			if err != nil || excluded(info) || !(info.IsDir() || req.Kind == "import" && info.Mode().IsRegular() && importFile(name)) {
				continue
			}
			id, err := mountID(dir, name)
			if err != nil || id != mount {
				continue
			}
			index, _ := slices.BinarySearchFunc(entries, name, func(entry Entry, name string) int {
				return strings.Compare(entry.Name, name)
			})
			if len(entries) > pageSize {
				entries = entries[:pageSize]
			}
			entries = slices.Insert(entries, index, Entry{Place{filepath.Join(req.Path, name), name}, info.IsDir()})
		}
		if err == io.EOF {
			break
		}
	}
	if len(entries) > pageSize {
		return entries[:pageSize], entries[pageSize-1].Name, nil
	}
	return entries, "", nil
}

func importFile(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".xml", ".m3u", ".m3u8":
		return true
	}
	return false
}

func excluded(info os.FileInfo) bool {
	return excludedName(info.Name()) || systemEntry(info)
}

// Unix system hierarchies do not consistently mark their directories hidden.
func protectedSystemPath(path string) bool {
	var protected []string
	switch runtime.GOOS {
	case "linux":
		// Desktop automounters use /run/media for approved removable volumes.
		if strings.HasPrefix(path, "/run/media/") {
			return false
		}
		protected = []string{"/bin", "/boot", "/dev", "/etc", "/lib", "/lib32", "/lib64", "/proc", "/run", "/sbin", "/sys", "/usr"}
	case "darwin":
		protected = []string{"/system", "/bin", "/dev", "/private/etc", "/sbin", "/usr"}
		path = strings.ToLower(path)
	default:
		return false
	}
	return slices.ContainsFunc(protected, func(root string) bool {
		return path == root || strings.HasPrefix(path, root+"/")
	})
}

func excludedName(name string) bool {
	if name == "." {
		return false // Stat(".") on an already validated handle.
	}
	if strings.HasPrefix(name, ".") || strings.TrimRight(name, ". ") != name || !filepath.IsLocal(name) || !utf8.ValidString(name) || strings.ContainsFunc(name, unicode.IsControl) {
		return true
	}
	switch strings.ToLower(name) {
	case "database2", "lost+found", "$recycle.bin", "system volume information", "recycler",
		"windows", "program files", "program files (x86)", "programdata":
		return true
	}
	return false
}
