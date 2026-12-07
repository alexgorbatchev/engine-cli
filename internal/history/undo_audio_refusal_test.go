package history

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func TestTaggedAudioUndoSizesBoundToFilesThatWillExist(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "song.mp3")
	destination := filepath.Join(root, "moved.mp3")
	const audio = "moved audio"
	if err := os.WriteFile(source, []byte(audio), 0o600); err != nil {
		t.Fatal(err)
	}
	plan := undoPlan{
		moves: []fileMove{{From: source, To: destination}},
		files: map[string]fileState{
			filepath.Join(root, "removed.mp3"): {},
			filepath.Join(root, "damaged.mp3"): {Hash: hashText("unavailable bytes")},
		},
		expectedFiles: make(map[string]fileState),
	}
	if size, err := plan.finalAudioSize(root, destination); err != nil || size != int64(len(audio)) {
		t.Fatalf("planned move destination size = %d, %v", size, err)
	}
	for _, path := range []string{source, filepath.Join(root, "removed.mp3"), filepath.Join(root, "absent.mp3")} {
		if size, err := plan.finalAudioSize(root, path); err != nil || size != -1 {
			t.Fatalf("size for a path absent after undo = %d, %v", size, err)
		}
	}
	if size, err := plan.finalAudioSize(root, filepath.Join(root, "damaged.mp3")); size != -1 || !os.IsNotExist(err) {
		t.Fatalf("undamaged size reported for missing saved bytes = %d, %v", size, err)
	}
	if err := os.WriteFile(source, []byte("different audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	if size, err := plan.finalAudioSize(root, destination); size != -1 || progress.ErrorCode(err) != UndoConflictCode {
		t.Fatalf("move measured stale source after review = %d, %v", size, err)
	}
	assertAudioBytes(t, source, "different audio")
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatalf("size planning published a destination: %v", err)
	}
}

func TestTaggedAudioUndoRejectsChangedDatabaseForSizeOnlyRestore(t *testing.T) {
	ctx := t.Context()
	lib, database, file := fixture(t)
	if _, err := database.Exec(`ALTER TABLE Track ADD COLUMN fileBytes INTEGER NOT NULL DEFAULT 100`); err != nil {
		t.Fatal(err)
	}
	engine := filepath.Join(lib, "Database2", "m.db")
	expected, err := fingerprint(ctx, engine)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	saved, err := saveFile(ctx, file, filepath.Join(dir, "objects"))
	if err != nil {
		t.Fatal(err)
	}
	plan := undoPlan{
		library:     lib,
		taggedAudio: []taggedAudio{{Path: file, Track: 1, OriginDB: "origin", OriginID: 7}},
		files:       map[string]fileState{file: saved},
		databases:   make(map[string]string),
		expectedDB:  map[string]string{engine: expected},
	}
	if _, err := database.Exec(`UPDATE Track SET title='Later title'`); err != nil {
		t.Fatal(err)
	}
	cleanup, err := plan.reconcileTaggedAudio(ctx, dir, engine)
	if cleanup != nil || progress.ErrorCode(err) != UndoConflictCode || len(plan.databases) != 0 {
		t.Fatalf("size-only undo accepted a changed database: cleanup=%t err=%v images=%v", cleanup != nil, err, plan.databases)
	}
	if got := queryText(t, database, `SELECT title || ':' || fileBytes FROM Track`); got != "Later title:100" {
		t.Fatalf("refused size reconciliation overwrote live values: %q", got)
	}
	assertAudioBytes(t, file, "original audio")
}

