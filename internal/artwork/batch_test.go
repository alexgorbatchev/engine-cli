package artwork

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
)

func TestCommitBatchRestoresCacheWhenCommitFails(t *testing.T) {
	for _, initial := range []string{"missing", "existing", "directory"} {
		t.Run(initial, func(t *testing.T) {
			ctx := t.Context()
			lib := t.TempDir()
			database, err := db.Open(filepath.Join(lib, "m.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer database.Close()
			database.SetMaxOpenConns(1)
			if err := db.InitSchema(ctx, database); err != nil {
				t.Fatal(err)
			}
			// Let the link succeed and fail only when the cache has been published.
			if _, err := database.Exec("PRAGMA foreign_keys = ON; CREATE TABLE Links (art INTEGER REFERENCES AlbumArt(id) DEFERRABLE INITIALLY DEFERRED)"); err != nil {
				t.Fatal(err)
			}
			p := &Prepared{Hash: "00112233445566778899aabbccddeeff00112233", Image: preparedImage(t, 8), Thumbnail: preparedImage(t, 2)}
			path, err := p.cachePath(lib)
			if err != nil {
				t.Fatal(err)
			}
			old := preparedImage(t, 4)
			if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			switch initial {
			case "existing":
				if err := os.WriteFile(path, old, 0644); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			tx, err := database.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			err = p.CommitBatch(ctx, tx, lib, func(id int64) error {
				_, err := tx.Exec("INSERT INTO Links VALUES (?)", id+1)
				if err != nil {
					t.Fatalf("constraint was not deferred: %v", err)
				}
				return nil
			})
			if initial == "directory" {
				if err == nil || !strings.Contains(err.Error(), "not a regular file") {
					t.Fatalf("unexpected destination error: %v", err)
				}
				if info, err := os.Stat(path); err != nil || !info.IsDir() {
					t.Fatalf("replaced cache directory: %v, %v", info, err)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), "FOREIGN KEY") {
					t.Fatalf("expected deferred constraint failure, got %v", err)
				}
				data, err := os.ReadFile(path)
				if initial == "missing" && !os.IsNotExist(err) {
					t.Fatalf("new cache entry survived failed commit: %v", err)
				}
				if initial == "existing" && (err != nil || !bytes.Equal(data, old)) {
					t.Fatalf("old cache entry was not restored: %v", err)
				}
			}
			if files, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".cover-*")); err != nil || len(files) != 0 {
				t.Fatalf("leftover cache files: %v, %v", files, err)
			}
		})
	}
}

func TestPrepareFileCoverRejectsUnusableOriginal(t *testing.T) {
	data := makeJPEG(t, 16, 8)
	if _, _, err := PrepareFileCover(t.Context(), data, "stretch", nil); err == nil {
		t.Fatal("accepted an unknown cover shape")
	}
	cover, thumb := preparedImage(t, 1400), preparedImage(t, 256)
	failure := errors.New("encoder unavailable")
	for _, test := range []struct {
		name  string
		image []byte
		err   error
	}{
		{"encoder failure", nil, failure},
		{"oversize", makeJPEG(t, 1401, 700), nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			prepared, embedded, err := PrepareFileCover(t.Context(), data, Keep, func(context.Context, string, ...string) ([]byte, error) {
				calls++
				switch calls {
				case 1:
					return cover, nil
				case 2:
					return thumb, nil
				default:
					return test.image, test.err
				}
			})
			if calls != 3 || err == nil || prepared != nil || embedded != nil || (test.err != nil && !errors.Is(err, test.err)) {
				t.Fatalf("expected no partial cover, got %d calls, %v", calls, err)
			}
		})
	}
}
