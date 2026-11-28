package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

// These tests store a file's embedded tags as JSON, padded to a chosen size,
// so readJSONTags can read them back from the file and its saved copies.

func writeJSONTags(t *testing.T, path string, tags map[string]string, size int) {
	t.Helper()
	data, err := json.Marshal(tags)
	if err != nil {
		t.Fatal(err)
	}
	if pad := size - len(data); pad > 0 {
		data = append(data, []byte(strings.Repeat(" ", pad))...)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readJSONTags(_ context.Context, path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	tags := map[string]string{}
	return tags, json.Unmarshal([]byte(strings.TrimSpace(string(data))), &tags)
}

func failingTags(context.Context, string) (map[string]string, error) {
	return nil, errors.New("probe failed")
}

// tagWrite records one Engine write of a file's tags, as track.tags.edit does.
func tagWrite(t *testing.T, lib, file string, tags map[string]string, size int, fields ...FieldChange) *Entry {
	t.Helper()
	e, err := Run(t.Context(), lib, fileTagsOperation, ScopeCollection, []string{file}, func(ctx context.Context) error {
		writeJSONTags(t, file, tags, size)
		return RecordFileChange(ctx, FileChange{Path: file, TrackID: 1, Title: "Original", Fields: fields})
	})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func fileBytesFixture(t *testing.T) (string, *sql.DB, string) {
	t.Helper()
	lib, d, file := fixture(t)
	if _, err := d.Exec("ALTER TABLE Track ADD COLUMN fileBytes INTEGER; ALTER TABLE Track ADD COLUMN artist TEXT; ALTER TABLE Track ADD COLUMN album TEXT; ALTER TABLE Track ADD COLUMN comment TEXT; ALTER TABLE Track ADD COLUMN lastEditTime TEXT; UPDATE Track SET fileBytes=100, artist='Artist0', album='Album0', comment='', lastEditTime='t0'"); err != nil {
		t.Fatal(err)
	}
	writeJSONTags(t, file, map[string]string{"title": "A"}, 100)
	return lib, d, file
}

func trackRow(t *testing.T, d *sql.DB) (fileBytes int64, artist, album, comment string) {
	t.Helper()
	if err := d.QueryRow("SELECT fileBytes, artist, album, comment FROM Track WHERE id=1").Scan(&fileBytes, &artist, &album, &comment); err != nil {
		t.Fatal(err)
	}
	return
}

func TestForcedUndoRecordsTheValuesItRestoredForRedo(t *testing.T) {
	ctx := t.Context()
	lib, d, file := fileBytesFixture(t)
	first := tagWrite(t, lib, file, map[string]string{"title": "B"}, 100, FieldChange{Field: "title", From: "A", To: "B"})
	tagWrite(t, lib, file, map[string]string{"title": "C", "comment": "Late"}, 100,
		FieldChange{Field: "title", From: "B", To: "C"}, FieldChange{Field: "comment", From: "", To: "Late"})

	review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{first.ID}})
	if err != nil {
		t.Fatal(err)
	}
	wantRestores := []FieldChange{{Field: "title", From: "C", To: "A"}, {Field: "comment", From: "Late", To: ""}}
	if len(review.Conflicts) != 1 || !slices.Equal(review.Conflicts[0].Restores, wantRestores) || review.Conflicts[0].FieldsUnknown {
		t.Fatalf("conflicts=%+v", review.Conflicts)
	}
	undone, err := Undo(ctx, lib, first.ID, UndoOptions{Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(undone.FileChanges) != 1 || !slices.Equal(undone.FileChanges[0].Fields, wantRestores) || undone.FileChanges[0].FieldsUnknown {
		t.Fatalf("forced undo recorded %+v", undone.FileChanges)
	}
	redo, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{undone.ID}})
	if err != nil {
		t.Fatal(err)
	}
	wantRedo := []FieldChange{{Field: "title", From: "A", To: "C"}, {Field: "comment", From: "", To: "Late"}}
	if len(redo.Files) != 1 || !slices.Equal(redo.Files[0].Fields, wantRedo) || redo.Files[0].FieldsUnknown || len(redo.Conflicts) != 0 {
		t.Fatalf("redo files=%+v conflicts=%+v", redo.Files, redo.Conflicts)
	}
	_ = d
}

func TestForcedUndoRecordsUnreadableValuesAsUnknown(t *testing.T) {
	ctx := t.Context()
	lib, _, file := fileBytesFixture(t)
	first := tagWrite(t, lib, file, map[string]string{"title": "B"}, 100, FieldChange{Field: "title", From: "A", To: "B"})
	writeJSONTags(t, file, map[string]string{"title": "Outside"}, 100)
	undone, err := Undo(ctx, lib, first.ID, UndoOptions{Force: true, ReadFileTags: failingTags})
	if err != nil {
		t.Fatal(err)
	}
	if len(undone.FileChanges) != 1 || !undone.FileChanges[0].FieldsUnknown || len(undone.FileChanges[0].Fields) != 0 {
		t.Fatalf("forced undo recorded %+v", undone.FileChanges)
	}
	// Redo with nothing changed since names no values and says they are unknown.
	redo, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{undone.ID}, ReadFileTags: failingTags})
	if err != nil {
		t.Fatal(err)
	}
	if len(redo.Files) != 1 || !redo.Files[0].FieldsUnknown || len(redo.Files[0].Fields) != 0 {
		t.Fatalf("redo files=%+v", redo.Files)
	}
	// A later Engine write starts from the bytes the Undo left, so its own
	// record continues the chain; the unknown Undo values still are not known.
	tagWrite(t, lib, file, map[string]string{"title": "A", "genre": "House"}, 100, FieldChange{Field: "genre", From: "", To: "House"})
	conflicted, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{undone.ID}, ReadFileTags: failingTags})
	if err != nil {
		t.Fatal(err)
	}
	if len(conflicted.Conflicts) != 1 || !conflicted.Conflicts[0].FieldsUnknown || len(conflicted.Conflicts[0].Restores) != 0 || len(conflicted.Conflicts[0].Fields) != 0 {
		t.Fatalf("conflicted redo=%+v", conflicted.Conflicts)
	}
	// Once the files can be read, Redo names every value it restores.
	readable, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{undone.ID}, ReadFileTags: readJSONTags})
	if err != nil {
		t.Fatal(err)
	}
	if len(readable.Conflicts) != 1 || readable.Conflicts[0].FieldsUnknown ||
		!slices.Equal(readable.Conflicts[0].Restores, []FieldChange{{Field: "title", From: "A", To: "Outside"}, {Field: "genre", From: "House", To: ""}}) ||
		!slices.Equal(readable.Conflicts[0].Fields, []FieldChange{{Field: "genre", From: "", To: "House"}}) {
		t.Fatalf("readable redo=%+v", readable.Conflicts)
	}
}

