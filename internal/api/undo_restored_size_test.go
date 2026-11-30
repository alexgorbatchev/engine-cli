package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/history"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/systemcheck"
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

func (f *sizeAPI) text(query string) string {
	f.t.Helper()
	d, err := db.Open(filepath.Join(f.lib, "Database2", "m.db"))
	if err != nil {
		f.t.Fatal(err)
	}
	defer d.Close()
	var value string
	if err := d.QueryRow(query).Scan(&value); err != nil {
		f.t.Fatal(err)
	}
	return value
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
			undone := f.undo(map[string]any{"id": first, "force": true})
			f.matches("a", 100)
			redone := f.undo(map[string]any{"id": undone})
			f.matches("c", later)
			f.undo(map[string]any{"id": redone})
			f.matches("a", 100)
		})
	}
}

// Every operation that writes file tags records the same way.
func TestAPIForcedUndoRestoresTheFileSizeOfEveryFileTagOperation(t *testing.T) {
	for operation, params := range map[string]map[string]any{
		"track.tags.update":   {"identifier": "1", "title": "b"},
		"track.artwork.embed": {"identifier": "1", "artwork": "cover.png"},
	} {
		t.Run(operation, func(t *testing.T) {
			f := newSizeAPI(t)
			f.next = strings.Repeat("b", 100)
			_, first := f.run(operation, params)
			f.write("1", "c", 160)
			f.run("library.undo", map[string]any{"id": first, "force": true})
			f.matches("a", 100)
		})
	}
}

// Audio outside the library folder is stored by its absolute path.
func TestAPIForcedUndoRestoresTheFileSizeOfExternalAudio(t *testing.T) {
	f := newSizeAPI(t)
	f.song = filepath.Join(t.TempDir(), "song.mp3")
	f.put(f.song, "a", 100)
	f.exec("UPDATE Track SET path=? WHERE id=1", filepath.Dir(f.song)+"/./song.mp3")
	first := f.write("1", "b", 100)
	f.write("1", "c", 160)
	f.undo(map[string]any{"id": first, "force": true})
	f.expect(1, f.song, "a", 100, 100)
}

// An outside change of the stored size alone conflicts with nothing the write
// recorded, so a plain undo restores the file under it.
func TestAPIPlainUndoRestoresTheFileSize(t *testing.T) {
	for _, size := range []int{100, 130, 60} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			f := newSizeAPI(t)
			record := f.write("1", "b", size)
			if size == 100 {
				f.exec("UPDATE Track SET fileBytes=160 WHERE id=1")
			}
			_, undone := f.run("library.undo", map[string]any{"id": record})
			f.matches("a", 100)
			if size == 100 {
				return
			}
			f.run("library.undo", map[string]any{"id": undone})
			f.matches("b", size)
		})
	}
}

// A reviewed undo keeps a row a later change touched, or the person excluded,
// but still restores the file. The size is the row's only planned value.
func TestAPIReviewedUndoPlansTheFileSizeOfAKeptRow(t *testing.T) {
	const entity = `Track:["SQLITE_INTEGER:1"]`
	for name, exclude := range map[string][]string{"later title": nil, "excluded row": {entity}, "excluded size": {entity + "#fileBytes", entity + "#title"}} {
		t.Run(name, func(t *testing.T) {
			f := newSizeAPI(t)
			first := f.write("1", "b", 130)
			title := "b"
			if exclude == nil {
				title = "Later title"
				f.run("track.update", map[string]any{"identifier": "1", "title": title})
			}
			params := map[string]any{"id": first}
			if exclude != nil {
				params["exclude"] = exclude
			}
			review := f.review(params)
			if len(review.Changes) != 1 || review.Changes[0].Entity != entity {
				t.Fatalf("review %+v", review)
			}
			want := []history.FieldChange{{Field: "fileBytes", From: int64(130), To: int64(100)}}
			if got := review.Changes[0].Fields; !reflect.DeepEqual(got, want) {
				t.Fatalf("planned %+v, want %+v", got, want)
			}
			f.undo(params)
			f.matches("a", 100)
			if kept := f.text("SELECT title FROM Track WHERE id=1"); kept != title {
				t.Fatalf("title %q, want %q kept", kept, title)
			}
		})
	}
}