func TestUndoRefusesAudioAliasReboundDuringPreparation(t *testing.T) {
	lib, database, file := fixture(t)
	ctx := t.Context()
	alias := filepath.Join(lib, "alias.mp3")
	if err := os.Symlink(file, alias); err != nil {
		t.Skipf("native symlink unavailable: %v", err)
	}
	if _, err := database.Exec(`
		ALTER TABLE Track ADD COLUMN fileBytes INTEGER NOT NULL DEFAULT 0;
		UPDATE Track SET fileBytes=?;
		INSERT INTO Track VALUES(2,'Alias','alias.mp3','origin',8,?)
	`, len("original audio"), len("original audio")); err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(lib, "replacement.mp3")
	if err := os.WriteFile(replacement, []byte("unrelated audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	const edited = "audio with edited tags"
	entry, err := Run(ctx, lib, "track.tags.edit", ScopeCollection, []string{file}, func(context.Context) error {
		if _, err := database.Exec("UPDATE Track SET fileBytes=?", len(edited)); err != nil {
			return err
		}
		return os.WriteFile(file, []byte(edited), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{entry.ID}})
	if err != nil || review.Blocked || len(review.Files) != 1 {
		t.Fatalf("initial review = %+v, %v", review, err)
	}
	result, err := Undo(ctx, lib, entry.ID, UndoOptions{PlanToken: review.PlanToken, Prepare: func(context.Context) error {
		if err := os.Remove(alias); err != nil {
			return err
		}
		return os.Symlink(replacement, alias)
	}})
	if result != nil || progress.ErrorCode(err) != UndoPlanStaleCode ||
		!strings.Contains(err.Error(), "an audio alias changed") {
		t.Fatalf("undo after retargeting the alias = %+v, %v", result, err)
	}
	assertAudioBytes(t, file, edited)
	assertAudioBytes(t, alias, "unrelated audio")
	var rows int
	if err := database.QueryRow("SELECT count(*) FROM Track WHERE fileBytes=?", len(edited)).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("rows retaining the recorded file size = %d, %v", rows, err)
	}
	assertHistoryEntry(t, lib, entry.ID, "complete")
	if status, err := UndoStatus(lib, review.PlanToken); err != nil || status.State != "not_applied" {
		t.Fatalf("undo receipt = %+v, %v", status, err)
	}
}

func TestUndoRefusesTwoTagRestoresThroughOneDirectoryEntry(t *testing.T) {
	lib, _, file := fixture(t)
	ctx := t.Context()
	aliasDir := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(lib, aliasDir); err != nil {
		t.Skipf("native directory symlink unavailable: %v", err)
	}
	alias := filepath.Join(aliasDir, filepath.Base(file))
	var ids []string
	for _, edit := range []struct{ path, bytes string }{{file, "first tags"}, {alias, "second tags"}} {
		entry, err := Run(ctx, lib, "track.tags.edit", ScopeCollection, []string{edit.path}, func(context.Context) error {
			return os.WriteFile(edit.path, []byte(edit.bytes), 0o600)
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, entry.ID)
	}
	if review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: ids, Force: true}); review != nil ||
		progress.ErrorCode(err) != UndoConflictCode || !strings.Contains(err.Error(), "the same audio through") {
		t.Fatalf("two-path review = %+v, %v", review, err)
	}
	if result, err := Undo(ctx, lib, "", UndoOptions{IDs: ids, Force: true, Prepare: func(context.Context) error {
		t.Fatal("overlapping undo reached preparation")
		return nil
	}}); result != nil || progress.ErrorCode(err) != UndoConflictCode {
		t.Fatalf("two-path undo = %+v, %v", result, err)
	}
	assertAudioBytes(t, file, "second tags")
	assertAudioBytes(t, alias, "second tags")
	assertTwoCompletedEdits(t, lib, ids[0], ids[1])
}

func TestUndoRefusesSizeChangingTagRestoreWithoutPeerEvidence(t *testing.T) {
	for _, reason := range []string{"peer unavailable", "lookup failed"} {
		t.Run(reason, func(t *testing.T) {
			lib, _, file := fixture(t)
			ctx := t.Context()
			const edited = "audio with edited tags"
			entry, err := Run(ctx, lib, "track.tags.edit", ScopeCollection, []string{file}, func(context.Context) error {
				return os.WriteFile(file, []byte(edited), 0o600)
			})
			if err != nil {
				t.Fatal(err)
			}
			lookup := func(context.Context) (map[string][]string, []string, error) {
				if reason == "peer unavailable" {
					return nil, []string{"Practice collection"}, nil
				}
				return nil, nil, errors.New("collection storage disconnected")
			}
			if review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{entry.ID}, PeerMedia: lookup}); review != nil ||
				progress.ErrorCode(err) != UndoSharedAudioCode {
				t.Fatalf("review without peer evidence = %+v, %v", review, err)
			}
			if result, err := Undo(ctx, lib, entry.ID, UndoOptions{Force: true, PeerMedia: lookup, Prepare: func(context.Context) error {
				t.Fatal("undo without peer evidence reached preparation")
				return nil
			}}); result != nil || progress.ErrorCode(err) != UndoSharedAudioCode {
				t.Fatalf("undo without peer evidence = %+v, %v", result, err)
			}
			assertAudioBytes(t, file, edited)
			assertHistoryEntry(t, lib, entry.ID, "complete")
		})
	}
}

func TestUndoRefusesTagRestoreWhenTheSavedSizeViolatesTheSchema(t *testing.T) {
	for _, changeTitle := range []bool{false, true} {
		name := "size-only database restore"
		if changeTitle {
			name = "size and title restoration"
		}
		t.Run(name, func(t *testing.T) {
			lib, database, file := fixture(t)
			ctx := t.Context()
			if _, err := database.Exec(`ALTER TABLE Track ADD COLUMN fileBytes INTEGER NOT NULL DEFAULT 20 CHECK (fileBytes >= 20)`); err != nil {
				t.Fatal(err)
			}
			const edited = "audio bearing the new file tags"
			title := "Original"
			if changeTitle {
				title = "Edited"
			}
			entry, err := Run(ctx, lib, "track.tags.edit", ScopeCollection, []string{file}, func(ctx context.Context) error {
				if err := recordTaggedAudio(ctx, []taggedAudio{{Path: file, Track: 1, OriginDB: "origin", OriginID: 7}}); err != nil {
					return err
				}
				if changeTitle {
					if _, err := database.ExecContext(ctx, "UPDATE Track SET title=? WHERE id=1", title); err != nil {
						return err
					}
				}
				return os.WriteFile(file, []byte(edited), 0o600)
			})
			if err != nil {
				t.Fatal(err)
			}
			if review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{entry.ID}}); review != nil ||
				err == nil || !strings.Contains(err.Error(), "CHECK constraint failed") {
				t.Fatalf("review with an invalid restored size = %+v, %v", review, err)
			}
			if result, err := Undo(ctx, lib, entry.ID, UndoOptions{Force: true, Prepare: func(context.Context) error {
				t.Fatal("restoring an invalid file size reached preparation")
				return nil
			}}); result != nil || err == nil || !strings.Contains(err.Error(), "CHECK constraint failed") {
				t.Fatalf("undo with an invalid restored size = %+v, %v", result, err)
			}
			assertAudioBytes(t, file, edited)
			if got := queryText(t, database, "SELECT title || ':' || fileBytes FROM Track WHERE id=1"); got != title+":20" {
				t.Fatalf("refused undo changed live row: %q", got)
			}
			assertHistoryEntry(t, lib, entry.ID, "complete")
		})
	}
}

func assertAudioBytes(t *testing.T, path, want string) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || string(got) != want {
		t.Fatalf("audio = %q, %v; want %q", got, err, want)
	}
}