func TestFileConflictChecksTheHistoryChain(t *testing.T) {
	t.Run("an outside edit between two Engine writes", func(t *testing.T) {
		ctx := t.Context()
		lib, _, file := fileBytesFixture(t)
		first := tagWrite(t, lib, file, map[string]string{"title": "B"}, 100, FieldChange{Field: "title", From: "A", To: "B"})
		writeJSONTags(t, file, map[string]string{"title": "B", "artist": "Outside"}, 100)
		tagWrite(t, lib, file, map[string]string{"title": "B", "artist": "Outside", "genre": "House"}, 100, FieldChange{Field: "genre", From: "", To: "House"})
		review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{first.ID}, ReadFileTags: readJSONTags})
		if err != nil {
			t.Fatal(err)
		}
		want := []FieldChange{{Field: "title", From: "B", To: "A"}, {Field: "artist", From: "Outside", To: ""}, {Field: "genre", From: "House", To: ""}}
		if len(review.Conflicts) != 1 || !slices.Equal(review.Conflicts[0].Restores, want) {
			t.Fatalf("conflicts=%+v", review.Conflicts)
		}
		undone, err := Undo(ctx, lib, first.ID, UndoOptions{Force: true, ReadFileTags: readJSONTags})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(undone.FileChanges[0].Fields, want) {
			t.Fatalf("recorded %+v", undone.FileChanges)
		}
	})
	t.Run("recorded values that do not continue", func(t *testing.T) {
		ctx := t.Context()
		lib, _, file := fileBytesFixture(t)
		first := tagWrite(t, lib, file, map[string]string{"title": "B"}, 100, FieldChange{Field: "title", From: "A", To: "B"})
		// The second record claims to start from another title than the first
		// left, so its values are not trusted and the file is read instead.
		tagWrite(t, lib, file, map[string]string{"title": "E"}, 100, FieldChange{Field: "title", From: "C", To: "D"})
		review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{first.ID}, ReadFileTags: readJSONTags})
		if err != nil {
			t.Fatal(err)
		}
		if len(review.Conflicts) != 1 || !slices.Equal(review.Conflicts[0].Restores, []FieldChange{{Field: "title", From: "E", To: "A"}}) {
			t.Fatalf("conflicts=%+v", review.Conflicts)
		}
	})
	t.Run("legacy records without values", func(t *testing.T) {
		ctx := t.Context()
		lib, _, file := fileBytesFixture(t)
		first, err := Run(ctx, lib, fileTagsOperation, ScopeCollection, []string{file}, func(context.Context) error {
			writeJSONTags(t, file, map[string]string{"title": "B"}, 100)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		tagWrite(t, lib, file, map[string]string{"title": "C"}, 100, FieldChange{Field: "title", From: "B", To: "C"})
		unreadable, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{first.ID}, ReadFileTags: failingTags})
		if err != nil {
			t.Fatal(err)
		}
		if len(unreadable.Conflicts) != 1 || !unreadable.Conflicts[0].FieldsUnknown || len(unreadable.Conflicts[0].Restores) != 0 {
			t.Fatalf("unreadable=%+v", unreadable.Conflicts)
		}
		// The later write preserved the bytes the legacy record left, so what it wrote is read from them.
		readable, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{first.ID}, ReadFileTags: readJSONTags})
		if err != nil {
			t.Fatal(err)
		}
		if len(readable.Conflicts) != 1 || readable.Conflicts[0].FieldsUnknown ||
			!slices.Equal(readable.Conflicts[0].Fields, []FieldChange{{Field: "title", From: "B", To: "C"}}) ||
			!slices.Equal(readable.Conflicts[0].Restores, []FieldChange{{Field: "title", From: "C", To: "A"}}) {
			t.Fatalf("readable=%+v", readable.Conflicts)
		}
	})
}

