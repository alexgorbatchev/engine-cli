package history

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestUndoScopeDistinguishesFilesFromCollection(t *testing.T) {
	lib := t.TempDir()
	loose := filepath.Join(lib, "loose.mp3")
	if err := os.WriteFile(loose, []byte("before"), 0o644); err != nil {
		t.Fatal(err)
	}
	entry, err := Run(t.Context(), lib, "track.tags.edit", ScopeFiles, []string{loose}, func(ctx context.Context) error {
		return os.WriteFile(loose, []byte("after"), 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	scope, err := UndoScope(lib, []string{entry.ID})
	if err != nil {
		t.Fatalf("UndoScope failed: %v", err)
	}
	if scope != ScopeFiles {
		t.Fatalf("expected ScopeFiles, got %q", scope)
	}
	if got := targetsScope(nil); got != ScopeCollection {
		t.Fatalf("expected empty targets to default to ScopeCollection, got %q", got)
	}
	if _, err := UndoScope(lib, []string{"missing-id"}); err == nil {
		t.Fatalf("expected error for unknown history id")
	}
}
