package api

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/playlist"
)

func TestALibraryFolderThatIsALinkStillTakesWritesAndUndo(t *testing.T) {
	_, lib := testAPI(t)
	link := filepath.Join(t.TempDir(), "library")
	if err := os.Symlink(lib, link); err != nil {
		t.Fatal(err)
	}
	s, err := New(Config{LibraryDir: link})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	s.config.CheckSystem = allowDesktopCheck
	created, historyID, err := s.RunOperation(t.Context(), "playlist.create", mustJSON(t, map[string]any{"name": "Linked"}))
	if err != nil || historyID == "" {
		t.Fatalf("create history %q: %v", historyID, err)
	}
	id := strconv.FormatInt(created.(*playlist.CreatedPlaylist).ID, 10)
	_, removal, err := s.RunOperation(t.Context(), "playlist.rm", mustJSON(t, map[string]any{"identifier": id}))
	if err != nil || removal == "" {
		t.Fatalf("remove history %q: %v", removal, err)
	}
	if _, err := history.Undo(t.Context(), link, removal, history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
}
