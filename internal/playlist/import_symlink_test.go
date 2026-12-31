package playlist

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
)

// A collection and its playlist file can spell the same folder differently: one through a symbolic link and the
// other physically. Both directions must find the registered tracks.
func TestImportMatchesPlaylistEntriesAcrossSymlinkSpellings(t *testing.T) {
	root, _ := importFixture(t)
	d, err := db.Open(filepath.Join(root, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ name, library, spelling string }{
		{"entries through the link", root, link},
		{"library through the link", link, root},
	} {
		t.Run(tt.name, func(t *testing.T) {
			source := filepath.Join(t.TempDir(), "set.m3u8")
			content := filepath.Join(tt.spelling, "first.flac") + "\n"
			if err := os.WriteFile(source, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			plan, err := PreviewImport(context.Background(), d, tt.library, ImportOptions{Path: source, Name: tt.name})
			if err != nil {
				t.Fatal(err)
			}
			if !plan.CanApply || plan.UnresolvedCount != 0 || len(plan.TrackIDs) != 1 || plan.TrackIDs[0] != 2 {
				t.Fatalf("unexpected review: %+v", plan.Entries)
			}
		})
	}
}
