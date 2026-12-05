package api

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/playlist"
	"github.com/nateranda/djtools/engine"
)

func TestPlaylistAnalysisStatusReadsSavedValuesInMemberOrder(t *testing.T) {
	s, d, root, _ := reorderAPIFixture(t)
	grid, err := engine.NewBeatData(44100, 44100*60, []engine.BeatAnchor{
		{Sample: 0, Beat: 0, BeatsUntilNext: 100}, {Sample: 2_205_000, Beat: 100},
	})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := engine.EncodeBeatData(grid)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []struct {
		sql  string
		args []any
	}{
		{"UPDATE Track SET bpm=120, bpmAnalyzed=120, key=0 WHERE id=1", nil},
		{"UPDATE Track SET bpm=120, bpmAnalyzed=0, key=-1, isBeatGridLocked=1 WHERE id=2", nil},
		{"INSERT OR REPLACE INTO PerformanceData(trackId, beatData) VALUES(1, ?), (2, X'0102')", []any{encoded}},
		{"INSERT INTO Track(id,path,title,bpmAnalyzed,key) VALUES(4,'outside.wav','Outside',120,4)", nil},
	} {
		if _, err := d.ExecContext(t.Context(), query.sql, query.args...); err != nil {
			t.Fatal(err)
		}
	}

	const op = "playlist.analysis.status"
	const args = `{"playlist_id":1}`
	assertStatus := func(want []playlist.TrackAnalysisStatus) {
		t.Helper()
		job := runAPIJob(t, s, op, args)
		var got []playlist.TrackAnalysisStatus
		if err := json.Unmarshal(mustJSON(t, job["result"]), &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) || job["history_id"] != nil {
			t.Fatalf("status=%+v history=%v, want %+v", got, job["history_id"], want)
		}
	}
	assertStatus([]playlist.TrackAnalysisStatus{
		{TrackID: 1, BPM: true, Key: true, Grid: true},
		{TrackID: 2, GridLocked: true},
		{TrackID: 3},
	})
	if _, err := d.ExecContext(t.Context(), "DROP TABLE PerformanceData"); err != nil {
		t.Fatal(err)
	}
	assertStatus([]playlist.TrackAnalysisStatus{
		{TrackID: 1, BPM: true, Key: true},
		{TrackID: 2, GridLocked: true},
		{TrackID: 3},
	})
	missing := awaitAPIJob(t, s, submitAPIJob(t, s, op, `{"playlist_id":999}`))
	if failure, _ := missing["error"].(map[string]any); missing["state"] != "failed" || failure["code"] != "not_found" {
		t.Fatalf("missing playlist = %+v", missing)
	}
	entries, err := history.List(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("reading analysis wrote history: %v, %v", entries, err)
	}
}
