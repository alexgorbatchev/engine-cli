package history

import (
	"context"
	"os"
	"testing"
)

func TestUndoReviewPreservesOpaqueRowIdentitiesAndHidesBinaryValues(t *testing.T) {
	ctx := t.Context()
	lib, database, audio := fixture(t)
	if _, err := database.Exec(`
		CREATE TABLE ExtensionState (name TEXT, key BLOB, version REAL, payload BLOB, PRIMARY KEY (version,key,name));
		INSERT INTO ExtensionState VALUES ('custom',X'01',1.5,X'10'),('custom',X'02',1.5,X'20');
	`); err != nil {
		t.Fatal(err)
	}
	entry, err := Run(ctx, lib, "extension.edit", ScopeCollection, []string{audio}, func(ctx context.Context) error {
		if _, err := database.ExecContext(ctx, "UPDATE ExtensionState SET payload=X'AA'"); err != nil {
			return err
		}
		return os.WriteFile(audio, []byte("edited audio"), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec("UPDATE ExtensionState SET payload=X'FEED' WHERE key=X'01'"); err != nil {
		t.Fatal(err)
	}
	req := UndoRequest{IDs: []string{entry.ID}}
	review, err := ReviewUndo(ctx, lib, req)
	if err != nil || review.Blocked || len(review.Conflicts) != 1 || len(review.Changes) != 1 {
		t.Fatalf("review = %+v, %v", review, err)
	}
	conflict := review.Conflicts[0]
	if conflict.Entity != `ExtensionState:["SQLITE_TEXT:637573746f6d","SQLITE_BLOB:01","SQLITE_FLOAT:1.5"]` ||
		review.Changes[0].Entity != `ExtensionState:["SQLITE_TEXT:637573746f6d","SQLITE_BLOB:02","SQLITE_FLOAT:1.5"]` ||
		conflict.Restores == nil ||
		len(conflict.Fields) != 1 || conflict.Fields[0] != (FieldChange{Field: "payload", Binary: true}) ||
		len(*conflict.Restores) != 1 || (*conflict.Restores)[0] != (FieldChange{Field: "payload", Binary: true}) {
		t.Fatalf("binary conflict = %+v", conflict)
	}
	if again, err := ReviewUndo(ctx, lib, req); err != nil || len(again.Conflicts) != 1 ||
		again.Conflicts[0].Entity != conflict.Entity || again.PlanToken != review.PlanToken {
		t.Fatalf("repeated review = %+v, %v", again, err)
	}
	assertHistoryEntry(t, lib, entry.ID, "complete")
	req.Exclude = []string{conflict.Entity + "#payload"}
	req.Force = true
	filtered, err := ReviewUndo(ctx, lib, req)
	if err != nil || filtered.Blocked || len(filtered.Conflicts) != 0 || len(filtered.Changes) != 1 {
		t.Fatalf("filtered review = %+v, %v", filtered, err)
	}
	if _, err := Undo(ctx, lib, entry.ID, UndoOptions{Force: true, Exclude: req.Exclude, PlanToken: filtered.PlanToken}); err != nil {
		t.Fatal(err)
	}
	if restored, err := os.ReadFile(audio); err != nil || string(restored) != "original audio" {
		t.Fatalf("restored audio = %q, %v", restored, err)
	}
	if kept := queryText(t, database, "SELECT hex(payload) FROM ExtensionState WHERE key=X'01'"); kept != "FEED" {
		t.Fatalf("excluded value = %q", kept)
	}
	if restored := queryText(t, database, "SELECT hex(payload) FROM ExtensionState WHERE key=X'02'"); restored != "20" {
		t.Fatalf("included value = %q", restored)
	}
}

func TestUndoExclusionUsesReviewedCompoundKeyOrder(t *testing.T) {
	ctx := t.Context()
	lib, database, _ := fixture(t)
	if _, err := database.Exec(`
		CREATE TABLE ExtensionState (name TEXT, key BLOB, payload TEXT, label TEXT, PRIMARY KEY (key,name));
		INSERT INTO ExtensionState VALUES ('custom',X'01','before','original');
	`); err != nil {
		t.Fatal(err)
	}
	entry, err := Run(ctx, lib, "extension.edit", ScopeCollection, nil, func(ctx context.Context) error {
		_, err := database.ExecContext(ctx, "UPDATE ExtensionState SET payload='after', label='edited'")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	req := UndoRequest{IDs: []string{entry.ID}}
	review, err := ReviewUndo(ctx, lib, req)
	if err != nil || review.Blocked || len(review.Changes) != 1 {
		t.Fatalf("review = %+v, %v", review, err)
	}
	req.Exclude = []string{review.Changes[0].Entity + "#label"}
	filtered, err := ReviewUndo(ctx, lib, req)
	if err != nil || filtered.Blocked || len(filtered.Changes) != 1 {
		t.Fatalf("filtered review = %+v, %v", filtered, err)
	}
	if fields := filtered.Changes[0].Fields; len(fields) != 1 || fields[0].Field != "payload" {
		t.Fatalf("reviewed fields after exclusion = %+v", fields)
	}
	if _, err := Undo(ctx, lib, entry.ID, UndoOptions{Exclude: req.Exclude, PlanToken: filtered.PlanToken}); err != nil {
		t.Fatal(err)
	}
	if got := queryText(t, database, "SELECT payload || ':' || label FROM ExtensionState"); got != "before:edited" {
		t.Fatalf("selectively restored row = %q", got)
	}
}

func TestUndoAnywayRestoresMissingRowWithCompoundKey(t *testing.T) {
	ctx := t.Context()
	lib, database, _ := fixture(t)
	if _, err := database.Exec(`
		CREATE TABLE ExtensionState (name TEXT, key BLOB, version REAL, payload TEXT, PRIMARY KEY (version,key,name));
		INSERT INTO ExtensionState VALUES ('custom',X'01',1.5,'before');
	`); err != nil {
		t.Fatal(err)
	}
	entry, err := Run(ctx, lib, "extension.edit", ScopeCollection, nil, func(ctx context.Context) error {
		_, err := database.ExecContext(ctx, "UPDATE ExtensionState SET payload='after'")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec("DELETE FROM ExtensionState"); err != nil {
		t.Fatal(err)
	}
	if _, err := Undo(ctx, lib, entry.ID, UndoOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if got := queryText(t, database, "SELECT payload FROM ExtensionState WHERE name='custom' AND key=X'01' AND version=1.5"); got != "before" {
		t.Fatalf("restored compound-key row = %q", got)
	}
}
