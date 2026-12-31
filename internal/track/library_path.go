package track

import (
	"os"
	"path/filepath"
)

// libraryRelative returns path relative to the library when it is inside it. Spelling alone does not decide that:
// either side may reach the folder through a symbolic link, and the process's working directory may be relative.
func libraryRelative(lib, path string) (string, bool) {
	lib, libErr := filepath.Abs(lib)
	path, pathErr := filepath.Abs(path)
	if libErr != nil || pathErr != nil {
		return "", false
	}
	if rel, err := filepath.Rel(lib, path); err == nil && filepath.IsLocal(rel) {
		return rel, true
	}
	library, err := os.Stat(lib)
	if err != nil {
		return "", false
	}
	// Walk the path's own folders rather than resolving it, so a linked folder inside the library keeps its name.
	for dir := filepath.Dir(path); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if info, err := os.Stat(dir); err == nil && os.SameFile(info, library) {
			rel, err := filepath.Rel(dir, path)
			return rel, err == nil
		}
	}
	return "", false
}
