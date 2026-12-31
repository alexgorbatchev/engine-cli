package db

import (
	"path/filepath"
	"testing"
)

// The native schema cascades a track's rows, but foreign keys are off here.
func TestDeleteTrackRemovesDependentRows(t *testing.T) {
	root := t.TempDir()
	if _, err := CreateLibrary(t.Context(), root); err != nil {
		t.Fatal(err)
	}
	d, err := Open(filepath.Join(root, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, statement := range []string{
		"INSERT INTO Track(path) VALUES('Music/one.flac'),('Music/two.flac')",
		"INSERT INTO PreparelistEntity(trackId,trackNumber) VALUES(1,0),(2,1)",
	} {
		if _, err := d.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := DeleteTrack(t.Context(), d, 1); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"PerformanceData", "PreparelistEntity"} {
		var removed, kept int
		if err := d.QueryRowContext(t.Context(), "SELECT count(*) FILTER(WHERE trackId=1),count(*) FILTER(WHERE trackId=2) FROM "+table).Scan(&removed, &kept); err != nil {
			t.Fatal(err)
		}
		if removed != 0 || kept != 1 {
			t.Errorf("%s: %d rows of the removed track, %d of the other", table, removed, kept)
		}
	}
}
