package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	u "github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

// coverageLibrary extends the API fixture with audio files on disk, a track whose
// file lives outside the library, a nested playlist folder and an unused,
// non-square stored cover.
func coverageLibrary(t *testing.T) (*Server, string, string) {
	t.Helper()
	s, lib := testAPI(t)
	external := t.TempDir()
	for _, path := range []string{filepath.Join(lib, "song.mp3"), filepath.Join(external, "outside.mp3"), filepath.Join(external, "song.mp3")} {
		if err := os.WriteFile(path, []byte("audio "+filepath.Base(path)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	d, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Exec(`UPDATE Track SET genre='House' WHERE id=1;
		INSERT INTO Track(id,title,artist,genre,path) VALUES(2,'second','Artist','house',?);
		INSERT INTO Playlist(id,title,parentListId) VALUES(60,'Folder',0),(61,'Child',60)`, filepath.Join(external, "outside.mp3")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.InsertOrUpdateAlbumArt(t.Context(), d, "unused99", testJPEGBytes(t, 100, 50)); err != nil {
		t.Fatal(err)
	}
	return s, lib, external
}

// resultCoverage reads undo_coverage from a job result as clients receive it.
func resultCoverage(t *testing.T, result any) u.Coverage {
	t.Helper()
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var fields struct {
		UndoCoverage *u.Coverage `json:"undo_coverage"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("result %s: %v", raw, err)
	}
	if fields.UndoCoverage == nil {
		t.Fatalf("result has no undo_coverage: %s", raw)
	}
	return *fields.UndoCoverage
}

// assertUndoCoverage checks a reviewed write's undo_coverage where its own flow test
// already builds the plan.
func assertUndoCoverage(t *testing.T, result any, want u.Coverage) {
	t.Helper()
	if got := resultCoverage(t, result); !reflect.DeepEqual(got, want) {
		t.Fatalf("undo_coverage = %+v, want %+v", got, want)
	}
}

func TestReviewedWritesReportUndoCoverage(t *testing.T) {
	tests := []struct {
		name      string
		operation string
		params    func(lib, external string) map[string]any
		want      u.Coverage
	}{
		{
			name: "batch update restores values", operation: "track.batch.update",
			params: func(string, string) map[string]any {
				return map[string]any{"identifiers": []string{"1", "2"}, "genre": "Techno", "dry_run": true}
			},
			want: u.Of(u.RestoresValues(2, u.UnitTrack)),
		},
		{
			name: "find and replace restores values", operation: "track.batch.find-replace",
			params: func(string, string) map[string]any {
				return map[string]any{"identifiers": []string{"1", "2"}, "fields": []string{"title"}, "find": "Curated", "replacement": "Fine", "dry_run": true}
			},
			want: u.Of(u.RestoresValues(1, u.UnitTrack)),
		},
		{
			name: "capitalization restores values", operation: "track.batch.capitalize",
			params: func(string, string) map[string]any {
				return map[string]any{"identifiers": []string{"1", "2"}, "fields": []string{"title"}, "recipe": "upper", "dry_run": true}
			},
			want: u.Of(u.RestoresValues(2, u.UnitTrack)),
		},
		{
			name: "genre merge restores values", operation: "track.genre.merge",
			params: func(string, string) map[string]any {
				return map[string]any{"values": []string{"house"}, "canonical": "House", "dry_run": true}
			},
			want: u.Of(u.RestoresValues(1, u.UnitTrack)),
		},
		{
			name: "relocation restores stored paths only", operation: "track.relocate",
			params: func(_, external string) map[string]any {
				return map[string]any{"from": "song.mp3", "to": filepath.Join(external, "song.mp3"), "dry_run": true}
			},
			want: u.Of(u.RestoresValues(1, u.UnitPath)),
		},
		{
			name: "track move moves the file back", operation: "track.move",
			params: func(string, string) map[string]any {
				return map[string]any{"identifier": "1", "destination": "Sorted/", "dry_run": true}
			},
			want: u.Of(u.MovesFilesBack(1), u.RestoresValues(1, u.UnitPath)),
		},
		{
			name: "removal deleting files restores them", operation: "track.rm",
			params: func(string, string) map[string]any {
				return map[string]any{"tracks": []string{"1"}, "delete_file": true, "dry_run": true}
			},
			want: u.Of(u.RestoresRemoved(1, u.UnitTrack), u.RestoresDeletedFiles(1)),
		},
		{
			name: "playlist removal counts descendants", operation: "playlist.rm",
			params: func(string, string) map[string]any {
				return map[string]any{"identifiers": []string{"60"}, "force": true, "dry_run": true}
			},
			want: u.Of(u.RestoresRemoved(2, u.UnitPlaylist)),
		},
		{
			name: "normalize restores stored covers", operation: "track.artwork.normalize",
			params: func(string, string) map[string]any { return map[string]any{"dry_run": true} },
			want:   u.Of(u.RestoresValues(1, u.UnitCover)),
		},
		{
			name: "prune restores removed images", operation: "library.prune",
			params: func(string, string) map[string]any { return map[string]any{"dry_run": true} },
			want:   u.Of(u.RestoresRemoved(1, u.UnitImage)),
		},
		{
			name: "gather by copy deletes the copies", operation: "library.media.aggregate",
			params: func(lib, _ string) map[string]any {
				return map[string]any{"path": lib, "mode": "copy", "shared_mode": "copy", "dry_run": true}
			},
			want: u.Of(u.DeletesCreatedFiles(1), u.RestoresValues(1, u.UnitPath)),
		},
		{
			name: "gather by move moves the files back", operation: "library.media.aggregate",
			params: func(lib, _ string) map[string]any {
				return map[string]any{"path": lib, "mode": "move", "shared_mode": "move", "dry_run": true}
			},
			want: u.Of(u.MovesFilesBack(1), u.RestoresValues(1, u.UnitPath)),
		},
		{
			name: "library move moves the library back", operation: "library.move",
			params: func(lib, _ string) map[string]any {
				return map[string]any{"path": lib, "destination": filepath.Join(filepath.Dir(lib), "moved-library"), "dry_run": true}
			},
			want: u.Of(u.Effect{Kind: u.KindMovesFilesBack, Count: 1, Unit: u.UnitLibrary}, u.RestoresValues(1, u.UnitPath)),
		},
		{
			name: "library deletion with media restores the files", operation: "library.delete",
			params: func(lib, _ string) map[string]any {
				return map[string]any{"path": lib, "delete_media": true, "dry_run": true}
			},
			want: u.Of(u.RestoresRemoved(1, u.UnitLibrary), u.RestoresDeletedFiles(2)),
		},
		{
			name: "playlist import removes the new playlist", operation: "playlist.import",
			params: func(lib, _ string) map[string]any {
				list := filepath.Join(lib, "list.m3u8")
				if err := os.WriteFile(list, []byte("song.mp3\n"), 0o644); err != nil {
					panic(err)
				}
				return map[string]any{"path": list, "name": "Imported", "dry_run": true}
			},
			want: u.Of(u.RemovesAdded(1, u.UnitPlaylist)),
		},
		{
			name: "playlist export records nothing", operation: "playlist.export",
			params: func(_, external string) map[string]any {
				return map[string]any{"identifier": "1", "path": filepath.Join(external, "out.m3u8"), "dry_run": true}
			},
			want: u.None(),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, lib, external := coverageLibrary(t)
			job := runAPIJob(t, s, tt.operation, string(mustJSON(t, tt.params(lib, external))))
			if got := resultCoverage(t, job["result"]); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("undo_coverage = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestUndoDoesWhatCoverageStates applies a reviewed write, undoes it, and checks that
// each stated file effect is what happened.
func TestUndoDoesWhatCoverageStates(t *testing.T) {
	tests := []struct {
		name      string
		operation string
		params    func(lib, external string) map[string]any
		applied   func(t *testing.T, lib, external string)
		undone    func(t *testing.T, lib, external string)
	}{
		{
			name: "gather copy deletes the copy and restores the stored path", operation: "library.media.aggregate",
			params: func(lib, _ string) map[string]any {
				return map[string]any{"path": lib, "mode": "copy", "shared_mode": "copy"}
			},
			applied: func(t *testing.T, lib, external string) {
				if copies := mediaCopies(t, lib); len(copies) != 1 || storedPath(t, lib, 2) == filepath.Join(external, "outside.mp3") {
					t.Fatalf("copies %v stored path %q", copies, storedPath(t, lib, 2))
				}
			},
			undone: func(t *testing.T, lib, external string) {
				if copies := mediaCopies(t, lib); len(copies) != 0 || storedPath(t, lib, 2) != filepath.Join(external, "outside.mp3") {
					t.Fatalf("copies %v stored path %q", copies, storedPath(t, lib, 2))
				}
				if _, err := os.Stat(filepath.Join(external, "outside.mp3")); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "track move moves the file back", operation: "track.move",
			params: func(string, string) map[string]any {
				return map[string]any{"identifier": "1", "destination": "Sorted/"}
			},
			applied: func(t *testing.T, lib, _ string) {
				if _, err := os.Stat(filepath.Join(lib, "Sorted", "song.mp3")); err != nil || storedPath(t, lib, 1) != "Sorted/song.mp3" {
					t.Fatalf("moved file %v stored path %q", err, storedPath(t, lib, 1))
				}
			},
			undone: func(t *testing.T, lib, _ string) {
				if _, err := os.Stat(filepath.Join(lib, "song.mp3")); err != nil || storedPath(t, lib, 1) != "song.mp3" {
					t.Fatalf("restored file %v stored path %q", err, storedPath(t, lib, 1))
				}
			},
		},
		{
			name: "removal with files restores the track and its file", operation: "track.rm",
			params: func(string, string) map[string]any {
				return map[string]any{"tracks": []string{"1"}, "delete_file": true}
			},
			applied: func(t *testing.T, lib, _ string) {
				if _, err := os.Stat(filepath.Join(lib, "song.mp3")); !os.IsNotExist(err) || trackCount(t, lib, 1) != 0 {
					t.Fatalf("file %v tracks %d", err, trackCount(t, lib, 1))
				}
			},
			undone: func(t *testing.T, lib, _ string) {
				if data, err := os.ReadFile(filepath.Join(lib, "song.mp3")); err != nil || string(data) != "audio song.mp3" || trackCount(t, lib, 1) != 1 {
					t.Fatalf("file %q %v tracks %d", data, err, trackCount(t, lib, 1))
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, lib, external := coverageLibrary(t)
			params := tt.params(lib, external)
			params["dry_run"] = true
			review := runAPIJob(t, s, tt.operation, string(mustJSON(t, params)))["result"].(map[string]any)
			delete(params, "dry_run")
			params["plan_token"] = review["plan_token"]
			applied := runAPIJob(t, s, tt.operation, string(mustJSON(t, params)))
			historyID, _ := applied["history_id"].(string)
			if historyID == "" {
				t.Fatalf("no history: %+v", applied)
			}
			tt.applied(t, lib, external)
			runAPIJob(t, s, "library.undo", string(mustJSON(t, undoParams{ID: historyID})))
			tt.undone(t, lib, external)
		})
	}
}

func mediaCopies(t *testing.T, lib string) []string {
	t.Helper()
	copies, err := filepath.Glob(filepath.Join(lib, "Media", "*", "*"))
	if err != nil {
		t.Fatal(err)
	}
	return copies
}

func storedPath(t *testing.T, lib string, id int64) string {
	t.Helper()
	d, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var path string
	if err := d.QueryRow("SELECT path FROM Track WHERE id=?", id).Scan(&path); err != nil {
		t.Fatal(err)
	}
	return path
}

func trackCount(t *testing.T, lib string, id int64) int {
	t.Helper()
	d, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var count int
	if err := d.QueryRow("SELECT count(*) FROM Track WHERE id=?", id).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}
