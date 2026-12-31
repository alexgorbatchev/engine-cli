package db

import (
	"reflect"
	"testing"
)

// A track's new path may still be held by a track that has not moved yet.
func TestRelocateOverlappingPrefixes(t *testing.T) {
	for _, tt := range []struct{ from, to string }{
		{"Music", "Music/old"},
		{"Music/old", "Music"},
	} {
		t.Run(tt.from+" to "+tt.to, func(t *testing.T) {
			d := relocationDatabase(t)
			// One order of IDs collides in each direction.
			paths := []string{"Music/a.mp3", "Music/old/a.mp3", "Music/old/old/a.mp3"}
			want := []string{"Music/old/a.mp3", "Music/old/old/a.mp3", "Music/old/old/old/a.mp3"}
			if tt.from == "Music/old" {
				paths = []string{"Music/old/old/a.mp3", "Music/old/a.mp3"}
				want = []string{"Music/old/a.mp3", "Music/a.mp3"}
			}
			for _, path := range paths {
				if _, err := d.ExecContext(t.Context(), "INSERT INTO Track(path,filename) VALUES(?,'a.mp3')", path); err != nil {
					t.Fatal(err)
				}
			}
			count, err := RelocateTracks(t.Context(), d, tt.from, tt.to)
			if err != nil || count != len(paths) {
				t.Fatalf("relocation: count=%d err=%v", count, err)
			}
			rows, err := d.QueryContext(t.Context(), "SELECT path FROM Track ORDER BY id")
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var got []string
			for rows.Next() {
				var path string
				if err := rows.Scan(&path); err != nil {
					t.Fatal(err)
				}
				got = append(got, path)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("paths = %v, want %v", got, want)
			}
		})
	}
}

func TestRelocateCollisionChangesNoTrack(t *testing.T) {
	d := relocationDatabase(t)
	if _, err := d.ExecContext(t.Context(), `INSERT INTO Track(path,filename) VALUES
		('/Music/first.mp3','first.mp3'),('/Music/song.mp3','song.mp3'),('/Archive/song.mp3','song.mp3')`); err != nil {
		t.Fatal(err)
	}
	count, err := RelocateTracks(t.Context(), d, "/Music", "/Archive")
	var unchanged int
	if scanErr := d.QueryRowContext(t.Context(), "SELECT count(*) FROM Track WHERE path LIKE '/Music/%'").Scan(&unchanged); scanErr != nil {
		t.Fatal(scanErr)
	}
	if err == nil || count != 0 || unchanged != 2 {
		t.Fatalf("collision: count=%d unchanged=%d err=%v", count, unchanged, err)
	}
}
