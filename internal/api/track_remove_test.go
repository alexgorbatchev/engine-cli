package api

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
)

func removalResult(t *testing.T, value any) any {
	t.Helper()
	return decodeJSON(t, string(mustJSON(t, value)))
}

func requireAudio(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil || string(data) != want {
		t.Fatalf("audio %s = %q, %v, want %q", path, data, err, want)
	}
}

// removalLibrary adds track 20 beside track 1; both store song.mp3.
func removalLibrary(t *testing.T) (*Server, string, string) {
	t.Helper()
	s, lib := testAPI(t)
	song := filepath.Join(lib, "song.mp3")
	if err := os.WriteFile(song, []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	execAPIFixture(t, lib, `INSERT INTO Track(id,path,title) VALUES(20,'song.mp3','Copy')`)
	return s, lib, song
}

func peerLibrary(t *testing.T, stored string) string {
	t.Helper()
	peer := t.TempDir()
	if err := os.MkdirAll(filepath.Join(peer, "Database2"), 0o755); err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(filepath.Join(peer, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := db.InitSchema(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO Track(id,path,title) VALUES(1,?,'Peer')`, stored); err != nil {
		t.Fatal(err)
	}
	return peer
}

func TestTrackRemovalKeepsAudioARetainedTrackUses(t *testing.T) {
	s, lib, song := removalLibrary(t)
	result, id, err := s.RunOperation(t.Context(), "track.rm", json.RawMessage(`{"tracks":["1"],"delete_file":true}`))
	if err != nil {
		t.Fatal(err)
	}
	requireAudio(t, song, "audio")
	if got, want := removalResult(t, result), decodeJSON(t, `[{"track_id":1,"file":"shared","shared_tracks":[20]}]`); !reflect.DeepEqual(got, want) {
		t.Fatalf("result %v, want %v", got, want)
	}
	entries, err := history.List(lib)
	if err != nil || entries[0].ID != id || len(entries[0].Before.Files) != 0 {
		t.Fatalf("a kept file was preserved: %+v %v", entries, err)
	}
	// The last track using the file deletes it, and one undo restores both.
	result, id, err = s.RunOperation(t.Context(), "track.rm", json.RawMessage(`{"tracks":["20"],"delete_file":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(song); !os.IsNotExist(err) {
		t.Fatalf("unshared audio kept: %v", err)
	}
	if got, want := removalResult(t, result), decodeJSON(t, `[{"track_id":20,"file":"deleted"}]`); !reflect.DeepEqual(got, want) {
		t.Fatalf("result %v, want %v", got, want)
	}
	if _, err := history.Undo(t.Context(), lib, id, history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	requireAudio(t, song, "audio")
}

func TestTrackRemovalDeletesAFileOnceForTheWholeRequest(t *testing.T) {
	s, lib, song := removalLibrary(t)
	result, id, err := s.RunOperation(t.Context(), "track.rm", json.RawMessage(`{"tracks":["1","20"],"delete_file":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := removalResult(t, result), decodeJSON(t, `[{"track_id":1,"file":"deleted"},{"track_id":20,"file":"deleted"}]`); !reflect.DeepEqual(got, want) {
		t.Fatalf("result %v, want %v", got, want)
	}
	if _, err := os.Stat(song); !os.IsNotExist(err) {
		t.Fatalf("audio kept: %v", err)
	}
	if _, err := history.Undo(t.Context(), lib, id, history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	requireAudio(t, song, "audio")
}

func TestTrackRemovalKeepsAudioOfATrackThatFailsLaterInTheRequest(t *testing.T) {
	s, lib, song := removalLibrary(t)
	execAPIFixture(t, lib, `CREATE TRIGGER keep_copy BEFORE DELETE ON Track WHEN OLD.id=20 BEGIN SELECT RAISE(ABORT,'kept'); END`)
	result, _, err := s.RunOperation(t.Context(), "track.rm", json.RawMessage(`{"tracks":["1","20"],"delete_file":true}`))
	if err == nil || !strings.Contains(err.Error(), "kept") {
		t.Fatalf("removal of the protected track: %v", err)
	}
	requireAudio(t, song, "audio")
	if got, want := removalResult(t, result), decodeJSON(t, `[{"track_id":1,"file":"shared","shared_tracks":[20]}]`); !reflect.DeepEqual(got, want) {
		t.Fatalf("result %v, want %v", got, want)
	}
}

func TestTrackRemovalKeepsAudioAnotherKnownLibraryUses(t *testing.T) {
	s, _, song := removalLibrary(t)
	peer := peerLibrary(t, song)
	if err := s.state.Remember(t.Context(), peer); err != nil {
		t.Fatal(err)
	}
	result, _, err := s.RunOperation(t.Context(), "track.rm", json.RawMessage(`{"tracks":["1","20"],"delete_file":true}`))
	if err != nil {
		t.Fatal(err)
	}
	requireAudio(t, song, "audio")
	shared := map[string]any{"file": "shared", "shared_with": []string{peer}}
	want := []map[string]any{{"track_id": 1}, {"track_id": 20}}
	for _, item := range want {
		for key, value := range shared {
			item[key] = value
		}
	}
	if got := removalResult(t, result); !reflect.DeepEqual(got, removalResult(t, want)) {
		t.Fatalf("result %v, want %v", got, want)
	}
}

func TestTrackRemovalKeepsAudioWhenAKnownLibraryCannotBeRead(t *testing.T) {
	s, _, song := removalLibrary(t)
	offline := filepath.Join(t.TempDir(), "offline")
	if err := s.state.Remember(t.Context(), offline); err != nil {
		t.Fatal(err)
	}
	result, _, err := s.RunOperation(t.Context(), "track.rm", json.RawMessage(`{"tracks":["1","20"],"delete_file":true}`))
	if err != nil {
		t.Fatal(err)
	}
	requireAudio(t, song, "audio")
	want := []map[string]any{{"track_id": 1, "file": "unverified", "unavailable": []string{offline}}, {"track_id": 20, "file": "unverified", "unavailable": []string{offline}}}
	if got := removalResult(t, result); !reflect.DeepEqual(got, removalResult(t, want)) {
		t.Fatalf("result %v, want %v", got, want)
	}
}

func TestTrackRemovalFailsWhenKnownLibrariesCannotBeListed(t *testing.T) {
	s, _, song := removalLibrary(t)
	if err := s.state.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RunOperation(context.Background(), "track.rm", json.RawMessage(`{"tracks":["1","20"],"delete_file":true}`)); err == nil {
		t.Fatal("deleted audio without checking known libraries")
	}
	requireAudio(t, song, "audio")
}

func TestTrackRemoveUndoRestoresDependentRows(t *testing.T) {
	s, lib := testAPI(t)
	execAPIFixture(t, lib, `CREATE TABLE PerformanceData(trackId INTEGER PRIMARY KEY,quickCues BLOB); CREATE TABLE IF NOT EXISTS PreparelistEntity(id INTEGER PRIMARY KEY,trackId INTEGER,trackNumber INTEGER); INSERT INTO PerformanceData(trackId,quickCues) VALUES(1,X'0102'); INSERT INTO PreparelistEntity(trackId,trackNumber) VALUES(1,0)`)
	rows := func() (performance, prepared int) {
		d, err := db.Open(filepath.Join(lib, "Database2", "m.db"), true)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		if err := d.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM PerformanceData WHERE trackId=1 AND quickCues=X'0102'),(SELECT count(*) FROM PreparelistEntity WHERE trackId=1)`).Scan(&performance, &prepared); err != nil {
			t.Fatal(err)
		}
		return performance, prepared
	}
	removed := runAPIJob(t, s, "track.rm", `{"tracks":["1"]}`)
	if performance, prepared := rows(); performance != 0 || prepared != 0 {
		t.Fatalf("removal left performance=%d prepared=%d", performance, prepared)
	}
	runAPIJob(t, s, "library.undo", `{"id":"`+removed["history_id"].(string)+`"}`)
	if performance, prepared := rows(); performance != 1 || prepared != 1 {
		t.Fatalf("undo restored performance=%d prepared=%d", performance, prepared)
	}
}