// The review's token authorizes Undo anyway, and a size that changed after the
// review makes both stale.
func TestAPIUndoTokenBindsTheStoredFileSize(t *testing.T) {
	f := newSizeAPI(t)
	first := f.write("1", "b", 100)
	f.write("1", "c", 160)
	kept, forced := f.review(map[string]any{"id": first}), f.review(map[string]any{"id": first, "force": true})
	if kept.PlanToken != forced.PlanToken {
		t.Fatalf("tokens differ: %s %s", kept.PlanToken, forced.PlanToken)
	}
	f.exec("UPDATE Track SET fileBytes=161 WHERE id=1")
	for _, force := range []bool{false, true} {
		_, _, err := f.s.RunOperation(t.Context(), "library.undo", mustJSON(t, map[string]any{"id": first, "plan_token": kept.PlanToken, "force": force}))
		if progress.ErrorCode(err) != history.UndoPlanStaleCode {
			t.Fatalf("force %v: %v", force, err)
		}
	}
	f.expect(1, f.song, "c", 160, 161)
}

// Grouped records each size their own track, also when an older record of the
// group would put another size back.
func TestAPIGroupedUndoRestoresTheFileSizes(t *testing.T) {
	f := newSizeAPI(t)
	other := filepath.Join(f.lib, "other.mp3")
	f.put(other, "x", 70)
	f.exec("INSERT INTO Track(id,title,path,fileBytes) VALUES(2,'Other','other.mp3',70)")
	f.exec("UPDATE Track SET fileBytes=55 WHERE id=1")
	refreshed, err := history.Run(t.Context(), f.lib, "library.refresh", history.ScopeCollection, nil, func(context.Context) error {
		f.exec("UPDATE Track SET fileBytes=100 WHERE id=1")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	first := f.write("1", "b", 100)
	second := f.write("2", "y", 70)
	f.write("1", "c", 160)
	f.write("2", "z", 90)
	f.undo(map[string]any{"ids": []string{refreshed.ID, first, second}, "force": true})
	f.matches("a", 100)
	f.expect(2, other, "x", 70, 70)
}

// One record wrote two files. The one edited outside Engine since stays as it
// is, and its row as main plans it.
func TestAPIUndoSizesOnlyTheFilesItRestores(t *testing.T) {
	f := newSizeAPI(t)
	other := filepath.Join(f.lib, "other.mp3")
	f.put(other, "a", 100)
	f.exec("INSERT INTO Track(id,title,path,fileBytes) VALUES(2,'Other','other.mp3',100)")
	f.next = strings.Repeat("b", 100)
	_, record := f.run("track.tags.update", map[string]any{"identifiers": []string{"1", "2"}, "title": "b"})
	f.exec("UPDATE Track SET fileBytes=160")
	f.put(other, "e", 150)
	f.undo(map[string]any{"id": record})
	f.expect(1, f.song, "a", 100, 100)
	f.expect(2, other, "e", 150, 160)
}

// NULL and zero are unknown sizes, and stay exactly what they are.
func TestAPIUndoLeavesUnknownFileSizes(t *testing.T) {
	for name, unknown := range map[string]sql.NullInt64{"null": {}, "zero": {Valid: true}} {
		t.Run(name, func(t *testing.T) {
			f := newSizeAPI(t)
			first := f.write("1", "b", 100)
			f.exec("UPDATE Track SET fileBytes=? WHERE id=1", unknown)
			f.run("library.undo", map[string]any{"id": first, "force": true})
			if got := f.stored()[1]; got != unknown {
				t.Fatalf("fileBytes %v, want %v", got, unknown)
			}
		})
	}
}

// A corrected size is no track edit: no trigger fires, and all survive.
func TestAPIUndoSizeFiresNoTrigger(t *testing.T) {
	f := newSizeAPI(t)
	f.exec("CREATE TRIGGER sized AFTER UPDATE OF fileBytes ON Track WHEN NEW.fileBytes=100 AND OLD.fileBytes=160 BEGIN UPDATE Track SET comment='fired' WHERE id=NEW.id; END")
	first := f.write("1", "b", 100)
	f.write("1", "c", 160)
	f.undo(map[string]any{"id": first, "force": true})
	f.matches("a", 100)
	if got := f.text("SELECT (SELECT count(*) FROM sqlite_schema WHERE name='sized')||' '||(SELECT count(*) FROM Track WHERE comment='fired')"); got != "1 0" {
		t.Fatalf("triggers and rows fired: %s", got)
	}
}

func TestAPIUndoSizeRefusesWhileDesktopRuns(t *testing.T) {
	f := newSizeAPI(t)
	first := f.write("1", "b", 100)
	f.write("1", "c", 160)
	params := map[string]any{"id": first, "force": true}
	params["plan_token"] = f.review(params).PlanToken
	closed := f.s.config.CheckSystem
	f.s.config.CheckSystem = func(context.Context, []string) (*systemcheck.Report, error) {
		return &systemcheck.Report{Checks: map[string]systemcheck.Result{systemcheck.EngineDesktop: {Status: "ok", Running: new(true)}}}, nil
	}
	if _, _, err := f.s.RunOperation(t.Context(), "library.undo", mustJSON(t, params)); err == nil {
		t.Fatal("undo ran while Desktop was running")
	}
	f.matches("c", 160)
	f.s.config.CheckSystem = closed
	f.run("library.undo", params)
	f.matches("a", 100)
}

// Rows the record did not write keep their sizes, whatever file they reach.
func TestAPIUndoSizesNoOtherRow(t *testing.T) {
	f := newSizeAPI(t)
	if err := os.Symlink(f.song, filepath.Join(f.lib, "alias.mp3")); err != nil {
		t.Fatal(err)
	}
	f.exec("INSERT INTO Track(id,title,path,fileBytes) VALUES(2,'Link','alias.mp3',160),(3,'Case','SONG.mp3',160),(4,'Spelling',?,160),(5,'In step',?,100)", f.song, f.lib+"/./song.mp3")
	first := f.write("1", "b", 100)
	f.write("1", "c", 160)
	f.undo(map[string]any{"id": first, "force": true})
	f.expect(1, f.song, "a", 100, 100)
	want := map[int64]sql.NullInt64{1: {Int64: 100, Valid: true}, 2: {Int64: 160, Valid: true}, 3: {Int64: 160, Valid: true}, 4: {Int64: 160, Valid: true}, 5: {Int64: 100, Valid: true}}
	if got := f.stored(); !reflect.DeepEqual(got, want) {
		t.Fatalf("fileBytes %v, want %v", got, want)
	}
}

// One edit writes track 1's file and copies that file's title into track 2, a
// second row of the same file. Only the row the record identifies as written is
// sized; when it identifies none, both rows keep main's values.
func TestAPIUndoSizesNoRowThatOnlyTookTrackInfo(t *testing.T) {
	tests := map[string]struct {
		written int
		// alias is track 2's stored size, at the edit and after it.
		alias, aliasLater int64
		// later replaces the written file: through Engine, outside it, or not.
		later         string
		force         bool
		want, wantTwo int64
	}{
		"same-size write":                      {written: 100, alias: 160, aliasLater: 160, later: "engine", force: true, want: 100, wantTwo: 160},
		"larger write":                         {written: 130, alias: 100, aliasLater: 170, later: "engine", force: true, want: 100, wantTwo: 170},
		"plain undo":                           {written: 100, alias: 160, aliasLater: 160, want: 100, wantTwo: 160},
		"both rows store the written size":     {written: 100, alias: 100, aliasLater: 170, later: "engine", force: true, want: 160, wantTwo: 170},
		"the written size is not stored":       {written: 100, alias: 160, aliasLater: 160, later: "outside", force: true, want: 160, wantTwo: 160},
		"larger write, its size is not stored": {written: 130, alias: 160, aliasLater: 170, later: "outside", force: true, want: 100, wantTwo: 170},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			f := newSizeAPI(t)
			f.exec("INSERT INTO Track(id,title,path,fileBytes) VALUES(2,'Alias',?,?)", f.song, test.alias)
			f.next = strings.Repeat("b", test.written)
			edits := []map[string]any{{"identifier": "1", "title": "b"}, {"identifier": "2", "take": []string{"title"}}}
			review, _ := f.run("track.tags.edit", map[string]any{"edits": edits, "dry_run": true})
			result, record := f.run("track.tags.edit", map[string]any{"edits": edits, "plan_token": review.(*track.TagEditPlan).PlanToken})
			if r := result.(*track.TagEditResult); r.Succeeded != 1 || r.UpdatedTracks != 1 || f.text("SELECT title FROM Track WHERE id=2") != "a" {
				t.Fatalf("edit %+v", r)
			}
			switch test.later {
			case "engine":
				f.write("1", "c", 160)
			case "outside":
				f.put(f.song, "c", 160)
			}
			f.exec("UPDATE Track SET fileBytes=CASE id WHEN 1 THEN 160 ELSE ? END WHERE id IN (1,2)", test.aliasLater)
			params := map[string]any{"id": record, "force": test.force}
			for _, change := range f.review(params).Changes {
				if change.TrackID == 2 && slices.ContainsFunc(change.Fields, func(field history.FieldChange) bool { return field.Field == "fileBytes" }) {
					t.Fatalf("review plans track 2's size: %+v", change)
				}
			}
			f.undo(params)
			f.expect(1, f.song, "a", 100, test.want)
			f.expect(2, f.song, "a", 100, test.wantTwo)
			if title := f.text("SELECT title FROM Track WHERE id=2"); title != "Alias" {
				t.Fatalf("track 2 title %q", title)
			}
		})
	}
}