func TestUndoSetsFileBytesToTheFileItLeaves(t *testing.T) {
	t.Run("a same-size write undone after a later write changed the size", func(t *testing.T) {
		ctx := t.Context()
		lib, d, file := fileBytesFixture(t)
		first := tagWrite(t, lib, file, map[string]string{"title": "B"}, 100, FieldChange{Field: "title", From: "A", To: "B"})
		_, err := Run(ctx, lib, fileTagsOperation, ScopeCollection, []string{file}, func(ctx context.Context) error {
			writeJSONTags(t, file, map[string]string{"title": "B", "comment": "Long"}, 160)
			if _, err := d.Exec("UPDATE Track SET fileBytes=160 WHERE id=1"); err != nil {
				return err
			}
			return RecordFileChange(ctx, FileChange{Path: file, TrackID: 1, Fields: []FieldChange{{Field: "comment", From: "", To: "Long"}}})
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Undo(ctx, lib, first.ID, UndoOptions{Force: true, ReadFileTags: readJSONTags}); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		if size, _, _, _ := trackRow(t, d); info.Size() != 100 || size != 100 {
			t.Fatalf("file %d bytes, track fileBytes %d", info.Size(), size)
		}
	})
	t.Run("Undo anyway with the token of the review that kept the later file", func(t *testing.T) {
		ctx := t.Context()
		lib, d, file := fileBytesFixture(t)
		first := tagWrite(t, lib, file, map[string]string{"title": "B"}, 100, FieldChange{Field: "title", From: "A", To: "B"})
		_, err := Run(ctx, lib, fileTagsOperation, ScopeCollection, []string{file}, func(ctx context.Context) error {
			writeJSONTags(t, file, map[string]string{"title": "B", "comment": "Long"}, 160)
			if _, err := d.Exec("UPDATE Track SET fileBytes=160 WHERE id=1"); err != nil {
				return err
			}
			return RecordFileChange(ctx, FileChange{Path: file, TrackID: 1, Fields: []FieldChange{{Field: "comment", From: "", To: "Long"}}})
		})
		if err != nil {
			t.Fatal(err)
		}
		review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{first.ID}, ReadFileTags: readJSONTags})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Undo(ctx, lib, first.ID, UndoOptions{Force: true, PlanToken: review.PlanToken, ReadFileTags: readJSONTags}); err != nil {
			t.Fatal(err)
		}
		if size, _, _, _ := trackRow(t, d); size != 100 {
			t.Fatalf("fileBytes %d", size)
		}
	})
	t.Run("an embedded-only write that changed the size", func(t *testing.T) {
		ctx := t.Context()
		lib, d, file := fileBytesFixture(t)
		first, err := Run(ctx, lib, fileTagsOperation, ScopeCollection, []string{file}, func(ctx context.Context) error {
			writeJSONTags(t, file, map[string]string{"title": "B"}, 120)
			if _, err := d.Exec("UPDATE Track SET fileBytes=120 WHERE id=1"); err != nil {
				return err
			}
			return RecordFileChange(ctx, FileChange{Path: file, TrackID: 1, Fields: []FieldChange{{Field: "title", From: "A", To: "B"}}})
		})
		if err != nil {
			t.Fatal(err)
		}
		// Only a bookkeeping column changes: no listed row, and not a
		// database-wide restore.
		review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{first.ID}})
		if err != nil {
			t.Fatal(err)
		}
		if review.DatabaseWide || len(review.Changes) != 0 || len(review.Files) != 1 {
			t.Fatalf("database wide %v changes %+v files %+v", review.DatabaseWide, review.Changes, review.Files)
		}
		if _, err := Undo(ctx, lib, first.ID, UndoOptions{PlanToken: review.PlanToken}); err != nil {
			t.Fatal(err)
		}
		if size, _, _, _ := trackRow(t, d); size != 100 {
			t.Fatalf("fileBytes %d", size)
		}
	})
	t.Run("a kept file keeps its size", func(t *testing.T) {
		ctx := t.Context()
		lib, d, file := fileBytesFixture(t)
		first, err := Run(ctx, lib, fileTagsOperation, ScopeCollection, []string{file}, func(ctx context.Context) error {
			writeJSONTags(t, file, map[string]string{"title": "B"}, 120)
			if _, err := d.Exec("UPDATE Track SET fileBytes=120, album='Taken', lastEditTime='t1' WHERE id=1"); err != nil {
				return err
			}
			return RecordFileChange(ctx, FileChange{Path: file, TrackID: 1, Fields: []FieldChange{{Field: "title", From: "A", To: "B"}}})
		})
		if err != nil {
			t.Fatal(err)
		}
		// Another application rewrites the file at the size Engine recorded.
		writeJSONTags(t, file, map[string]string{"title": "Outside"}, 120)
		if _, err := Undo(ctx, lib, first.ID, UndoOptions{KeepLater: true}); err != nil {
			t.Fatal(err)
		}
		if size, _, album, _ := trackRow(t, d); size != 120 || album != "Album0" {
			t.Fatalf("fileBytes %d album %q", size, album)
		}
	})
}

