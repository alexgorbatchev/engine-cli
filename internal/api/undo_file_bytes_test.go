package api

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/systemcheck"
	"github.com/alexgorbatchev/engine-cli/internal/track"
	"github.com/alexgorbatchev/engine-cli/internal/verify"
)

// fileBytesAPI drives file tag writes of chosen sizes, and undos of them,
// through the API on one track whose audio starts at 100 bytes of "a".
type fileBytesAPI struct {
	t    *testing.T
	s    *Server
	lib  string
	song string
	// next is the file content the next tag write publishes.
	next string
}

func newFileBytesAPI(t *testing.T) *fileBytesAPI {
	t.Helper()
	s, lib := testAPI(t)
	f := &fileBytesAPI{t: t, s: s, lib: lib, song: filepath.Join(lib, "song.mp3")}
	if err := os.WriteFile(f.song, []byte(strings.Repeat("a", 100)), 0o644); err != nil {
		t.Fatal(err)
	}
	f.exec("UPDATE Track SET fileBytes=100 WHERE id=1")
	s.config.ToolRunner = func(_ context.Context, tool string, args ...string) ([]byte, error) {
		switch tool {
		case "ffmpeg":
			return []byte("SHA256=same"), nil
		case "ffprobe":
			return []byte(`{"format":{"tags":{"title":"` + f.next[:1] + `"}},"streams":[{"codec_type":"audio","codec_name":"mp3"}]}`), nil
		}
		if slices.Contains(args, "inspect") {
			data, err := os.ReadFile(f.song)
			if err != nil {
				return nil, err
			}
			return []byte(`{"status":"success","results":[{"status":"success","inspection":{"title":"` + string(data[:1]) + `"}}]}`), nil
		}
		output := filepath.Join(args[slices.Index(args, "--out-dir")+1], "tagged.mp3")
		if err := os.WriteFile(output, []byte(f.next), 0o600); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"status": "success", "results": []map[string]any{{"status": "success", "output_file": output}}})
	}
	return f
}

