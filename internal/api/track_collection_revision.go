package api

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
)

// trackCollectionRevision makes it cheap for active track lists to detect writes
// by this server, another process, or Desktop. SQLite commits update the main
// database or its WAL, including commits from a connection we did not open.
func (s *Server) trackCollectionRevision(w http.ResponseWriter, _ *http.Request) {
	path := filepath.Join(s.config.LibraryDir, "Database2", "m.db")
	version := sha256.New()
	for _, suffix := range []string{"", "-wal"} {
		info, err := os.Stat(path + suffix)
		if errors.Is(err, os.ErrNotExist) {
			if suffix == "-wal" {
				continue
			}
			writeError(w, http.StatusNotFound, "library_not_found", "The library database is unavailable.")
			return
		}
		if err != nil || !info.Mode().IsRegular() {
			writeError(w, http.StatusServiceUnavailable, "library_unavailable", "The library database revision could not be read.")
			return
		}
		fmt.Fprintf(version, "%s:%d:%d\n", suffix, info.ModTime().UnixNano(), info.Size())
	}
	writeJSON(w, http.StatusOK, map[string]string{"revision": hex.EncodeToString(version.Sum(nil))})
}
