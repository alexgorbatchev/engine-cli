package intake

import (
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/companion"
	"github.com/alexgorbatchev/engine-cli/internal/db"
)

func TestOpenPreservesLegacyImportReceiptsAndAllowsSharedHistory(t *testing.T) {
	ctx := t.Context()
	library := t.TempDir()
	s, err := Open(ctx, library)
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.Enqueue(ctx, sourceFixture(t, "first.wav"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Enqueue(ctx, sourceFixture(t, "second.wav"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.database.ExecContext(ctx, `DROP TABLE ImportIntent;
CREATE TABLE ImportIntent (
 item_id INTEGER PRIMARY KEY REFERENCES Item(id),
 history_id TEXT NOT NULL UNIQUE,
 plan_token TEXT NOT NULL,
 to_playlist TEXT NOT NULL,
 track_id INTEGER CHECK(track_id>0)
) STRICT;
UPDATE Item SET status='imported',history_id='history' WHERE id=?;
INSERT INTO ImportIntent VALUES (?,'history','review','12',42);
PRAGMA user_version=1;`, first.ID, first.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(library, ".engine-cli", companion.IntakeName)
	if err := ValidateDatabase(ctx, path); err != nil {
		t.Fatalf("legacy backup is no longer recognized: %v", err)
	}
	read, err := db.Open(path, true)
	if err != nil {
		t.Fatal(err)
	}
	var version int
	versionErr := read.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version)
	closeErr := read.Close()
	if version != 1 || versionErr != nil || closeErr != nil {
		t.Fatalf("validation changed legacy backup: version=%d, read=%v, close=%v", version, versionErr, closeErr)
	}
	opened, err := Open(ctx, library)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	var history, token, playlist string
	var trackID int64
	err = opened.database.QueryRowContext(ctx, "SELECT history_id,plan_token,to_playlist,track_id FROM ImportIntent WHERE item_id=?", first.ID).Scan(&history, &token, &playlist, &trackID)
	if err != nil || history != "history" || token != "review" || playlist != "12" || trackID != 42 {
		t.Fatalf("legacy receipt changed: %q %q %q %d, %v", history, token, playlist, trackID, err)
	}
	if _, err := opened.database.ExecContext(ctx, `UPDATE Item SET status='imported',history_id='history' WHERE id=?;
INSERT INTO ImportIntent VALUES (?,'history','review','12',43);`, second.ID, second.ID); err != nil {
		t.Fatalf("migrated queue refused shared History: %v", err)
	}
	if err := ValidateDatabase(ctx, path); err != nil {
		t.Fatalf("migrated receipts disagree: %v", err)
	}
}
