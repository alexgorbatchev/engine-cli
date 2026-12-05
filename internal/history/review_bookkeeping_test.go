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
