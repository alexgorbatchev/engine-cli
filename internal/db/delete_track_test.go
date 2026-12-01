package db

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func deletionFixture(t *testing.T) *sql.DB {
	t.Helper()
	database, err := Open(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := InitSchema(t.Context(), database); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`INSERT INTO Track(id,path,title) VALUES(1,'song.mp3','Song')`); err != nil {
		t.Fatal(err)
	}
	playlist, err := CreatePlaylist(t.Context(), database, "List", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AddTrackToPlaylist(t.Context(), database, playlist, 1); err != nil {
		t.Fatal(err)
	}
	return database
}

func remaining(t *testing.T, database *sql.DB) (tracks, memberships int) {
	t.Helper()
	if err := database.QueryRow(`SELECT (SELECT COUNT(*) FROM Track),(SELECT COUNT(*) FROM PlaylistEntity)`).Scan(&tracks, &memberships); err != nil {
		t.Fatal(err)
	}
	return tracks, memberships
}

func TestDeleteTrackKeepsTheTrackWhenBeforeCommitFails(t *testing.T) {
	database := deletionFixture(t)
	refused := errors.New("refused")
	if err := DeleteTrack(t.Context(), database, 1, func() error { return refused }); !errors.Is(err, refused) {
		t.Fatalf("error %v", err)
	}
	if tracks, memberships := remaining(t, database); tracks != 1 || memberships != 1 {
		t.Fatalf("tracks %d memberships %d", tracks, memberships)
	}
}

func TestDeleteTrackKeepsMembershipsWhenTheRowCannotBeRemoved(t *testing.T) {
	database := deletionFixture(t)
	if _, err := database.Exec(`CREATE TRIGGER keep BEFORE DELETE ON Track BEGIN SELECT RAISE(ABORT,'kept'); END`); err != nil {
		t.Fatal(err)
	}
	ran := false
	if err := DeleteTrack(t.Context(), database, 1, func() error { ran = true; return nil }); err == nil || ran {
		t.Fatalf("error %v, ran %v", err, ran)
	}
	if tracks, memberships := remaining(t, database); tracks != 1 || memberships != 1 {
		t.Fatalf("tracks %d memberships %d", tracks, memberships)
	}
}

// Once beforeCommit ran, its effect cannot be taken back, so neither a
// cancellation nor another reader may keep the row.
func TestDeleteTrackCommitsAfterBeforeCommit(t *testing.T) {
	database := deletionFixture(t)
	var file string
	if err := database.QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&file); err != nil {
		t.Fatal(err)
	}
	// Fails at once when locked out, unlike Open's connections.
	reader, err := sql.Open("sqlite", "file:"+filepath.ToSlash(file))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	ctx, cancel := context.WithCancel(t.Context())
	err = DeleteTrack(ctx, database, 1, func() error {
		cancel()
		var path string
		if err := reader.QueryRow(`SELECT path FROM Track`).Scan(&path); err == nil {
			t.Error("a reader entered before the commit")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if tracks, memberships := remaining(t, database); tracks != 0 || memberships != 0 {
		t.Fatalf("tracks %d memberships %d", tracks, memberships)
	}
}
