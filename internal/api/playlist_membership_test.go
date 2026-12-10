package api

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
)

func TestPlaylistCreateWithTracksAtomicAndUndoable(t *testing.T) {
	s, lib := testPlaylistIDsAPI(t)

	job := runAPIJob(t, s, "playlist.create", `{"name":"Friday Peak","tracks":["6","5"]}`)
	if job["history_id"] == nil || job["history_id"] == "" {
		t.Fatalf("expected history_id on playlist.create: %+v", job)
	}
	result := job["result"].(map[string]any)
	plID := int64(result["id"].(float64))
	rawTrackIDs := result["track_ids"].([]any)
	if len(rawTrackIDs) != 2 || int64(rawTrackIDs[0].(float64)) != 6 || int64(rawTrackIDs[1].(float64)) != 5 {
		t.Fatalf("unexpected track_ids: %+v", result)
	}

	// Verify order in m.db.
	d, err := db.Open(filepath.Join(lib, "Database2", "m.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	tracks, err := db.GetPlaylistTracks(t.Context(), d, plID)
	d.Close()
	if err != nil || len(tracks) != 2 || tracks[0].ID != 6 || tracks[1].ID != 5 {
		t.Fatalf("tracks in DB=%+v err=%v", tracks, err)
	}

	// Single undo removes both playlist and memberships.
	runAPIJob(t, s, "library.undo", `{}`)
	d, err = db.Open(filepath.Join(lib, "Database2", "m.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	pl, _ := db.FindPlaylist(t.Context(), d, "Friday Peak")
	d.Close()
	if pl != nil {
		t.Fatalf("playlist still present after undo: %+v", pl)
	}
}

func TestPlaylistMembershipNoOpSkipsHistoryAndPartialContinues(t *testing.T) {
	s, lib := testPlaylistIDsAPI(t)

	// Add track 6 to playlist 3.
	first := runAPIJob(t, s, "playlist.track.add", `{"playlist":"3","tracks":["6"]}`)
	if first["history_id"] == nil || first["history_id"] == "" {
		t.Fatalf("first add should create history: %+v", first)
	}
	entriesBefore, err := history.List(lib)
	if err != nil {
		t.Fatal(err)
	}

	// Re-adding track 6 is a full no-op: succeeds with changed=0, already_present=1, NO new history entry.
	noop := runAPIJob(t, s, "playlist.track.add", `{"playlist":"3","tracks":["6"]}`)
	if noop["history_id"] != nil && noop["history_id"] != "" {
		t.Fatalf("no-op add must not record history_id: %+v", noop)
	}
	noopRes := noop["result"].(map[string]any)
	if noopRes["changed"] != float64(0) || noopRes["already_present"] != float64(1) || noopRes["failed"] != float64(0) {
		t.Fatalf("unexpected no-op result: %+v", noopRes)
	}
	entriesAfter, err := history.List(lib)
	if err != nil {
		t.Fatal(err)
	}
	if len(entriesAfter) != len(entriesBefore) {
		t.Fatalf("no-op add created history entry: before=%d after=%d", len(entriesBefore), len(entriesAfter))
	}

	// Partial add: track 6 (already present), track 5 (added), track 9999 (missing).
	partial := runAPIJob(t, s, "playlist.track.add", `{"playlist":"3","tracks":["6","5","9999"]}`)
	if partial["history_id"] == nil || partial["history_id"] == "" {
		t.Fatalf("partial add with changed=1 should record history: %+v", partial)
	}
	partialRes := partial["result"].(map[string]any)
	if partialRes["changed"] != float64(1) || partialRes["already_present"] != float64(1) || partialRes["failed"] != float64(1) {
		t.Fatalf("unexpected partial result: %+v", partialRes)
	}

	// Oversized batch hits batch_limit_exceeded.
	tooMany := make([]string, 501)
	for i := range tooMany {
		tooMany[i] = "1"
	}
	body, _ := json.Marshal(map[string]any{"playlist": "3", "tracks": tooMany})
	rec := requestAPI(t, s, http.MethodPost, "/v1/operations/playlist.track.add", string(body))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "batch_limit_exceeded") {
		t.Fatalf("expected 400 batch_limit_exceeded, got %d body=%s", rec.Code, rec.Body.String())
	}
}
