package libraryops

import (
	"os"
	"path/filepath"

	"github.com/alexgorbatchev/engine-cli/internal/fileidentity"
)

// mediaEntries gives every spelling of one media file the same path: the one
// seen first. Filesystems that ignore letter case or Unicode composition open a
// file by several names, and moving it takes all of them away. Files are read
// only when two different paths share a file name.
type mediaEntries map[string][]string

func (m mediaEntries) canonical(path string) string {
	key := fileidentity.FoldName(filepath.Base(path))
	var info os.FileInfo
	for _, known := range m[key] {
		if known == path {
			return known
		}
		if info == nil {
			var err error
			if info, err = os.Stat(path); err != nil {
				break
			}
		}
		if other, err := os.Stat(known); err == nil && os.SameFile(info, other) && fileidentity.SameEntry(known, path) {
			return known
		}
	}
	m[key] = append(m[key], path)
	return path
}
