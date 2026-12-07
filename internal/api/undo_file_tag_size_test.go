package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/track"
	"github.com/alexgorbatchev/engine-cli/internal/verify"
)

// sizeAPI writes file tags of chosen sizes, and undoes them, through API
// operations. Track 1's audio, song.mp3, starts at 100 bytes of "a".
type sizeAPI struct {
	t    *testing.T
	s    *Server
	lib  string
	song string
	// next is the file content the next tag write publishes.
	next string
}

func newSizeAPI(t *testing.T) *sizeAPI {
	t.Helper()
	s, lib := testAPI(t)
	f := &sizeAPI{t: t, s: s, lib: lib, song: filepath.Join(lib, "song.mp3")}
	f.put(f.song, "a", 100)
	f.exec("UPDATE Track SET fileBytes=100 WHERE id=1")
	s.config.ToolRunner = func(_ context.Context, tool string, args ...string) ([]byte, error) {
		switch tool {
		case "ffmpeg":
			return []byte("SHA256=same"), nil
		case "ffprobe":
			return []byte(`{"format":{"tags":{"title":"` + f.next[:1] + `"}},"streams":[{"codec_type":"audio","codec_name":"mp3"}]}`), nil
		}
		if slices.Contains(args, "inspect") {
			data, err := os.ReadFile(args[len(args)-1])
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

func (f *sizeAPI) put(path, letter string, size int) {
	f.t.Helper()
	if err := os.WriteFile(path, []byte(strings.Repeat(letter, size)), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *sizeAPI) exec(query string, args ...any) {
	f.t.Helper()
	d, err := db.Open(filepath.Join(f.lib, "Database2", "m.db"))
	if err != nil {
		f.t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Exec(query, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *sizeAPI) run(operation string, params map[string]any) (any, string) {
	f.t.Helper()
	result, id, err := f.s.RunOperation(f.t.Context(), operation, mustJSON(f.t, params))
	if err != nil {
		f.t.Fatalf("%s: %v", operation, err)
	}
	return result, id
}

// write replaces the tags of one track's file through a reviewed edit.
func (f *sizeAPI) write(id, letter string, size int) string {
	f.t.Helper()
	f.next = strings.Repeat(letter, size)
	edits := []map[string]any{{"identifier": id, "title": letter}}
	review, _ := f.run("track.tags.edit", map[string]any{"edits": edits, "dry_run": true})
	_, record := f.run("track.tags.edit", map[string]any{"edits": edits, "plan_token": review.(*track.TagEditPlan).PlanToken})
	return record
}

func (f *sizeAPI) review(params map[string]any) *history.UndoReview {
	f.t.Helper()
	params["dry_run"] = true
	result, _ := f.run("library.undo", params)
	delete(params, "dry_run")
	return result.(*history.UndoReview)
}

// undo reviews an undo and applies it with that review's token.
func (f *sizeAPI) undo(params map[string]any) string {
	f.t.Helper()
	params["plan_token"] = f.review(params).PlanToken
	_, id := f.run("library.undo", params)
	return id
}

// stored reads every track's fileBytes.
func (f *sizeAPI) stored() map[int64]sql.NullInt64 {
	f.t.Helper()
	d, err := db.Open(filepath.Join(f.lib, "Database2", "m.db"))
	if err != nil {
		f.t.Fatal(err)
	}
	defer d.Close()
	rows, err := d.Query("SELECT id, fileBytes FROM Track")
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	sizes := map[int64]sql.NullInt64{}
	for rows.Next() {
		var id int64
		var size sql.NullInt64
		if err := rows.Scan(&id, &size); err != nil {
			f.t.Fatal(err)
		}
		sizes[id] = size
	}
	if err := rows.Err(); err != nil {
		f.t.Fatal(err)
	}
	return sizes
}

// expect checks one file's content and one track's stored size.
func (f *sizeAPI) expect(id int64, path, letter string, size int, stored int64) {
	f.t.Helper()
	data, err := os.ReadFile(path)
	if err != nil || string(data) != strings.Repeat(letter, size) {
		f.t.Fatalf("%s holds %d bytes of %.1q (%v), want %d of %q", filepath.Base(path), len(data), data, err, size, letter)
	}
	if got := f.stored()[id]; got != (sql.NullInt64{Int64: stored, Valid: true}) {
		f.t.Fatalf("track %d fileBytes %v, want %d; file %d bytes", id, got, stored, size)
	}
}

// matches also runs the library's own audit.
func (f *sizeAPI) matches(letter string, size int) {
	f.t.Helper()
	f.expect(1, f.song, letter, size, int64(size))
	d, err := db.Open(filepath.Join(f.lib, "Database2", "m.db"))
	if err != nil {
		f.t.Fatal(err)
	}
	defer d.Close()
	report, err := verify.VerifyLibrary(f.t.Context(), d, f.lib)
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
			f := newSizeAPI(t)
			first := f.write("1", "b", 100)
			f.write("1", "c", later)
			f.matches("c", later)
			params := map[string]any{"id": first}
			params["plan_token"] = f.review(params).PlanToken
			params["force"] = true
			assertReviewedFileSize(t, f.review(map[string]any{"id": first, "force": true}), int64(later), 100)
			_, undone := f.run("library.undo", params)
			f.matches("a", 100)
			redone := f.undo(map[string]any{"id": undone})
			f.matches("c", later)
			f.undo(map[string]any{"id": redone})
			f.matches("a", 100)
		})
	}
}

func TestAPIUndoSizesAudioImportedAfterARawTagWrite(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alias bool
		force bool
	}{
		{name: "direct path"},
		{name: "symbolic link", alias: true},
		{name: "force using the unchanged review", alias: true, force: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSizeAPI(t)
			audio := filepath.Join(t.TempDir(), "external.mp3")
			f.put(audio, "a", 100)
			f.next = strings.Repeat("b", 160)
			_, record := f.run("track.tags.update", map[string]any{"path": audio, "title": "b"})
			path := audio
			if tc.alias {
				path = filepath.Join(f.lib, "linked.mp3")
				if err := os.Symlink(audio, path); err != nil {
					t.Fatal(err)
				}
			}
			f.exec("UPDATE Track SET path=?, fileBytes=160 WHERE id=1", path)
			if tc.force {
				f.put(audio, "c", 190)
				f.exec("UPDATE Track SET fileBytes=190 WHERE id=1")
			}
			params := map[string]any{"id": record}
			preview := f.review(params)
			params["plan_token"], params["force"] = preview.PlanToken, tc.force
			_, undo := f.run("library.undo", params)
			f.expect(1, path, "a", 100, 100)
			if tc.force {
				f.undo(map[string]any{"id": undo})
				f.expect(1, path, "c", 190, 190)
			} else {
				assertReviewedFileSize(t, preview, 160, 100)
				f.undo(map[string]any{"id": undo})
				f.expect(1, path, "b", 160, 160)
			}
		})
	}
}

func TestAPIUndoProtectsSharedTagAudio(t *testing.T) {
	for _, tc := range []struct {
		name        string
		first, next int
	}{
		{name: "later write grows the file", first: 100, next: 160},
		{name: "later write shrinks the file", first: 160, next: 60},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owner := newSizeAPI(t)
			peer := newSizeAPI(t)
			record := owner.write("1", "b", tc.first)
			peer.exec("UPDATE Track SET path=?, fileBytes=? WHERE id=1", owner.song, tc.first)
			peer.write("1", "c", tc.next)
			if err := owner.s.state.Remember(t.Context(), peer.lib); err != nil {
				t.Fatal(err)
			}
			params := map[string]any{"id": record, "plan_token": owner.review(map[string]any{"id": record}).PlanToken, "force": true}
			_, _, err := owner.s.RunOperation(t.Context(), "library.undo", mustJSON(t, params))
			if got := progress.ErrorCode(err); got != history.UndoSharedAudioCode {
				t.Fatalf("forced undo returned %q (%v), want undo_shared_audio", got, err)
			}
			params["dry_run"] = true
			delete(params, "plan_token")
			_, _, err = owner.s.RunOperation(t.Context(), "library.undo", mustJSON(t, params))
			if got := progress.ErrorCode(err); got != history.UndoSharedAudioCode {
				t.Fatalf("forced preview returned %q (%v), want undo_shared_audio", got, err)
			}
			peer.expect(1, owner.song, "c", tc.next, int64(tc.next))
			if got := owner.stored()[1].Int64; got != int64(tc.first) {
				t.Fatalf("refused undo changed owner's fileBytes to %d, want %d", got, tc.first)
			}
		})
	}
}

