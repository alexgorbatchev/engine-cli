package api

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/libraryops"
)

// A server started on a library through a symbolic link must keep one spelling of its path, including across a
// deletion and its Undo, while the library is absent from disk.
func TestLibraryOpenedThroughSymlinkStaysListedOnce(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	lib := filepath.Join(parent, "real")
	if err := os.Mkdir(lib, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(parent, "link")
	if _, err := db.CreateLibrary(t.Context(), lib); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(lib, link); err != nil {
		t.Fatal(err)
	}
	s, err := New(Config{LibraryDir: link, StatePath: filepath.Join(t.TempDir(), "state.db"), CheckSystem: desktopClosed})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	opts := libraryops.Options{Path: lib, DryRun: true}
	raw, _ := json.Marshal(opts)
	result, _, err := s.RunOperation(ctx, "library.delete", raw)
	if err != nil {
		t.Fatal(err)
	}
	opts.DryRun, opts.PlanToken, opts.ConfirmPath = false, result.(*libraryops.Plan).PlanToken, lib
	raw, _ = json.Marshal(opts)
	_, id, err := s.RunOperation(ctx, "library.delete", raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RunOperation(ctx, "library.undo", []byte(fmt.Sprintf(`{"id":%q}`, id))); err != nil {
		t.Fatal(err)
	}
	entries, err := s.state.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Path != lib || entries[0].Retired {
		t.Fatalf("library listed as %+v, want only %s", entries, lib)
	}
}
