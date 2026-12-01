package artwork

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
)

func TestNormalizeReadsAbsoluteStoredPath(t *testing.T) {
	library := t.TempDir()
	external := filepath.Join(t.TempDir(), "external.m4a")
	if err := os.WriteFile(external, []byte("audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(filepath.Join(library, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := db.InitSchema(t.Context(), database); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`INSERT INTO Track(id,path) VALUES(1,?)`, external); err != nil {
		t.Fatal(err)
	}
	var probed []string
	runner := func(_ context.Context, _ string, args ...string) ([]byte, error) {
		probed = append(probed, args[len(args)-1])
		return nil, nil
	}
	report, err := NormalizeArtwork(t.Context(), database, library, "", runner)
	if err != nil {
		t.Fatal(err)
	}
	if report.ErrorCount != 0 || report.NoArtCount != 1 || !slices.Contains(probed, external) {
		t.Fatalf("report=%+v probed=%v", report, probed)
	}
}
