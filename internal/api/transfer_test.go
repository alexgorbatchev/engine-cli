package api

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/db/dbtest"
	"github.com/alexgorbatchev/engine-cli/internal/undocoverage"
)

func TestSyncAPIPreviewApplyAndDestinationUndo(t *testing.T) {
	s, configured := testAPI(t)
	source := dbtest.Library(t, "source")
	dest := dbtest.Library(t, "dest")
	d, err := db.Open(filepath.Join(source, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.Exec("INSERT INTO Playlist(title,parentListId,nextListId) VALUES('Set',0,0)"); err != nil {
		t.Fatal(err)
	}
	d.Close()
	params := map[string]any{"source": source, "destination": dest, "scope": map[string]any{"playlist_ids": []int64{1}}, "dry_run": true}
	body, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	preview := runAPIJob(t, s, "library.sync", string(body))
	result := preview["result"].(map[string]any)
	for _, path := range []string{source, dest, configured} {
		if _, err = os.Stat(filepath.Join(path, ".engine-cli")); !os.IsNotExist(err) {
			t.Fatalf("preview wrote state at %s: %v", path, err)
		}
	}
	assertUndoCoverage(t, result, undocoverage.Of(undocoverage.RemovesAdded(1, undocoverage.UnitPlaylist)))
	params["dry_run"] = false
	params["plan_token"] = result["plan_token"]
	body, err = json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	applied := runAPIJob(t, s, "library.sync", string(body))
	id := applied["history_id"].(string)
	body, err = json.Marshal(map[string]any{"library": dest, "id": id})
	if err != nil {
		t.Fatal(err)
	}
	runAPIJob(t, s, "library.undo", string(body))
	d, err = db.Open(filepath.Join(dest, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	playlists, err := db.GetAllPlaylists(context.Background(), d)
	if err != nil || len(playlists) != 0 {
		t.Fatalf("undo playlists: %v %v", playlists, err)
	}
	body, err = json.Marshal(map[string]string{"library": dest})
	if err != nil {
		t.Fatal(err)
	}
	runAPIJob(t, s, "library.history", string(body))

	// Recent syncs read returns the applied sync (and excludes dry runs).
	recentJob := runAPIJob(t, s, "library.sync.recent", string(mustJSON(t, map[string]any{"source": source, "destination": dest})))
	recentResult := recentJob["result"].(map[string]any)
	runs := recentResult["runs"].([]any)
	if len(runs) != 1 {
		t.Fatalf("expected 1 recent sync run, got %+v", runs)
	}
	firstRun := runs[0].(map[string]any)
	if firstRun["outcome"] != "succeeded" || firstRun["operation_id"] != id {
		t.Fatalf("unexpected recent sync entry: %+v", firstRun)
	}
}