func (f *fileBytesAPI) exec(query string) {
	f.t.Helper()
	d, err := db.Open(filepath.Join(f.lib, "Database2", "m.db"))
	if err != nil {
		f.t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Exec(query); err != nil {
		f.t.Fatal(err)
	}
}

// write replaces the song's tags through a reviewed file tags edit.
func (f *fileBytesAPI) write(letter string, size int) string {
	f.t.Helper()
	f.next = strings.Repeat(letter, size)
	edits := `"edits":[{"identifier":"1","title":"` + letter + `"}]`
	review, _, err := f.s.RunOperation(f.t.Context(), "track.tags.edit", json.RawMessage(`{`+edits+`,"dry_run":true}`))
	if err != nil {
		f.t.Fatal(err)
	}
	_, id, err := f.s.RunOperation(f.t.Context(), "track.tags.edit", json.RawMessage(`{`+edits+`,"plan_token":"`+review.(*track.TagEditPlan).PlanToken+`"}`))
	if err != nil || id == "" {
		f.t.Fatalf("write %v history %q", err, id)
	}
	return id
}

func (f *fileBytesAPI) review(id string) history.UndoReview {
	f.t.Helper()
	return undoReview(f.t, runAPIJob(f.t, f.s, "library.undo", reviewRequest(f.t, map[string]any{"id": id, "dry_run": true})))
}

// undo reviews an undo and applies exactly that review.
func (f *fileBytesAPI) undo(id string, force bool) string {
	f.t.Helper()
	token := f.review(id).PlanToken
	return historyIdentity(f.t, runAPIJob(f.t, f.s, "library.undo", reviewRequest(f.t, map[string]any{"id": id, "plan_token": token, "force": force})))
}

// expect checks the song's content, the stored size and the library's own audit.
func (f *fileBytesAPI) expect(letter string, size int) {
	f.t.Helper()
	data, err := os.ReadFile(f.song)
	if err != nil || string(data) != strings.Repeat(letter, size) {
		f.t.Fatalf("song holds %d bytes of %.1q (%v), want %d of %q", len(data), data, err, size, letter)
	}
	d, err := db.Open(filepath.Join(f.lib, "Database2", "m.db"))
	if err != nil {
		f.t.Fatal(err)
	}
	defer d.Close()
	var stored int
	if err := d.QueryRow("SELECT fileBytes FROM Track WHERE id=1").Scan(&stored); err != nil || stored != size {
		f.t.Fatalf("fileBytes %d (%v), file %d bytes", stored, err, size)
	}
	report, err := verify.VerifyLibrary(context.Background(), d, f.lib)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, issue := range report.Issues {
		if issue.Type == verify.IssueFileBytesMismatch {
			f.t.Fatalf("library verify: %s", issue.Description)
		}
	}
}

// The first write fits the existing padding, so it never changed fileBytes; a
// later write did. Undo anyway on the first restores the original file.
func TestAPIForcedUndoOfASameSizeTagWriteRestoresTheFileSize(t *testing.T) {
	for name, later := range map[string]int{"later write grew the file": 160, "later write shrank the file": 60} {
		t.Run(name, func(t *testing.T) {
			f := newFileBytesAPI(t)
			first := f.write("b", 100)
			f.write("c", later)
			f.expect("c", later)
			undone := f.undo(first, true)
			f.expect("a", 100)
			redone := f.undo(undone, false)
			f.expect("c", later)
			f.undo(redone, false)
			f.expect("a", 100)
		})
	}
}

// A reviewed undo keeps a track row a later change touched, but still restores
// the file, so the kept row's size must follow the file.
func TestAPIReviewedUndoThatKeepsALaterTrackEditRestoresTheFileSize(t *testing.T) {
	f := newFileBytesAPI(t)
	first := f.write("b", 130)
	runAPIJob(t, f.s, "track.update", `{"identifier":"1","title":"Later title"}`)
	f.expect("b", 130)
	review := f.review(first)
	if len(review.Conflicts) != 1 || len(review.Changes) != 1 || len(review.Changes[0].Fields) != 1 {
		t.Fatalf("review %+v", review)
	}
	if got, want := review.Changes[0].Fields[0], (history.FieldChange{Field: "fileBytes", From: float64(130), To: float64(100)}); got != want {
		t.Fatalf("reviewed change %+v, want %+v", got, want)
	}
	undone := f.undo(first, false)
	f.expect("a", 100)
	f.undo(undone, false)
	f.expect("b", 130)
}

// An external tagger edits the file after the write. The reviewed undo keeps
// that edit, and neither it nor its redo leaves another file's size.
func TestAPIRedoAfterAnUndoThatKeptAnExternalEditLeavesTheFileSize(t *testing.T) {
	f := newFileBytesAPI(t)
	first := f.write("b", 130)
	if err := os.WriteFile(f.song, []byte(strings.Repeat("c", 160)), 0o644); err != nil {
		t.Fatal(err)
	}
	undone := f.undo(first, false)
	f.expect("c", 160)
	redone := f.undo(undone, false)
	f.expect("c", 160)
	f.undo(redone, false)
	f.expect("c", 160)
}

// Desktop protection covers an undo that only corrects the stored size.
func TestAPIUndoCorrectingTheFileSizeRefusesWhileDesktopRuns(t *testing.T) {
	f := newFileBytesAPI(t)
	first := f.write("b", 100)
	f.write("c", 160)
	token := f.review(first).PlanToken
	closed := f.s.config.CheckSystem
	f.s.config.CheckSystem = func(context.Context, []string) (*systemcheck.Report, error) {
		return &systemcheck.Report{Checks: map[string]systemcheck.Result{systemcheck.EngineDesktop: {Status: "ok", Running: new(true)}}}, nil
	}
	body := reviewRequest(t, map[string]any{"id": first, "plan_token": token, "force": true})
	if job := awaitAPIJob(t, f.s, submitAPIJob(t, f.s, "library.undo", body)); job["state"] != "failed" {
		t.Fatalf("undo ran while Desktop was running: %+v", job)
	}
	f.expect("c", 160)
	f.s.config.CheckSystem = closed
	runAPIJob(t, f.s, "library.undo", body)
	f.expect("a", 100)
}
