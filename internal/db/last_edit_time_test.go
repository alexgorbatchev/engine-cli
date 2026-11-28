package db

import (
	"context"
	"testing"
)

// Writes guard on the stored lastEditTime (WHERE lastEditTime IS ?), so reads
// must return the stored text unchanged. The driver would otherwise parse the
// DATETIME column and format it again, dropping trailing zeros.
func TestTrackReadsKeepTheStoredLastEditTime(t *testing.T) {
	database, _ := createTestDB(t)
	ctx := context.Background()
	const stored = "2026-11-27T10:00:00.120Z"
	res, err := database.ExecContext(ctx, `INSERT INTO Track (path, filename, title, lastEditTime) VALUES ('song.mp3', 'song.mp3', 'Song', ?)`, stored)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	found, err := FindTrack(ctx, database, "song.mp3")
	if err != nil || found == nil {
		t.Fatalf("find: %v %v", found, err)
	}
	byID, err := GetTrackByID(ctx, database, id)
	if err != nil {
		t.Fatal(err)
	}
	all, err := GetAllTracks(ctx, database)
	if err != nil || len(all) != 1 {
		t.Fatalf("all: %v %v", all, err)
	}
	for name, got := range map[string]string{"FindTrack": found.LastEditTime.String, "GetTrackByID": byID.LastEditTime.String, "GetAllTracks": all[0].LastEditTime.String} {
		if got != stored {
			t.Fatalf("%s lastEditTime = %q, want %q", name, got, stored)
		}
	}
	var matched int
	if err := database.QueryRowContext(ctx, "SELECT COUNT(*) FROM Track WHERE id=? AND lastEditTime IS ?", id, found.LastEditTime).Scan(&matched); err != nil || matched != 1 {
		t.Fatalf("optimistic match = %d, %v", matched, err)
	}
}