func TestAPIUndoOfTagAudioAllowsSafeRestores(t *testing.T) {
	for _, tc := range []struct {
		name   string
		shared bool
		size   int
	}{
		{name: "same-size restore of shared audio", shared: true, size: 100},
		{name: "different audio with the same filename", size: 160},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owner := newSizeAPI(t)
			peer := newSizeAPI(t)
			if tc.shared {
				peer.exec("UPDATE Track SET path=? WHERE id=1", owner.song)
			}
			if err := owner.s.state.Remember(t.Context(), peer.lib); err != nil {
				t.Fatal(err)
			}
			record := owner.write("1", "b", tc.size)
			owner.undo(map[string]any{"id": record})
			owner.matches("a", 100)
			peer.expect(1, peer.song, "a", 100, 100)
		})
	}
}

func assertReviewedFileSize(t *testing.T, review *history.UndoReview, from, to int64) {
	t.Helper()
	var sizes []history.FieldChange
	for _, change := range review.Changes {
		for _, field := range change.Fields {
			if field.Field == "fileBytes" {
				if change.TrackID != 1 {
					t.Fatalf("review sizes an unrelated track: %+v", change)
				}
				sizes = append(sizes, field)
			}
		}
	}
	if want := []history.FieldChange{{Field: "fileBytes", From: from, To: to}}; !reflect.DeepEqual(sizes, want) {
		t.Fatalf("reviewed sizes %+v, want %+v", sizes, want)
	}
}

