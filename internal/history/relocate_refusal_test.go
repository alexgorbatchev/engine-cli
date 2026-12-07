package history

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
)

func TestLibraryMoveKeepsSourceIfCopiedImageChanges(t *testing.T) {
	for _, tc := range []struct {
		name string
		want string
	}{
		{"changed database", "library database changed while moving"},
		{"invalid database", "file is not a database"},
		{"changed audio", "library file changed while moving"},
		{"changed link", "library link changed while moving"},
		{"missing link", "no such file"},
		{"canceled", "context canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			from, live, file := fixture(t)
			to := t.TempDir()
			lock := filepath.Join(from, ".engine-cli", "history", "lock.db")
			if tc.name == "changed link" || tc.name == "missing link" {
				if err := os.Symlink(filepath.Base(file), filepath.Join(from, "alias.mp3")); err != nil {
					t.Skipf("native symlink unavailable: %v", err)
				}
			}
			if err := copyLibraryTree(ctx, from, to, lock); err != nil {
				t.Fatal(err)
			}
			copiedDB := filepath.Join(to, "Database2", "m.db")
			copiedLink := filepath.Join(to, "alias.mp3")
			switch tc.name {
			case "changed database":
				copy, err := db.Open(copiedDB)
				if err != nil {
					t.Fatal(err)
				}
				_, err = copy.ExecContext(ctx, "UPDATE Track SET title='Changed'")
				if err := errors.Join(err, copy.Close()); err != nil {
					t.Fatal(err)
				}
			case "invalid database":
				if err := os.WriteFile(copiedDB, []byte("broken SQLite image"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "changed audio":
				if err := os.WriteFile(filepath.Join(to, filepath.Base(file)), []byte("changed audio"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "changed link", "missing link":
				if err := os.Remove(copiedLink); err != nil {
					t.Fatal(err)
				}
				if tc.name == "changed link" {
					if err := os.Symlink("other.mp3", copiedLink); err != nil {
						t.Fatal(err)
					}
				}
			case "canceled":
				cancel()
			}
			err := removeCopiedTree(ctx, from, to, lock, "active-record.json")
			if tc.name == "missing link" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("source removal with missing copied link: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("source removal after %s: %v", tc.name, err)
			}
			assertAudioBytes(t, file, "original audio")
			if title := queryText(t, live, "SELECT title FROM Track"); title != "Original" {
				t.Fatalf("source title = %q", title)
			}
			if tc.name == "changed link" || tc.name == "missing link" {
				if target, err := os.Readlink(filepath.Join(from, "alias.mp3")); err != nil || target != filepath.Base(file) {
					t.Fatalf("source link = %q, %v", target, err)
				}
			}
		})
	}
}
