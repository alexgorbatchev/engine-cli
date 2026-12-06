package history

import (
	"context"
	"testing"
)

// Undoing a write that moved only bookkeeping columns, such as a tag write that
// left the row's values and size unchanged, is a row change, not a
// database-wide restore.
func TestUndoReviewOfABookkeepingChangeIsNotDatabaseWide(t *testing.T) {
	lib, d, _ := fixture(t)
	ctx := t.Context()
	if _, err := d.Exec("ALTER TABLE Track ADD COLUMN lastEditTime TEXT"); err != nil {
		t.Fatal(err)
	}
	e, err := Run(ctx, lib, "track.tags.edit", ScopeCollection, nil, func(ctx context.Context) error {
		_, err := d.ExecContext(ctx, "UPDATE Track SET lastEditTime='later'")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{e.ID}})
	if err != nil || review.DatabaseWide || review.Blocked || len(review.Changes) != 0 {
		t.Fatalf("review %+v %v", review, err)
	}
}

func TestDirectTrackUndoPreservesLaterBookkeepingAndComment(t *testing.T) {
	lib, d, _ := fixture(t)
	ctx := t.Context()
	if _, err := d.Exec(`ALTER TABLE Track ADD COLUMN artist TEXT;
		ALTER TABLE Track ADD COLUMN comment TEXT;
		ALTER TABLE Track ADD COLUMN lastEditTime TEXT;
		UPDATE Track SET artist='Original', lastEditTime='2026-01-01 12:00:00'`); err != nil {
		t.Fatal(err)
	}
	artistEdit, err := Run(ctx, lib, "track.edit", ScopeCollection, nil, func(ctx context.Context) error {
		_, err := d.ExecContext(ctx, "UPDATE Track SET artist='Revised', lastEditTime='2026-01-01 12:00:01'")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Run(ctx, lib, "track.edit", ScopeCollection, nil, func(ctx context.Context) error {
		_, err := d.ExecContext(ctx, "UPDATE Track SET comment='Later note', lastEditTime='2026-01-01 12:00:02'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{artistEdit.ID}})
	if err != nil || review.Blocked || len(review.Conflicts) != 0 || len(review.Changes) != 1 {
		t.Fatalf("review = %+v, err = %v", review, err)
	}
	fields := review.Changes[0].Fields
	if len(fields) != 1 || fields[0].Field != "artist" || fields[0].To != "Original" {
		t.Fatalf("reviewed fields = %+v", fields)
	}
	if _, err := Undo(ctx, lib, artistEdit.ID, UndoOptions{}); err != nil {
		t.Fatal(err)
	}
	var artist, comment, editTime string
	err = d.QueryRow("SELECT artist, comment, lastEditTime FROM Track").Scan(&artist, &comment, &editTime)
	if err != nil || artist != "Original" || comment != "Later note" || editTime != "2026-01-01 12:00:02" {
		t.Fatalf("artist = %q, comment = %q, time = %q, err = %v", artist, comment, editTime, err)
	}
}