func TestAPIUndoSizesATakeOnlyRowWhenItsAudioIsRestored(t *testing.T) {
	f := newSizeAPI(t)
	f.exec("INSERT INTO Track(id,title,path,fileBytes) VALUES(2,'Alias',?,100)", f.song)
	f.next = strings.Repeat("b", 100)
	edits := []map[string]any{{"identifier": "1", "title": "b"}, {"identifier": "2", "take": []string{"title"}}}
	review, _ := f.run("track.tags.edit", map[string]any{"edits": edits, "dry_run": true})
	result, record := f.run("track.tags.edit", map[string]any{"edits": edits, "plan_token": review.(*track.TagEditPlan).PlanToken})
	if r := result.(*track.TagEditResult); r.Succeeded != 1 || r.UpdatedTracks != 1 {
		t.Fatalf("edit %+v", r)
	}
	f.write("1", "c", 160)
	f.exec("UPDATE Track SET fileBytes=170 WHERE id=2")
	params := map[string]any{"id": record, "force": true}
	preview := f.review(params)
	want := map[int64]history.FieldChange{
		1: {Field: "fileBytes", From: int64(160), To: int64(100)},
		2: {Field: "fileBytes", From: int64(170), To: int64(100)},
	}
	if got := reviewedAudioSizes(preview); !reflect.DeepEqual(got, want) {
		t.Fatalf("reviewed sizes %+v, want %+v", got, want)
	}
	f.undo(params)
	f.expect(1, f.song, "a", 100, 100)
	f.expect(2, f.song, "a", 100, 100)
}