// With one changed row for the file, the record identifies it even when the
// file was replaced outside Engine and its written size is no longer stored.
func TestAPIForcedUndoAfterAnOutsideEditRestoresTheFileSize(t *testing.T) {
	f := newSizeAPI(t)
	record := f.write("1", "b", 100)
	f.put(f.song, "c", 160)
	f.exec("UPDATE Track SET fileBytes=160 WHERE id=1")
	f.undo(map[string]any{"id": record, "force": true})
	f.matches("a", 100)
}

// The other file tags operations copy no track info, so every row they changed
// for the file was written.
func TestAPIUndoSizesEveryRowAFileTagUpdateWrote(t *testing.T) {
	f := newSizeAPI(t)
	f.exec("INSERT INTO Track(id,title,path,fileBytes) VALUES(2,'Alias',?,100)", f.song)
	f.next = strings.Repeat("b", 100)
	_, record := f.run("track.tags.update", map[string]any{"identifiers": []string{"1", "2"}, "title": "b"})
	f.write("1", "c", 160)
	f.exec("UPDATE Track SET fileBytes=160")
	f.undo(map[string]any{"id": record, "force": true})
	f.expect(2, f.song, "a", 100, 100)
	f.matches("a", 100)
}

// Unchanged behavior: the track's audio moved after the write, so the undo
// restores a file the track no longer uses.
func TestAPIUndoLeavesTheSizeOfAMovedTrack(t *testing.T) {
	f := newSizeAPI(t)
	first := f.write("1", "b", 100)
	f.write("1", "c", 160)
	moved := filepath.Join(f.lib, "moved.mp3")
	f.run("track.move", map[string]any{"identifier": "1", "destination": moved})
	f.run("library.undo", map[string]any{"id": first, "force": true})
	f.expect(1, moved, "c", 160, 160)
	f.expect(1, f.song, "a", 100, 160)
}