func TestUndoOfFileTagsKeepsLaterTrackInfoAndRestoresTakenValues(t *testing.T) {
	for _, force := range []bool{false, true} {
		t.Run(map[bool]string{false: "reviewed", true: "forced"}[force], func(t *testing.T) {
			ctx := t.Context()
			lib, d, file := fileBytesFixture(t)
			// One reviewed write: Genre into the file, Artist and Album taken from it.
			first, err := Run(ctx, lib, fileTagsOperation, ScopeCollection, []string{file}, func(ctx context.Context) error {
				writeJSONTags(t, file, map[string]string{"title": "A", "genre": "House"}, 120)
				if _, err := d.Exec("UPDATE Track SET fileBytes=120, artist='Taken artist', album='Taken album', lastEditTime='t1' WHERE id=1"); err != nil {
					return err
				}
				return RecordFileChange(ctx, FileChange{Path: file, TrackID: 1, Fields: []FieldChange{{Field: "genre", From: "", To: "House"}}})
			})
			if err != nil {
				t.Fatal(err)
			}
			// Track info changes Artist; a later file write changes the size.
			if _, err := Run(ctx, lib, "track.update", ScopeCollection, nil, func(context.Context) error {
				_, err := d.Exec("UPDATE Track SET artist='Edited', lastEditTime='t2' WHERE id=1")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := Run(ctx, lib, fileTagsOperation, ScopeCollection, []string{file}, func(ctx context.Context) error {
				writeJSONTags(t, file, map[string]string{"title": "A", "genre": "House", "comment": "x"}, 150)
				if _, err := d.Exec("UPDATE Track SET fileBytes=150 WHERE id=1"); err != nil {
					return err
				}
				return RecordFileChange(ctx, FileChange{Path: file, TrackID: 1, Fields: []FieldChange{{Field: "comment", From: "", To: "x"}}})
			}); err != nil {
				t.Fatal(err)
			}
			review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{first.ID}, ReadFileTags: readJSONTags})
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range review.Conflicts {
				if c.Kind == "row" {
					t.Fatalf("later track info reported as a conflict: %+v", c)
				}
			}
			if len(review.Changes) != 1 || !slices.Equal(review.Changes[0].Fields, []FieldChange{{Field: "album", From: "Taken album", To: "Album0"}}) {
				t.Fatalf("changes=%+v", review.Changes)
			}
			opts := UndoOptions{PlanToken: review.PlanToken, ReadFileTags: readJSONTags}
			if force {
				opts = UndoOptions{Force: true, ReadFileTags: readJSONTags}
			}
			if _, err := Undo(ctx, lib, first.ID, opts); err != nil {
				t.Fatal(err)
			}
			size, artist, album, _ := trackRow(t, d)
			info, err := os.Stat(file)
			if err != nil {
				t.Fatal(err)
			}
			wantSize := int64(150)
			if force {
				wantSize = 100
			}
			if artist != "Edited" || album != "Album0" || size != wantSize || info.Size() != wantSize {
				t.Fatalf("artist %q album %q fileBytes %d file %d", artist, album, size, info.Size())
			}
		})
	}
}