func TestAPIUndoSizesRowsThatReachTheRestoredAudio(t *testing.T) {
	f := newSizeAPI(t)
	record := f.write("1", "b", 100)
	f.write("1", "c", 160)
	if err := os.Symlink(f.song, filepath.Join(f.lib, "file-alias.mp3")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.lib, filepath.Join(f.lib, "directory-alias")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(f.song, filepath.Join(f.lib, "hard-link.mp3")); err != nil {
		t.Fatal(err)
	}
	aliases := []string{f.song, "song.mp3", "file-alias.mp3", "directory-alias/song.mp3", "hard-link.mp3"}
	for i, path := range aliases {
		f.exec("INSERT INTO Track(id,title,path,fileBytes) VALUES(?,'Alias',?,160)", i+2, path)
	}
	params := map[string]any{"id": record, "force": true}
	preview := f.review(params)
	want := map[int64]history.FieldChange{}
	for id := int64(1); id <= 5; id++ {
		want[id] = history.FieldChange{Field: "fileBytes", From: int64(160), To: int64(100)}
	}
	if got := reviewedAudioSizes(preview); !reflect.DeepEqual(got, want) {
		t.Fatalf("reviewed sizes %+v, want %+v", got, want)
	}
	keep := f.review(map[string]any{"id": record})
	if got := reviewedAudioSizes(keep); len(got) != 0 || keep.PlanToken != preview.PlanToken {
		t.Fatalf("keeping later audio changed alias sizes or review binding: %+v", got)
	}
	params["plan_token"] = keep.PlanToken
	_, undone := f.run("library.undo", params)
	for i, path := range aliases[:4] {
		if !filepath.IsAbs(path) {
			path = filepath.Join(f.lib, path)
		}
		f.expect(int64(i+2), path, "a", 100, 100)
	}
	f.expect(6, filepath.Join(f.lib, aliases[4]), "c", 160, 160)
	f.undo(map[string]any{"id": undone})
	f.expect(5, filepath.Join(f.lib, aliases[3]), "c", 160, 160)
	f.expect(6, filepath.Join(f.lib, aliases[4]), "c", 160, 160)
}

func reviewedAudioSizes(review *history.UndoReview) map[int64]history.FieldChange {
	sizes := map[int64]history.FieldChange{}
	for _, change := range review.Changes {
		for _, field := range change.Fields {
			if field.Field == "fileBytes" {
				sizes[change.TrackID] = field
			}
		}
	}
	return sizes
}

func TestAPIUndoSizeAliasesRespectTheVolumeCasing(t *testing.T) {
	f := newSizeAPI(t)
	record := f.write("1", "b", 160)
	upper := filepath.Join(f.lib, "SONG.MP3")
	_, err := os.Stat(upper)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	// A case-sensitive volume can have two real entries with the same
	// letters and inode. The one Undo does not replace keeps its bytes.
	if os.IsNotExist(err) {
		if err := os.Link(f.song, upper); err != nil {
			t.Fatal(err)
		}
	}
	f.exec("INSERT INTO Track(id,title,path,fileBytes) VALUES(2,'Alias',?,160)", upper)
	f.undo(map[string]any{"id": record})
	if err == nil {
		f.expect(2, upper, "a", 100, 100)
	} else {
		f.expect(2, upper, "b", 160, 160)
	}
}

func TestAPIUndoSizesADanglingAliasWhenItRestoresTheMissingAudio(t *testing.T) {
	f := newSizeAPI(t)
	record := f.write("1", "b", 160)
	alias := filepath.Join(f.lib, "alias.mp3")
	if err := os.Symlink(f.song, alias); err != nil {
		t.Fatal(err)
	}
	f.exec("INSERT INTO Track(id,title,path,fileBytes) VALUES(2,'Alias',?,160)", alias)
	if err := os.Remove(f.song); err != nil {
		t.Fatal(err)
	}
	f.undo(map[string]any{"id": record, "force": true})
	f.expect(2, alias, "a", 100, 100)
}

func TestAPIUndoSizesTheWritingRowWhenItNamesASymlink(t *testing.T) {
	f := newSizeAPI(t)
	record := f.write("1", "b", 160)
	alias := filepath.Join(f.lib, "alias.mp3")
	if err := os.Symlink(f.song, alias); err != nil {
		t.Fatal(err)
	}
	f.exec("UPDATE Track SET path=? WHERE id=1", alias)
	f.undo(map[string]any{"id": record})
	f.expect(1, alias, "a", 100, 100)
}

func TestAPIUndoRejectsARepointedAudioAliasAfterReview(t *testing.T) {
	for _, force := range []bool{false, true} {
		t.Run(map[bool]string{false: "keep", true: "force"}[force], func(t *testing.T) {
			f := newSizeAPI(t)
			record := f.write("1", "b", 160)
			other := filepath.Join(f.lib, "other.mp3")
			f.put(other, "b", 160)
			alias := filepath.Join(f.lib, "alias.mp3")
			if err := os.Symlink(f.song, alias); err != nil {
				t.Fatal(err)
			}
			f.exec("INSERT INTO Track(id,title,path,fileBytes) VALUES(2,'Alias',?,160)", alias)
			params := map[string]any{"id": record, "force": force}
			params["plan_token"] = f.review(params).PlanToken
			if err := os.Remove(alias); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(other, alias); err != nil {
				t.Fatal(err)
			}
			_, _, err := f.s.RunOperation(t.Context(), "library.undo", mustJSON(t, params))
			if progress.ErrorCode(err) != history.UndoPlanStaleCode {
				t.Fatalf("undo after the alias changed: %v", err)
			}
			f.expect(1, f.song, "b", 160, 160)
			f.expect(2, alias, "b", 160, 160)
		})
	}
}

func TestAPIUndoSizesAFileEvenWhenItsWriteLeftTheDatabaseIdentical(t *testing.T) {
	f := newSizeAPI(t)
	ctx := t.Context()
	d, err := db.Open(filepath.Join(f.lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	entry, err := history.Run(ctx, f.lib, "track.tags.update", history.ScopeCollection, []string{f.song}, func(ctx context.Context) error {
		tx, err := d.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := history.RecordTaggedAudio(ctx, tx, 1, f.song); err != nil {
			return err
		}
		f.put(f.song, "b", 100)
		return tx.Commit()
	})
	if err != nil {
		t.Fatal(err)
	}
	params := map[string]any{"id": entry.ID}
	f.exec("UPDATE Track SET fileBytes=160 WHERE id=1")
	preview := f.review(params)
	assertReviewedFileSize(t, preview, 160, 100)
	f.exec("UPDATE Track SET fileBytes=161 WHERE id=1")
	for _, force := range []bool{false, true} {
		_, _, err := f.s.RunOperation(ctx, "library.undo", mustJSON(t, map[string]any{"id": entry.ID, "plan_token": preview.PlanToken, "force": force}))
		if progress.ErrorCode(err) != history.UndoPlanStaleCode {
			t.Fatalf("force %v: %v", force, err)
		}
	}
	f.undo(params)
	f.matches("a", 100)
}

func TestAPIUndoAndRedoSizeTheKeptTagFile(t *testing.T) {
	f := newSizeAPI(t)
	write := f.write("1", "b", 130)
	f.put(f.song, "c", 160)
	params := map[string]any{"id": write}
	assertReviewedFileSize(t, f.review(params), 130, 160)
	undone := f.undo(params)
	f.matches("c", 160)
	f.undo(map[string]any{"id": undone})
	f.matches("c", 160)
}

func TestAPIUndoAndRedoSizeTheMovedTagFile(t *testing.T) {
	f := newSizeAPI(t)
	write := f.write("1", "b", 130)
	moved := filepath.Join(f.lib, "moved.mp3")
	f.run("track.move", map[string]any{"identifier": "1", "destination": moved})
	params := map[string]any{"id": write, "force": true}
	undone := f.undo(params)
	f.expect(1, f.song, "a", 100, 130)
	f.expect(1, moved, "b", 130, 130)
	f.undo(map[string]any{"id": undone})
	f.expect(1, moved, "b", 130, 130)
}

func TestAPIRedoSizesAFileWhenTheUndoDidNotChangeTheSize(t *testing.T) {
	f := newSizeAPI(t)
	undone := f.undo(map[string]any{"id": f.write("1", "b", 100)})
	f.exec("UPDATE Track SET fileBytes=160 WHERE id=1")
	f.undo(map[string]any{"id": undone})
	f.matches("b", 100)
}

func TestAPIUndoReviewBindsTheMovedTagFile(t *testing.T) {
	f := newSizeAPI(t)
	write := f.write("1", "b", 130)
	moved := filepath.Join(f.lib, "moved.mp3")
	f.run("track.move", map[string]any{"identifier": "1", "destination": moved})
	review := f.review(map[string]any{"id": write})
	f.put(moved, "c", 130)
	for _, force := range []bool{false, true} {
		_, _, err := f.s.RunOperation(t.Context(), "library.undo", mustJSON(t, map[string]any{"id": write, "plan_token": review.PlanToken, "force": force}))
		if progress.ErrorCode(err) != history.UndoPlanStaleCode {
			t.Fatalf("force %v: %v", force, err)
		}
	}
	params := map[string]any{"id": write}
	params["plan_token"] = f.review(params).PlanToken
	params["force"] = true
	f.run("library.undo", params)
	f.expect(1, moved, "c", 130, 130)
}
