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
// stays, while taken values nothing changed since are restored.
func TestTagEditWithTakeUndoKeepsLaterTrackInfo(t *testing.T) {
	for _, forced := range []bool{false, true} {
		t.Run(map[bool]string{false: "undo", true: "undo anyway"}[forced], func(t *testing.T) {
			testTagEditWithTakeUndo(t, forced)
		})
	}
}

func testTagEditWithTakeUndo(t *testing.T, forced bool) {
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
	row := func() (artist, album sql.NullString) {
		t.Helper()
		if _, err := s.database(ctx, func(d *sql.DB) (any, error) {
			return nil, d.QueryRow(`SELECT artist, album FROM Track WHERE id=1`).Scan(&artist, &album)
		}); err != nil {
			t.Fatal(err)
		}
		return artist, album
	}
	_, originalAlbum := row()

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
	if artist, album := row(); artist.String != "File artist" || album.String != "File album" {
		t.Fatalf("take wrote artist %q album %q", artist.String, album.String)
	}

	runAPIJob(t, s, "track.update", `{"identifier":"1","artist":"Later artist"}`)
	if forced {
		later := `"edits":[{"identifier":"1","genre":"Acid"}]`
		review, _, err := s.RunOperation(ctx, "track.tags.edit", json.RawMessage(`{`+later+`,"dry_run":true}`))
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.RunOperation(ctx, "track.tags.edit", json.RawMessage(`{`+later+`,"plan_token":"`+review.(*track.TagEditPlan).PlanToken+`"}`)); err != nil {
			t.Fatal(err)
		}
	}

	undo := undoReview(t, runAPIJob(t, s, "library.undo", reviewRequest(t, map[string]any{"id": id, "dry_run": true})))
	wantConflicts := 0
	if forced {
		// Only the later write to the same file conflicts.
		wantConflicts = 1
	}
	if len(undo.Conflicts) != wantConflicts || undo.Blocked || (forced && undo.Conflicts[0].Kind != "file") {
		t.Fatalf("later track info conflicted: %+v", undo.Conflicts)
	}
	for _, change := range undo.Changes {
		for _, field := range change.Fields {
			if field.Field == "artist" {
				t.Fatalf("undo plans to overwrite the later artist: %+v", change)
			}
		}
	}
	runAPIJob(t, s, "library.undo", reviewRequest(t, map[string]any{"id": id, "plan_token": undo.PlanToken, "force": forced}))
	if data, _ := os.ReadFile(path); string(data) != "original" {
		t.Fatalf("undo file=%q", data)
	}
	if artist, album := row(); artist.String != "Later artist" || album != originalAlbum {
		t.Fatalf("undo left artist %q album %+v, want later artist and album %+v", artist.String, album, originalAlbum)
	}
}
