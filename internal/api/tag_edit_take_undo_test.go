package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/track"
)

// A file tags write that also takes values into track info keeps a later Edit
// track info change when it is undone: the later value is never a conflict and
// stays, while taken values nothing changed since are restored. A later write
// to the same file decides only the file and its size: kept, the later file
// and size stay; overwritten, the pre-change file and size return.
func TestTagEditWithTakeUndoKeepsLaterTrackInfo(t *testing.T) {
	for _, tc := range []struct {
		name              string
		laterFile, forced bool
	}{
		{name: "undo"},
		{name: "undo keeping a later file write", laterFile: true},
		{name: "undo anyway", laterFile: true, forced: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testTagEditWithTakeUndo(t, tc.laterFile, tc.forced)
		})
	}
}

func testTagEditWithTakeUndo(t *testing.T, laterFile, forced bool) {
	s, lib := testAPI(t)
	ctx := context.Background()
	path := filepath.Join(lib, "song.mp3")
	if err := os.WriteFile(path, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	writes := 0
	s.config.ToolRunner = func(_ context.Context, tool string, args ...string) ([]byte, error) {
		switch tool {
		case "ffmpeg":
			return []byte("SHA256=same"), nil
		case "ffprobe":
			return []byte(`{"format":{"tags":{"genre":"Techno"}},"streams":[{"codec_type":"audio","codec_name":"mp3"}]}`), nil
		}
		if slices.Contains(args, "inspect") {
			return []byte(`{"status":"success","results":[{"status":"success","inspection":{"title":"Before","artist":"File artist","album":"File album","genre":"House"}}]}`), nil
		}
		writes++
		output := filepath.Join(args[slices.Index(args, "--out-dir")+1], "tagged.mp3")
		if err := os.WriteFile(output, []byte(strings.Repeat("tagged", writes)), 0o600); err != nil {
			t.Fatal(err)
		}
		return json.Marshal(map[string]any{"status": "success", "results": []map[string]any{{"status": "success", "output_file": output}}})
	}
	row := func() (artist, album sql.NullString, size sql.NullInt64) {
		t.Helper()
		if _, err := s.database(ctx, func(d *sql.DB) (any, error) {
			return nil, d.QueryRow(`SELECT artist, album, fileBytes FROM Track WHERE id=1`).Scan(&artist, &album, &size)
		}); err != nil {
			t.Fatal(err)
		}
		return artist, album, size
	}
	_, originalAlbum, originalSize := row()

	edits := `"edits":[{"identifier":"1","genre":"Techno","take":["artist","album"]}]`
	review, _, err := s.RunOperation(ctx, "track.tags.edit", json.RawMessage(`{`+edits+`,"dry_run":true}`))
	if err != nil {
		t.Fatal(err)
	}
	plan := review.(*track.TagEditPlan)
	_, id, err := s.RunOperation(ctx, "track.tags.edit", json.RawMessage(`{`+edits+`,"plan_token":"`+plan.PlanToken+`"}`))
	if err != nil || id == "" {
		t.Fatalf("write %v history %q", err, id)
	}
	if artist, album, _ := row(); artist.String != "File artist" || album.String != "File album" {
		t.Fatalf("take wrote artist %q album %q", artist.String, album.String)
	}

	runAPIJob(t, s, "track.update", `{"identifier":"1","artist":"Later artist"}`)
	if laterFile {
		later := `"edits":[{"identifier":"1","genre":"Acid"}]`
		review, _, err := s.RunOperation(ctx, "track.tags.edit", json.RawMessage(`{`+later+`,"dry_run":true}`))
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.RunOperation(ctx, "track.tags.edit", json.RawMessage(`{`+later+`,"plan_token":"`+review.(*track.TagEditPlan).PlanToken+`"}`)); err != nil {
			t.Fatal(err)
		}
	}

	_, _, laterSize := row()
	fileBefore, _ := os.ReadFile(path)

	undo := undoReview(t, runAPIJob(t, s, "library.undo", reviewRequest(t, map[string]any{"id": id, "dry_run": true})))
	wantConflicts := 0
	if laterFile {
		// Only the later write to the same file conflicts.
		wantConflicts = 1
	}
	if len(undo.Conflicts) != wantConflicts || undo.Blocked || (laterFile && undo.Conflicts[0].Kind != "file") {
		t.Fatalf("later track info conflicted: %+v", undo.Conflicts)
	}
	var wantAlbum any
	if originalAlbum.Valid {
		wantAlbum = originalAlbum.String
	}
	restoresAlbum := false
	for _, change := range undo.Changes {
		for _, field := range change.Fields {
			if field.Field == "artist" {
				t.Fatalf("undo plans to overwrite the later artist: %+v", change)
			}
			if change.TrackID == 1 && field.Field == "album" && field.From == "File album" && field.To == wantAlbum {
				restoresAlbum = true
			}
		}
	}
	if !restoresAlbum {
		t.Fatalf("undo review does not restore the taken album: %+v", undo.Changes)
	}
	runAPIJob(t, s, "library.undo", reviewRequest(t, map[string]any{"id": id, "plan_token": undo.PlanToken, "force": forced}))
	wantFile, wantSize := []byte("original"), originalSize
	if laterFile && !forced {
		wantFile, wantSize = fileBefore, laterSize
	}
	if data, _ := os.ReadFile(path); string(data) != string(wantFile) {
		t.Fatalf("undo file=%q, want %q", data, wantFile)
	}
	if artist, album, size := row(); artist.String != "Later artist" || album != originalAlbum || size != wantSize {
		t.Fatalf("undo left artist %q album %+v size %+v, want later artist, album %+v and size %+v", artist.String, album, size, originalAlbum, wantSize)
	}
}
