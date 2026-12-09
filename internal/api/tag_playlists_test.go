package api

import (
	"path/filepath"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/tags"
)

func TestTagPlaylistAPICreatesReconcilesProtectsAndUndoes(t *testing.T) {
	s, lib := testAPI(t)
	ctx := t.Context()
	state, err := tags.Read(ctx, lib)
	if err != nil {
		t.Fatal(err)
	}
	vibe, err := tags.EditCategory(ctx, lib, tags.Edit{Name: "Vibe", Revision: state.Revision()})
	if err != nil {
		t.Fatal(err)
	}
	dark, err := tags.EditValue(ctx, lib, tags.Edit{Category: vibe.ID, Name: "Dark", Revision: vibe.Revision})
	if err != nil {
		t.Fatal(err)
	}
	engine, err := db.Open(filepath.Join(lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	if _, err := engine.ExecContext(ctx, "INSERT INTO Track(id,title,artist,path,originDatabaseUuid,originTrackId) SELECT 2,'Second track','Artist','song2.mp3',originDatabaseUuid,2 FROM Track WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	assigned, err := tags.Assign(ctx, engine, lib, tags.AssignmentEdit{Track: "1", Revision: dark.Revision, Values: []string{dark.ID}})
	if err != nil {
		t.Fatal(err)
	}

	// Dry run is a collection read and creates no history entry.
	preview := runAPIJob(t, s, "tag.playlist.create", string(mustJSON(t, map[string]any{
		"name":    "Dark",
		"query":   map[string]any{"tags_any": []string{dark.ID}},
		"dry_run": true,
	})))
	if preview["history_id"] != nil {
		t.Fatalf("dry run recorded history: %+v", preview)
	}
	previewResult := preview["result"].(map[string]any)
	if previewResult["name"] != "Dark" || previewResult["matched_tracks"] != float64(1) || previewResult["applied"] != false {
		t.Fatalf("preview = %+v", previewResult)
	}

	// Create applies with snapshot & undo.
	created := runAPIJob(t, s, "tag.playlist.create", string(mustJSON(t, map[string]any{
		"name":  "Dark",
		"query": map[string]any{"tags_any": []string{dark.ID}},
	})))
	if created["history_id"] == nil {
		t.Fatalf("create missing history_id: %+v", created)
	}
	createdResult := created["result"].(map[string]any)
	tagPlaylistID := createdResult["id"].(string)
	playlistID := int64(createdResult["playlist_id"].(float64))

	// playlist.tree annotates the created playlist with tagPlaylistId.
	treeJob := runAPIJob(t, s, "playlist.tree", `{}`)
	foundTagPlaylist := false
	var walk func(nodes []any)
	walk = func(nodes []any) {
		for _, raw := range nodes {
			node := raw.(map[string]any)
			if node["tagPlaylistId"] == tagPlaylistID {
				foundTagPlaylist = true
			}
			if children, ok := node["children"].([]any); ok {
				walk(children)
			}
		}
	}
	walk(treeJob["result"].(map[string]any)["nodes"].([]any))
	if !foundTagPlaylist {
		t.Fatalf("playlist.tree did not annotate tagPlaylistId %q: %+v", tagPlaylistID, treeJob["result"])
	}

	// Manual membership edits are refused with tag_playlist_read_only.
	for _, op := range []struct {
		name string
		body map[string]any
	}{
		{"playlist.track.add", map[string]any{"playlist": playlistIDStr(playlistID), "tracks": []string{"2"}}},
		{"playlist.track.rm", map[string]any{"playlist": playlistIDStr(playlistID), "tracks": []string{"1"}}},
		{"playlist.track.move", map[string]any{"from": playlistIDStr(playlistID), "to": "1", "tracks": []string{"1"}}},
		{"playlist.reorder", map[string]any{"playlist": playlistIDStr(playlistID), "rows": []int{0}, "drop": 1, "dry_run": true}},
	} {
		if _, _, err := s.RunOperation(ctx, op.name, mustJSON(t, op.body)); progress.ErrorCode(err) != "tag_playlist_read_only" {
			t.Fatalf("%s error = %v, want tag_playlist_read_only", op.name, err)
		}
	}

	// Tagging track 2 automatically reconciles the tag playlist inside the same undo entry!
	tagWrite := runAPIJob(t, s, "track.custom-tags.update", string(mustJSON(t, map[string]any{
		"track":    "2",
		"revision": assigned.Revision,
		"values":   []string{dark.ID},
	})))
	tracks, err := db.GetPlaylistTracks(ctx, engine, playlistID)
	if err != nil || len(tracks) != 2 {
		t.Fatalf("tracks after auto-reconcile = %+v, %v", tracks, err)
	}

	// Undoing that tag write restores both the tag assignment AND the playlist membership in one undo!
	if _, err := history.Undo(ctx, lib, tagWrite["history_id"].(string), history.UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	tracks, err = db.GetPlaylistTracks(ctx, engine, playlistID)
	if err != nil || len(tracks) != 1 || tracks[0].ID != 1 {
		t.Fatalf("tracks after undo = %+v, %v", tracks, err)
	}

	// Explicit tag.playlist.reconcile works and records history.
	reconcileJob := runAPIJob(t, s, "tag.playlist.reconcile", string(mustJSON(t, map[string]any{"id": tagPlaylistID})))
	if reconcileJob["result"].(map[string]any)["updated"] != float64(0) {
		t.Fatalf("reconcile = %+v", reconcileJob)
	}

	// tag.playlist.list returns the definition.
	listJob := runAPIJob(t, s, "tag.playlist.list", `{}`)
	listed := listJob["result"].(map[string]any)["playlists"].([]any)
	if len(listed) != 1 {
		t.Fatalf("tag.playlist.list = %+v", listJob["result"])
	}

	// Removing the ordinary playlist via playlist.rm prunes the tag playlist definition.
	runAPIJob(t, s, "playlist.rm", string(mustJSON(t, map[string]any{"identifier": playlistIDStr(playlistID)})))
	listAfter := runAPIJob(t, s, "tag.playlist.list", `{}`)
	if len(listAfter["result"].(map[string]any)["playlists"].([]any)) != 0 {
		t.Fatalf("tag.playlist.list after playlist.rm = %+v", listAfter["result"])
	}
}

func playlistIDStr(id int64) string {
	return string(mustJSON(&testing.T{}, id))
}