// trackUpdate records one Track info save.
func trackUpdate(t *testing.T, lib string, d *sql.DB, set string) *Entry {
	t.Helper()
	e, err := Run(t.Context(), lib, "track.update", ScopeCollection, nil, func(context.Context) error {
		_, err := d.Exec("UPDATE Track SET " + set + " WHERE id=1")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestUndoOfFileTagsKeepsALaterSaveOfTheTakenValue(t *testing.T) {
	ctx := t.Context()
	lib, d, file := fileBytesFixture(t)
	// Take writes Artist B and Album; Track info sets Artist C, then B again.
	first, err := Run(ctx, lib, fileTagsOperation, ScopeCollection, []string{file}, func(ctx context.Context) error {
		writeJSONTags(t, file, map[string]string{"title": "A", "genre": "House"}, 100)
		if _, err := d.Exec("UPDATE Track SET artist='B', album='Taken album', lastEditTime='t1' WHERE id=1"); err != nil {
			return err
		}
		return RecordFileChange(ctx, FileChange{Path: file, TrackID: 1, Fields: []FieldChange{{Field: "genre", From: "", To: "House"}}})
	})
	if err != nil {
		t.Fatal(err)
	}
	trackUpdate(t, lib, d, "artist='C', lastEditTime='t2'")
	trackUpdate(t, lib, d, "artist='B', lastEditTime='t3'")
	review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{first.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if len(review.Conflicts) != 0 || len(review.Changes) != 1 || !slices.Equal(review.Changes[0].Fields, []FieldChange{{Field: "album", From: "Taken album", To: "Album0"}}) {
		t.Fatalf("conflicts=%+v changes=%+v", review.Conflicts, review.Changes)
	}
	if _, err := Undo(ctx, lib, first.ID, UndoOptions{PlanToken: review.PlanToken}); err != nil {
		t.Fatal(err)
	}
	var lastEdit string
	if err := d.QueryRow("SELECT lastEditTime FROM Track WHERE id=1").Scan(&lastEdit); err != nil {
		t.Fatal(err)
	}
	if _, artist, album, _ := trackRow(t, d); artist != "B" || album != "Album0" || lastEdit != "t3" {
		t.Fatalf("artist %q album %q lastEditTime %q", artist, album, lastEdit)
	}
}

func TestUndoOfSeveralRecordsDoesNotKeepColumnsOneOfThemSet(t *testing.T) {
	ctx := t.Context()
	lib, d, file := fileBytesFixture(t)
	first, err := Run(ctx, lib, fileTagsOperation, ScopeCollection, []string{file}, func(ctx context.Context) error {
		writeJSONTags(t, file, map[string]string{"title": "A", "genre": "House"}, 100)
		if _, err := d.Exec("UPDATE Track SET artist='B', lastEditTime='t1' WHERE id=1"); err != nil {
			return err
		}
		return RecordFileChange(ctx, FileChange{Path: file, TrackID: 1, Fields: []FieldChange{{Field: "genre", From: "", To: "House"}}})
	})
	if err != nil {
		t.Fatal(err)
	}
	second := trackUpdate(t, lib, d, "artist='C', lastEditTime='t2'")
	trackUpdate(t, lib, d, "comment='Later', lastEditTime='t3'")
	// Undoing the first two records together takes back the second one's
	// Artist too; only the third record's Comment is a later change to keep.
	review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{first.ID, second.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Undo(ctx, lib, "", UndoOptions{IDs: []string{first.ID, second.ID}, PlanToken: review.PlanToken}); err != nil {
		t.Fatal(err)
	}
	if _, artist, _, comment := trackRow(t, d); artist != "Artist0" || comment != "Later" {
		t.Fatalf("artist %q comment %q", artist, comment)
	}
}

func TestKeptUndoRestoresTrackColumnsALaterEditLeftAlone(t *testing.T) {
	ctx := t.Context()
	lib, d, _ := fileBytesFixture(t)
	first, err := Run(ctx, lib, "track.update", ScopeCollection, nil, func(context.Context) error {
		_, err := d.Exec("UPDATE Track SET title='Changed', lastEditTime='t1' WHERE id=1")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Run(ctx, lib, "track.update", ScopeCollection, nil, func(context.Context) error {
		_, err := d.Exec("UPDATE Track SET comment='Later', lastEditTime='t2' WHERE id=1")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{first.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if len(review.Conflicts) != 0 || len(review.Changes) != 1 || !slices.Equal(review.Changes[0].Fields, []FieldChange{{Field: "title", From: "Changed", To: "Original"}}) {
		t.Fatalf("conflicts=%+v changes=%+v", review.Conflicts, review.Changes)
	}
	if _, err := Undo(ctx, lib, first.ID, UndoOptions{PlanToken: review.PlanToken}); err != nil {
		t.Fatal(err)
	}
	var title, comment string
	if err := d.QueryRow("SELECT title, comment FROM Track WHERE id=1").Scan(&title, &comment); err != nil {
		t.Fatal(err)
	}
	if title != "Original" || comment != "Later" {
		t.Fatalf("title %q comment %q", title, comment)
	}
}
