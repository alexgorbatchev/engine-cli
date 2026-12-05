package db

import (
	"context"
	"database/sql"
	"testing"
)

// Writes guard on the stored lastEditTime (WHERE lastEditTime IS ?), so reads
// must return the stored text unchanged. The driver would otherwise parse the
// DATETIME column and format it again, dropping trailing zeros.
func TestTrackReadsKeepTheStoredDates(t *testing.T) {
	d := nativeMembershipDB(t)
	ctx := context.Background()
	const stored = "2026-11-27T10:00:00.120Z"
	statements := []string{
		`INSERT INTO Playlist(id,title,parentListId) VALUES(1,'Set',0)`,
		`INSERT INTO Track(id,originTrackId,originDatabaseUuid,path,filename,title,lastEditTime,dateAdded) VALUES(1,101,'source','song.mp3','song.mp3','Song','` + stored + `',1793343600),(2,102,'source','never.mp3','never.mp3','Never edited',NULL,NULL)`,
		`INSERT INTO PlaylistEntity(id,listId,trackId,databaseUuid,nextEntityId) VALUES(10,1,101,'source',20),(20,1,102,'source',0)`,
	}
	for _, statement := range statements {
		if _, err := d.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	want := map[int64]sql.NullString{1: {String: stored, Valid: true}, 2: {}}
	added := map[int64]sql.NullInt64{1: {Int64: 1793343600, Valid: true}, 2: {}}
	reads := map[string][]*Track{}
	for _, path := range []string{"song.mp3", "never.mp3"} {
		found, err := FindTrack(ctx, d, path)
		if err != nil || found == nil {
			t.Fatalf("FindTrack(%s): %v %v", path, found, err)
		}
		reads["FindTrack"] = append(reads["FindTrack"], found)
	}
	for id := range want {
		byID, err := GetTrackByID(ctx, d, id)
		if err != nil {
			t.Fatal(err)
		}
		reads["GetTrackByID"] = append(reads["GetTrackByID"], byID)
	}
	all, err := GetAllTracks(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	for i := range all {
		reads["GetAllTracks"] = append(reads["GetAllTracks"], &all[i])
	}
	members, err := GetPlaylistTracks(ctx, d, 1)
	if err != nil {
		t.Fatal(err)
	}
	for i := range members {
		reads["GetPlaylistTracks"] = append(reads["GetPlaylistTracks"], &members[i])
	}
	for name, tracks := range reads {
		if len(tracks) != len(want) {
			t.Fatalf("%s read %d tracks, want %d", name, len(tracks), len(want))
		}
		for _, track := range tracks {
			if track.DateAdded != added[track.ID] {
				t.Fatalf("%s track %d dateAdded = %+v, want %+v", name, track.ID, track.DateAdded, added[track.ID])
			}
			if track.LastEditTime != want[track.ID] {
				t.Fatalf("%s track %d lastEditTime = %+v, want %+v", name, track.ID, track.LastEditTime, want[track.ID])
			}
		}
	}
	// The value a read returns matches the stored row in an optimistic write guard.
	found, _ := FindTrack(ctx, d, "song.mp3")
	var matched int
	if err := d.QueryRowContext(ctx, "SELECT COUNT(*) FROM Track WHERE id=1 AND lastEditTime IS ?", found.LastEditTime).Scan(&matched); err != nil || matched != 1 {
		t.Fatalf("optimistic match = %d, %v", matched, err)
	}
}