// Unchanged behavior: the inverse of a write that changed the size still puts
// the earlier size on the moved track's row.
func TestAPIUndoRestoresTheRecordedSizeOfAMovedTrack(t *testing.T) {
	f := newSizeAPI(t)
	first := f.write("1", "b", 130)
	moved := filepath.Join(f.lib, "moved.mp3")
	f.run("track.move", map[string]any{"identifier": "1", "destination": moved})
	f.run("library.undo", map[string]any{"id": first, "force": true})
	f.expect(1, moved, "b", 130, 100)
}

// Unchanged behavior: an undo that keeps an outside edit of the file restores
// the row alone, and Redo reverses just that.
func TestAPIUndoThatKeepsAFileAndItsRedoLeaveTheSizeToTheRow(t *testing.T) {
	f := newSizeAPI(t)
	first := f.write("1", "b", 130)
	f.put(f.song, "c", 160)
	undone := f.undo(map[string]any{"id": first})
	f.expect(1, f.song, "c", 160, 100)
	f.undo(map[string]any{"id": undone})
	f.expect(1, f.song, "c", 160, 130)
}

// Unchanged behavior: Redo restores only the values its undo changed.
func TestAPIRedoLeavesASizeItsUndoDidNotChange(t *testing.T) {
	f := newSizeAPI(t)
	_, undone := f.run("library.undo", map[string]any{"id": f.write("1", "b", 100)})
	f.exec("UPDATE Track SET fileBytes=160 WHERE id=1")
	f.run("library.undo", map[string]any{"id": undone})
	f.expect(1, f.song, "b", 100, 160)
}

