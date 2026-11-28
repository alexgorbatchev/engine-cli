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

// tagUndoFixture is a library with one track whose audio file reads "original"
// and whose file tags a stubbed tagger writes, one payload per write.
type tagUndoFixture struct {
	s        *Server
	path     string
	fileTags map[string]string
}

func newTagUndoFixture(t *testing.T, payloads ...string) *tagUndoFixture {
	t.Helper()
	s, lib := testAPI(t)
	ctx := context.Background()
	f := &tagUndoFixture{s: s, path: filepath.Join(lib, "song.mp3"), fileTags: map[string]string{"title": "Curated title", "artist": "File artist", "album": "File album", "genre": "", "date": "", "comment": ""}}
	if err := os.WriteFile(f.path, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.database(ctx, func(d *sql.DB) (any, error) {
		return d.ExecContext(ctx, `UPDATE Track SET fileBytes=?, album='Library album' WHERE id=1`, len("original"))
	}); err != nil {
		t.Fatal(err)
	}
	s.config.ToolRunner = func(_ context.Context, tool string, args ...string) ([]byte, error) {
		switch tool {
		case "ffmpeg":
			return []byte("SHA256=same"), nil
		case "ffprobe":
			return json.Marshal(map[string]any{"format": map[string]any{"tags": f.fileTags}, "streams": []map[string]any{{"codec_type": "audio", "codec_name": "mp3"}}})
		}
		if slices.Contains(args, "inspect") {
			return json.Marshal(map[string]any{"status": "success", "results": []map[string]any{{"status": "success", "inspection": f.fileTags}}})
		}
		output := filepath.Join(args[slices.Index(args, "--out-dir")+1], "tagged.mp3")
		if err := os.WriteFile(output, []byte(payloads[0]), 0o600); err != nil {
			t.Fatal(err)
		}
		payloads = payloads[1:]
		return json.Marshal(map[string]any{"status": "success", "results": []map[string]any{{"status": "success", "output_file": output}}})
	}
	return f
}

// write reviews and applies one file tags write, returning its history ID.
func (f *tagUndoFixture) write(t *testing.T, edits string) string {
	t.Helper()
	ctx := context.Background()
	review, _, err := f.s.RunOperation(ctx, "track.tags.edit", json.RawMessage(`{"edits":`+edits+`,"dry_run":true}`))
	if err != nil {
		t.Fatal(err)
	}
	_, id, err := f.s.RunOperation(ctx, "track.tags.edit", json.RawMessage(`{"edits":`+edits+`,"plan_token":"`+review.(*track.TagEditPlan).PlanToken+`"}`))
	if err != nil || id == "" {
		t.Fatalf("apply %s: %v %q", edits, err, id)
	}
	return id
}

func (f *tagUndoFixture) track(t *testing.T) (artist, album string, fileBytes int64) {
	t.Helper()
	if _, err := f.s.database(context.Background(), func(d *sql.DB) (any, error) {
		return nil, d.QueryRow(`SELECT artist, album, fileBytes FROM Track WHERE id=1`).Scan(&artist, &album, &fileBytes)
	}); err != nil {
		t.Fatal(err)
	}
	return
}

func (f *tagUndoFixture) file(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(f.path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// A reviewed file tags write that also takes values from the file, then a
// Track info edit of a taken value and a later file write that changes the
// file's size: undoing the first write keeps the Track info edit without a
// conflict, restores the taken value nothing changed since, and leaves the
// track's fileBytes matching the file it keeps or restores.
func TestTagEditWithTakeUndoKeepsLaterTrackInfoAndRestoresTakenValues(t *testing.T) {
	for _, force := range []bool{false, true} {
		t.Run(map[bool]string{false: "reviewed", true: "forced"}[force], func(t *testing.T) {
			f := newTagUndoFixture(t, "genre-written", "genre-and-a-much-longer-comment-written")
			firstID := f.write(t, `[{"identifier":"1","genre":"House","take":["artist","album"]}]`)
			f.fileTags["genre"] = "House"
			runAPIJob(t, f.s, "track.update", `{"identifier":"1","artist":"Edited artist"}`)
			f.write(t, `[{"identifier":"1","comment":"Later"}]`)
			f.fileTags["comment"] = "Later"

			review := undoReview(t, runAPIJob(t, f.s, "library.undo", reviewRequest(t, map[string]any{"id": firstID, "dry_run": true})))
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
			runAPIJob(t, f.s, "library.undo", reviewRequest(t, request))
			if got := f.file(t); got != wantFile {
				t.Fatalf("file=%q", got)
			}
			if artist, album, fileBytes := f.track(t); artist != "Edited artist" || album != "Library album" || fileBytes != int64(len(wantFile)) {
				t.Fatalf("artist %q album %q fileBytes %d", artist, album, fileBytes)
			}
		})
	}
}

// Two later Track info saves set Artist to another value and back to the
// value Take wrote. The second save set Artist, so undoing the Take keeps it
// and restores only the taken value nothing changed since.
func TestTagEditWithTakeUndoKeepsALaterSaveOfTheTakenValue(t *testing.T) {
	for _, force := range []bool{false, true} {
		t.Run(map[bool]string{false: "reviewed", true: "forced"}[force], func(t *testing.T) {
			f := newTagUndoFixture(t, "genre-written")
			firstID := f.write(t, `[{"identifier":"1","genre":"House","take":["artist","album"]}]`)
			f.fileTags["genre"] = "House"
			runAPIJob(t, f.s, "track.update", `{"identifier":"1","artist":"Edited artist"}`)
			runAPIJob(t, f.s, "track.update", `{"identifier":"1","artist":"File artist"}`)

			review := undoReview(t, runAPIJob(t, f.s, "library.undo", reviewRequest(t, map[string]any{"id": firstID, "dry_run": true})))
			if len(review.Conflicts) != 0 {
				t.Fatalf("conflicts=%+v", review.Conflicts)
			}
			if len(review.Changes) != 1 || !slices.Equal(review.Changes[0].Fields, []history.FieldChange{{Field: "album", From: "File album", To: "Library album"}}) {
				t.Fatalf("changes=%+v", review.Changes)
			}
			request := map[string]any{"id": firstID, "plan_token": review.PlanToken}
			if force {
				request["force"] = true
			}
			runAPIJob(t, f.s, "library.undo", reviewRequest(t, request))
			if got := f.file(t); got != "original" {
				t.Fatalf("file=%q", got)
			}
			if artist, album, _ := f.track(t); artist != "File artist" || album != "Library album" {
				t.Fatalf("artist %q album %q", artist, album)
			}
		})
	}
}

// The undone write kept the file's size and a later write grew the file. The
// review keeps the later file and Undo anyway restores the saved one, so only
// the forced apply changes fileBytes; the token from the ordinary review still
// binds the forced apply, as the Undo preview's Undo anyway sends it.
func TestTagEditUndoAnywayAcceptsTheReviewTokenAfterASameSizeWrite(t *testing.T) {
	f := newTagUndoFixture(t, "genre-wr", "genre-and-a-much-longer-comment-written")
	firstID := f.write(t, `[{"identifier":"1","genre":"House"}]`)
	f.fileTags["genre"] = "House"
	f.write(t, `[{"identifier":"1","comment":"Later"}]`)
	f.fileTags["comment"] = "Later"
	if _, _, fileBytes := f.track(t); fileBytes != int64(len("genre-and-a-much-longer-comment-written")) {
		t.Fatalf("later write left fileBytes %d", fileBytes)
	}

	review := undoReview(t, runAPIJob(t, f.s, "library.undo", reviewRequest(t, map[string]any{"id": firstID, "dry_run": true})))
	if len(review.Conflicts) != 1 || review.Conflicts[0].Kind != "file" {
		t.Fatalf("conflicts=%+v", review.Conflicts)
	}
	runAPIJob(t, f.s, "library.undo", reviewRequest(t, map[string]any{"id": firstID, "plan_token": review.PlanToken, "force": true}))
	if got := f.file(t); got != "original" {
		t.Fatalf("file=%q", got)
	}
	if _, _, fileBytes := f.track(t); fileBytes != int64(len("original")) {
		t.Fatalf("fileBytes %d", fileBytes)
	}
}
