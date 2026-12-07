package history

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func TestHistoryReadersRefuseUnsafeOwnershipOrPendingRepair(t *testing.T) {
	for _, kind := range []string{"missing library", "unreadable ownership", "pending Smartlist repair", "damaged history"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			lib, live, audio := fixture(t)
			entry, err := Run(ctx, lib, "track.edit", ScopeCollection, nil, func(ctx context.Context) error {
				_, err := live.ExecContext(ctx, `UPDATE Track SET title='Edited'`)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(lib, ".engine-cli", "history")
			target := lib
			var proof string
			check := func(err error) bool { return errors.Is(err, os.ErrNotExist) }
			switch kind {
			case "missing library":
				target = filepath.Join(lib, "absent")
			case "unreadable ownership":
				smartlistRestrict(t, dir, 0o600)
				check = func(err error) bool { return errors.Is(err, os.ErrPermission) }
			case "pending Smartlist repair":
				active := filepath.Join(lib, ".engine-cli", "smartlist-repair")
				if err := os.Mkdir(active, 0o700); err != nil {
					t.Fatal(err)
				}
				proof = filepath.Join(active, "pending.json")
				check = func(err error) bool { return progress.ErrorCode(err) == "smartlist_repair_pending" }
			case "damaged history":
				proof = filepath.Join(dir, "invalid.json")
				check = func(err error) bool { return err != nil && strings.Contains(err.Error(), "invalid character") }
			}
			if proof != "" {
				if err := os.WriteFile(proof, []byte("unreadable evidence"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if review, err := ReviewUndo(ctx, target, UndoRequest{IDs: []string{entry.ID}}); review != nil || !check(err) {
				t.Fatalf("unsafe Undo review = %+v, %v", review, err)
			}
			if err := ObserveEntries(ctx, target, func(context.Context, []Entry) error {
				t.Fatal("unsafe receipt observation reached callback")
				return nil
			}); !check(err) || errors.Is(err, ErrHistoryAbsent) {
				t.Fatalf("unsafe receipt observation = %v", err)
			}
			if proof != "" {
				assertAudioBytes(t, proof, "unreadable evidence")
			}
			if title := queryText(t, live, `SELECT title FROM Track`); title != "Edited" {
				t.Fatalf("subject changed during read refusal: %q", title)
			}
			assertAudioBytes(t, audio, "original audio")
		})
	}
}

func TestUndoRejectsMalformedReviewedExclusionsBeforePreparing(t *testing.T) {
	ctx := t.Context()
	lib, live, _ := fixture(t)
	entry, err := Run(ctx, lib, "track.edit", ScopeCollection, nil, func(ctx context.Context) error {
		_, err := live.ExecContext(ctx, `UPDATE Track SET title='Edited' WHERE id=1`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, selector := range []string{
		`Track:["SQLITE_INTEGER:overflow"]`,
		`Track:["SQLITE_FLOAT:invalid"]`,
		`Track:["SQLITE_TEXT:not-hex"]`,
		`Track:["SQLITE_BLOB:0"]`,
		`Track:["unrecognized:1"]`,
	} {
		t.Run(selector, func(t *testing.T) {
			exclude := []string{selector}
			review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: []string{entry.ID}, Exclude: exclude})
			if review != nil || progress.ErrorCode(err) != "invalid_parameters" || !strings.Contains(err.Error(), "invalid exclude selector") {
				t.Fatalf("review with malformed exclusion = %+v, %v", review, err)
			}
			result, err := Undo(ctx, lib, entry.ID, UndoOptions{Exclude: exclude, Force: true, Prepare: func(context.Context) error {
				t.Fatal("invalid exclusion reached write preparation")
				return nil
			}})
			if result != nil || progress.ErrorCode(err) != "invalid_parameters" {
				t.Fatalf("undo with malformed exclusion = %+v, %v", result, err)
			}
		})
	}
	if got := queryText(t, live, "SELECT title FROM Track WHERE id=1"); got != "Edited" {
		t.Fatalf("refused exclusions changed the title to %q", got)
	}
	assertHistoryEntry(t, lib, entry.ID, "complete")
}

func TestGroupUndoChecksOlderMembersDatabaseBeforeApplying(t *testing.T) {
	ctx := t.Context()
	lib, live, _ := fixture(t)
	aux, err := db.Open(filepath.Join(lib, "Database2", "auxiliary.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { aux.Close() })
	if _, err := aux.Exec(`CREATE TABLE Settings (id INTEGER PRIMARY KEY, name TEXT); INSERT INTO Settings VALUES (1, 'Initial')`); err != nil {
		t.Fatal(err)
	}
	older, err := Run(ctx, lib, "settings.edit", ScopeCollection, nil, func(ctx context.Context) error {
		_, err := aux.ExecContext(ctx, "UPDATE Settings SET name='Edited'")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	newer, err := Run(ctx, lib, "track.edit", ScopeCollection, nil, func(ctx context.Context) error {
		_, err := live.ExecContext(ctx, "UPDATE Track SET title='Edited'")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{older.ID, newer.ID}
	review, err := ReviewUndo(ctx, lib, UndoRequest{IDs: ids})
	if err != nil || review.Blocked || len(review.Stores) != 1 || review.Stores[0] != "auxiliary" || len(review.Changes) != 1 {
		t.Fatalf("group review = %+v, %v", review, err)
	}
	result, err := Undo(ctx, lib, "", UndoOptions{IDs: ids, PlanToken: review.PlanToken, Prepare: func(ctx context.Context) error {
		_, err := aux.ExecContext(ctx, "UPDATE Settings SET name='Later'")
		return err
	}})
	if result != nil || err == nil || !strings.Contains(err.Error(), "database changed while preparing undo") {
		t.Fatalf("group accepted changed older database: %+v, %v", result, err)
	}
	if name := queryText(t, aux, "SELECT name FROM Settings"); name != "Later" {
		t.Fatalf("refused group undo changed settings to %q", name)
	}
	if title := queryText(t, live, "SELECT title FROM Track"); title != "Edited" {
		t.Fatalf("refused group undo applied a newer member: %q", title)
	}
	assertTwoCompletedEdits(t, lib, older.ID, newer.ID)
}
