package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/track"
)

// A reviewed file tags write that also takes values from the file, then a
// Track info edit of a taken value and a later file write that changes the
// file's size: undoing the first write keeps the Track info edit without a
// conflict, restores the taken value nothing changed since, and leaves the
// track's fileBytes matching the file it keeps or restores.
func TestTagEditWithTakeUndoKeepsLaterTrackInfoAndRestoresTakenValues(t *testing.T) {
	for _, force := range []bool{false, true} {
		t.Run(map[bool]string{false: "reviewed", true: "forced"}[force], func(t *testing.T) {
			s, lib := testAPI(t)
			ctx := context.Background()
			path := filepath.Join(lib, "song.mp3")
			if err := os.WriteFile(path, []byte("original"), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := s.database(ctx, func(d *sql.DB) (any, error) {
				return d.ExecContext(ctx, `UPDATE Track SET fileBytes=?, album='Library album' WHERE id=1`, len("original"))
			}); err != nil {
				t.Fatal(err)
			}
			fileTags := map[string]string{"title": "Curated title", "artist": "File artist", "album": "File album", "genre": "", "date": "", "comment": ""}
			payloads := []string{"genre-written", "genre-and-a-much-longer-comment-written"}
			s.config.ToolRunner = func(_ context.Context, tool string, args ...string) ([]byte, error) {
				switch tool {
				case "ffmpeg":
					return []byte("SHA256=same"), nil
				case "ffprobe":
					return json.Marshal(map[string]any{"format": map[string]any{"tags": fileTags}, "streams": []map[string]any{{"codec_type": "audio", "codec_name": "mp3"}}})
				}
				if slices.Contains(args, "inspect") {
					return json.Marshal(map[string]any{"status": "success", "results": []map[string]any{{"status": "success", "inspection": fileTags}}})
				}
				output := filepath.Join(args[slices.Index(args, "--out-dir")+1], "tagged.mp3")
				if err := os.WriteFile(output, []byte(payloads[0]), 0o600); err != nil {
					t.Fatal(err)
				}
				payloads = payloads[1:]
				return json.Marshal(map[string]any{"status": "success", "results": []map[string]any{{"status": "success", "output_file": output}}})
			}
			apply := func(edits string) string {
				t.Helper()
				review, _, err := s.RunOperation(ctx, "track.tags.edit", json.RawMessage(`{"edits":`+edits+`,"dry_run":true}`))
				if err != nil {
					t.Fatal(err)
				}
				_, id, err := s.RunOperation(ctx, "track.tags.edit", json.RawMessage(`{"edits":`+edits+`,"plan_token":"`+review.(*track.TagEditPlan).PlanToken+`"}`))
				if err != nil || id == "" {
					t.Fatalf("apply %s: %v %q", edits, err, id)
				}
				return id
			}
			firstID := apply(`[{"identifier":"1","genre":"House","take":["artist","album"]}]`)
			fileTags["genre"] = "House"
			runAPIJob(t, s, "track.update", `{"identifier":"1","artist":"Edited artist"}`)
			apply(`[{"identifier":"1","comment":"Later"}]`)
			fileTags["comment"] = "Later"

			review := undoReview(t, runAPIJob(t, s, "library.undo", reviewRequest(t, map[string]any{"id": firstID, "dry_run": true})))
			for _, c := range review.Conflicts {
				if c.Kind != "file" {
					t.Fatalf("unexpected conflict %+v", c)
				}
			}
			if len(review.Changes) != 1 || !slices.Equal(review.Changes[0].Fields, []history.FieldChange{{Field: "album", From: "File album", To: "Library album"}}) {
				t.Fatalf("changes=%+v", review.Changes)
			}
			request := map[string]any{"id": firstID, "plan_token": review.PlanToken}
			wantFile := "genre-and-a-much-longer-comment-written"
			if force {
				request["force"] = true
				wantFile = "original"
			}
			runAPIJob(t, s, "library.undo", reviewRequest(t, request))
			data, err := os.ReadFile(path)
			if err != nil || string(data) != wantFile {
				t.Fatalf("file=%q err=%v", data, err)
			}
			var artist, album string
			var fileBytes int64
			if _, err := s.database(ctx, func(d *sql.DB) (any, error) {
				return nil, d.QueryRow(`SELECT artist, album, fileBytes FROM Track WHERE id=1`).Scan(&artist, &album, &fileBytes)
			}); err != nil {
				t.Fatal(err)
			}
			if artist != "Edited artist" || album != "Library album" || fileBytes != int64(len(wantFile)) {
				t.Fatalf("artist %q album %q fileBytes %d", artist, album, fileBytes)
			}
		})
	}
}