// Unchanged behavior: another library that uses the same file keeps its size.
func TestAPIUndoLeavesTheSizeInAnotherLibrary(t *testing.T) {
	f := newSizeAPI(t)
	other := &sizeAPI{t: t, lib: t.TempDir()}
	if err := os.Mkdir(filepath.Join(other.lib, "Database2"), 0o700); err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(filepath.Join(other.lib, "Database2", "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(db.InitSchema(t.Context(), d), d.Close()); err != nil {
		t.Fatal(err)
	}
	other.exec("INSERT INTO Track(id,title,path,fileBytes) VALUES(1,'Shared',?,160)", f.song)
	first := f.write("1", "b", 100)
	f.write("1", "c", 160)
	f.undo(map[string]any{"id": first, "force": true})
	f.matches("a", 100)
	other.expect(1, f.song, "a", 100, 160)
}

// Unchanged behavior: a file tagged outside the collection and imported since
// keeps the size it was imported with, alone and beside a collection record.
func TestAPIUndoLeavesTheSizeOfALaterImport(t *testing.T) {
	for _, grouped := range []bool{false, true} {
		t.Run(fmt.Sprintf("grouped %v", grouped), func(t *testing.T) {
			f := newSizeAPI(t)
			other := filepath.Join(t.TempDir(), "other.mp3")
			f.put(other, "a", 100)
			f.next = strings.Repeat("b", 130)
			_, record := f.run("track.tags.update", map[string]any{"path": other, "title": "b"})
			f.exec("INSERT INTO Track(id,title,path,fileBytes) VALUES(2,'Imported',?,130)", other)
			ids := []string{record}
			if grouped {
				_, edited := f.run("track.update", map[string]any{"identifier": "1", "genre": "House"})
				ids = append(ids, edited)
			}
			f.undo(map[string]any{"ids": ids})
			f.expect(2, other, "a", 100, 130)
		})
	}
}
