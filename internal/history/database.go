package history

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"zombiezen.com/go/sqlite"
	"zombiezen.com/go/sqlite/sqlitex"
)

func open(ctx context.Context, path string, flags sqlite.OpenFlags) (*sqlite.Conn, error) {
	c, err := sqlite.OpenConn(path, flags)
	if err != nil {
		return nil, err
	}
	c.SetInterrupt(ctx.Done())
	return c, nil
}

// copyDatabase uses SQLite's online backup API for both capture and publication.
func copyDatabase(ctx context.Context, src, dst string) (err error) {
	s, err := open(ctx, src, sqlite.OpenReadOnly)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	d, err := open(ctx, dst, sqlite.OpenReadWrite|sqlite.OpenCreate)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, d.Close()) }()
	b, err := sqlite.NewBackup(d, "main", s, "main")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, b.Close()) }()
	for more := true; more; {
		if err = ctx.Err(); err != nil {
			return err
		}
		more, err = b.Step(256)
		if err != nil {
			return err
		}
	}
	return nil
}

func quote(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

func queryStrings(c *sqlite.Conn, q string, args ...any) ([]string, error) {
	var values []string
	err := sqlitex.ExecuteTransient(c, q, &sqlitex.ExecOptions{Args: args, ResultFunc: func(s *sqlite.Stmt) error { values = append(values, s.ColumnText(0)); return nil }})
	return values, err
}

func schema(c *sqlite.Conn) ([]string, error) {
	return queryStrings(c, `SELECT type||':'||name||':'||COALESCE(sql,'') FROM sqlite_schema WHERE name NOT LIKE 'sqlite_%' ORDER BY type,name`)
}

// fingerprint is logical: WAL layout and checkpoint activity are not edits.
func DatabaseFingerprint(ctx context.Context, path string) (string, error) {
	return fingerprint(ctx, path)
}

// SnapshotDatabase exposes the journal's online SQLite backup for read-only plans.
func SnapshotDatabase(ctx context.Context, src, dst string) error { return copyDatabase(ctx, src, dst) }

func fingerprint(ctx context.Context, path string) (string, error) {
	c, err := open(ctx, path, sqlite.OpenReadOnly)
	if err != nil {
		return "", err
	}
	defer c.Close()
	h := sha256.New()
	enc := json.NewEncoder(h)
	s, err := schema(c)
	if err != nil {
		return "", err
	}
	if err = enc.Encode(s); err != nil {
		return "", err
	}
	tables, err := queryStrings(c, `SELECT name FROM sqlite_schema WHERE type='table' ORDER BY name`)
	if err != nil {
		return "", err
	}
	for _, table := range tables {
		cols, err := queryStrings(c, "SELECT name FROM pragma_table_info(?) ORDER BY cid", table)
		if err != nil {
			return "", err
		}
		order := make([]string, len(cols))
		for i, col := range cols {
			order[i] = quote(col)
		}
		err = sqlitex.ExecuteTransient(c, "SELECT * FROM "+quote(table)+" ORDER BY "+strings.Join(order, ","), &sqlitex.ExecOptions{ResultFunc: func(s *sqlite.Stmt) error {
			values := make([]any, s.ColumnCount())
			for i := range values {
				switch s.ColumnType(i) {
				case sqlite.TypeNull:
					values[i] = nil
				case sqlite.TypeBlob:
					b, err := io.ReadAll(s.ColumnReader(i))
					if err != nil {
						return err
					}
					values[i] = b
				case sqlite.TypeFloat:
					values[i] = []string{sqlite.TypeFloat.String(), strconv.FormatFloat(s.ColumnFloat(i), 'g', -1, 64)}
				case sqlite.TypeText:
					values[i] = []string{sqlite.TypeText.String(), hex.EncodeToString([]byte(s.ColumnText(i)))}
				default:
					values[i] = []string{s.ColumnType(i).String(), s.ColumnText(i)}
				}
			}
			return enc.Encode(values)
		}})
		if err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// changeset returns nil for a database-wide change (schema or unkeyed tables).
func changeset(ctx context.Context, before, after string) ([]byte, error) {
	c, err := open(ctx, after, sqlite.OpenReadOnly)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if err = sqlitex.ExecuteTransient(c, "ATTACH ? AS previous", &sqlitex.ExecOptions{Args: []any{before}}); err != nil {
		return nil, err
	}
	a, err := schema(c)
	if err != nil {
		return nil, err
	}
	b, err := queryStrings(c, `SELECT type||':'||name||':'||COALESCE(sql,'') FROM previous.sqlite_schema WHERE name NOT LIKE 'sqlite_%' ORDER BY type,name`)
	if err != nil {
		return nil, err
	}
	if !equalStrings(a, b) {
		return nil, nil
	}
	tables, err := queryStrings(c, `SELECT name FROM sqlite_schema WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	session, err := c.CreateSession("main")
	if err != nil {
		return nil, err
	}
	defer session.Delete()
	for _, table := range tables {
		keys, err := queryStrings(c, "SELECT name FROM pragma_table_info(?) WHERE pk>0", table)
		if err != nil {
			return nil, err
		}
		if len(keys) == 0 {
			return nil, nil
		}
		if err = session.Diff("previous", table); err != nil {
			return nil, err
		}
	}
	var buf bytes.Buffer
	if err = session.WriteChangeset(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// conflictPolicy decides what an undo does with a row a later change touched:
// refuse the undo, keep the later change (leave the row as it is now), or
// overwrite it with the value from before the undone operation.
type conflictPolicy int

const (
	refuseConflicts conflictPolicy = iota
	keepConflicts
	overwriteConflicts
)

// imageConflict is one row whose inverse change met a later change.
type imageConflict struct {
	table string
	key   []any
	// wide reports a database-wide change, which has no rows to keep.
	wide    bool
	columns []string
	owner   string
}

// imageOptions shape one restoration image beyond the policy itself.
type imageOptions struct {
	policy     conflictPolicy
	exclusions []exclusion
	conflicts  *[]imageConflict
	// review plans a database-wide conflict as Undo anyway would, so a review
	// can report it instead of failing.
	review     bool
	undone     string
	provenance *trackProvenance
}

func (o imageOptions) record(c imageConflict) {
	if o.conflicts != nil {
		*o.conflicts = append(*o.conflicts, c)
	}
}

func restoreImage(ctx context.Context, current, before, after, dst string, force bool) error {
	policy := refuseConflicts
	if force {
		policy = overwriteConflicts
	}
	return restoreImageWith(ctx, current, before, after, dst, imageOptions{policy: policy})
}

func restoreImageWith(ctx context.Context, current, before, after, dst string, opts imageOptions) error {
	force := opts.policy == overwriteConflicts
	delta, err := changeset(ctx, before, after)
	if err != nil {
		return err
	}
	if delta == nil {
		a, err := fingerprint(ctx, after)
		if err != nil {
			return err
		}
		b, err := fingerprint(ctx, current)
		if err != nil {
			return err
		}
		if a != b {
			opts.record(imageConflict{wide: true})
			if !force && !opts.review {
				return undoConflict("database-wide undo conflicts with later changes; inspect history before using --force")
			}
		}
		return copyDatabase(ctx, before, dst)
	}
	if err = copyDatabase(ctx, current, dst); err != nil {
		return err
	}
	c, err := open(ctx, dst, sqlite.OpenReadWrite)
	if err != nil {
		return err
	}
	defer c.Close()
	expected, err := schema(c)
	if err != nil {
		return err
	}
	source, err := open(ctx, after, sqlite.OpenReadOnly)
	if err != nil {
		return err
	}
	afterSchema, err := schema(source)
	closeErr := source.Close()
	if err = errors.Join(err, closeErr); err != nil {
		return err
	}
	if !equalStrings(expected, afterSchema) {
		return fmt.Errorf("database schema changed since this operation; restore a compatible snapshot first")
	}
	if err = sqlitex.ExecuteTransient(c, "ATTACH ? AS original", &sqlitex.ExecOptions{Args: []any{before}}); err != nil {
		return err
	}
	// This is an offline restoration image. Changesets already contain trigger
	// effects; replaying triggers a second time would corrupt the restored state.
	// The published image always has the original trigger definitions restored.
	allowed, err := existingDanglingReferences(c)
	if err != nil {
		return err
	}
	if err = withoutTriggers(c, func() error { return applyInverse(ctx, c, delta, current, opts) }); err != nil {
		return err
	}
	return checkReferences(c, allowed)
}

// danglingReference identifies a row whose foreign key names nothing.
type danglingReference struct {
	table, parent string
	rowID, key    int64
}

func danglingReferences(c *sqlite.Conn, schema string) (map[danglingReference]int, error) {
	found := map[danglingReference]int{}
	err := sqlitex.ExecuteTransient(c, "PRAGMA "+schema+".foreign_key_check", &sqlitex.ExecOptions{ResultFunc: func(s *sqlite.Stmt) error {
		found[danglingReference{table: s.ColumnText(0), rowID: s.ColumnInt64(1), parent: s.ColumnText(2), key: s.ColumnInt64(3)}]++
		return nil
	}})
	return found, err
}

// existingDanglingReferences lists what an undo may leave behind: references that
// already dangle now, and those that dangled before the operation being undone.
// Libraries carry such rows, and restoring one is not damage.
func existingDanglingReferences(c *sqlite.Conn) (map[danglingReference]int, error) {
	allowed, err := danglingReferences(c, "main")
	if err != nil {
		return nil, err
	}
	original, err := danglingReferences(c, "original")
	if err != nil {
		return nil, err
	}
	for reference, count := range original {
		allowed[reference] = max(allowed[reference], count)
	}
	return allowed, nil
}

func checkReferences(c *sqlite.Conn, allowed map[danglingReference]int) error {
	found, err := danglingReferences(c, "main")
	if err != nil {
		return err
	}
	for reference, count := range found {
		if count > allowed[reference] {
			return fmt.Errorf("undo would break a reference in %s", reference.table)
		}
	}
	return nil
}

// withoutTriggers runs fn with the database's triggers dropped and recreates
// them afterwards, so offline image edits never fire them.
func withoutTriggers(c *sqlite.Conn, fn func() error) error {
	triggers, err := queryStrings(c, `SELECT sql FROM sqlite_schema WHERE type='trigger' ORDER BY name`)
	if err != nil {
		return err
	}
	names, err := queryStrings(c, `SELECT name FROM sqlite_schema WHERE type='trigger' ORDER BY name`)
	if err != nil {
		return err
	}
	for _, name := range names {
		if err = sqlitex.ExecuteTransient(c, "DROP TRIGGER "+quote(name), nil); err != nil {
			return err
		}
	}
	if err = fn(); err != nil {
		return err
	}
	for _, q := range triggers {
		if err = sqlitex.ExecuteTransient(c, q, nil); err != nil {
			return err
		}
	}
	return nil
}

// applyInverse applies the inverse of delta to the image open on c, which
// started as a copy of current, under the image options' conflict policy.
//
// With provenance, every Track row the record updated is decided column by
// column, and nothing else decides it: a column the record owns is restored;
// one a later change or an outside edit owns, or whose owner history cannot
// determine, is a conflict, which the policy refuses, keeps or overwrites.
func applyInverse(ctx context.Context, c *sqlite.Conn, delta []byte, current string, opts imageOptions) error {
	force := opts.policy == overwriteConflicts
	var conflict error
	var inverse bytes.Buffer
	// v1.4.2 ApplyInverseChangeset reads its own pipe instead of its input and
	// deadlocks. Use the separate native inversion and application APIs.
	if err := sqlite.InvertChangeset(&inverse, bytes.NewReader(delta)); err != nil {
		return err
	}
	err := c.ApplyChangeset(&inverse, nil, func(kind sqlite.ConflictType, it *sqlite.ChangesetIterator) sqlite.ConflictAction {
		op, e := it.Operation()
		if e != nil {
			conflict = e
			return sqlite.ChangesetAbort
		}
		key, e := changeKey(it, op)
		if e != nil {
			conflict = e
			return sqlite.ChangesetAbort
		}
		if opts.provenance != nil && op.TableName == "Track" && op.Type == sqlite.OpUpdate && kind == sqlite.ChangesetData {
			// Provenance decides every column of the row once the inverse applies.
			conflict = nil
			return sqlite.ChangesetReplace
		}
		var columns []string
		if kind == sqlite.ChangesetData && op.Type == sqlite.OpUpdate {
			if excluded := excludedFields(opts.exclusions, op.TableName, key); len(excluded) != 0 {
				var handled bool
				columns, handled, e = applySelectedUpdate(c, it, op, key, excluded, force)
				if e != nil {
					conflict = e
					return sqlite.ChangesetAbort
				}
				if len(columns) != 0 {
					opts.record(imageConflict{table: op.TableName, key: key, columns: columns})
				}
				if handled {
					conflict = nil
					return sqlite.ChangesetOmit
				}
			}
		}
		// Constraint and foreign-key conflicts are not later edits to keep.
		if columns == nil && (kind == sqlite.ChangesetData || kind == sqlite.ChangesetNotFound || kind == sqlite.ChangesetConflict) {
			opts.record(imageConflict{table: op.TableName, key: key})
		}
		conflict = undoConflict("undo conflict in %s (%s); inspect history before using --force", op.TableName, kind)
		if opts.policy == keepConflicts && (kind == sqlite.ChangesetData || kind == sqlite.ChangesetNotFound || kind == sqlite.ChangesetConflict) {
			conflict = nil
			return sqlite.ChangesetOmit
		}
		if !force {
			return sqlite.ChangesetAbort
		}
		switch kind {
		case sqlite.ChangesetData, sqlite.ChangesetConflict:
			conflict = nil
			return sqlite.ChangesetReplace
		case sqlite.ChangesetNotFound:
			if op.Type == sqlite.OpDelete {
				conflict = nil
				return sqlite.ChangesetOmit
			}
			if e := restoreMissing(c, it, op); e == nil {
				conflict = nil
				return sqlite.ChangesetOmit
			} else {
				conflict = e
			}
		}
		return sqlite.ChangesetAbort
	})
	if err != nil {
		return errors.Join(conflict, err)
	}
	keep := slices.Clone(opts.exclusions)
	if opts.provenance != nil {
		rows, err := updatedTrackRows(delta)
		if err != nil {
			return err
		}
		decisions, err := opts.provenance.decide(ctx, opts.undone, current, rows)
		if err != nil {
			return err
		}
		trackExclusions := make(map[string]map[string]bool)
		for _, ex := range opts.exclusions {
			if ex.table != "Track" {
				continue
			}
			key := keyIdentity(ex.key)
			if trackExclusions[key] == nil {
				trackExclusions[key] = make(map[string]bool)
			}
			trackExclusions[key][ex.field] = true
		}
		for _, d := range decisions {
			var cols, conflicted []string
			key := keyIdentity(d.key)
			excluded := trackExclusions[key]
			for _, col := range d.columns {
				if excluded[""] || excluded[col] {
					continue
				}
				if bookkeepingColumns["Track"][col] {
					cols = append(cols, col)
					continue
				}
				conflicted = append(conflicted, col)
			}
			if len(conflicted) > 0 {
				opts.record(imageConflict{table: "Track", key: d.key, columns: conflicted, owner: d.sharedOwner(conflicted)})
				switch opts.policy {
				case refuseConflicts:
					return undoConflict("undo conflict in Track: later changes set %v; inspect history before using --force", conflicted)
				case keepConflicts:
					cols = append(cols, conflicted...)
				}
			}
			for _, col := range cols {
				keep = append(keep, exclusion{table: "Track", key: d.key, field: col})
			}
		}
	}
	if len(keep) > 0 {
		return keepExcluded(c, current, keep)
	}
	return nil
}

// updatedTrackRows lists the key of every Track row delta updates.
func updatedTrackRows(delta []byte) ([][]any, error) {
	it, err := sqlite.NewChangesetIterator(bytes.NewReader(delta))
	if err != nil {
		return nil, err
	}
	defer it.Close()
	var keys [][]any
	for {
		more, err := it.Next()
		if err != nil || !more {
			return keys, err
		}
		op, err := it.Operation()
		if err != nil {
			return nil, err
		}
		if op.TableName != "Track" || op.Type != sqlite.OpUpdate {
			continue
		}
		key, err := changeKey(it, op)
		if err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
}

func restoreMissing(c *sqlite.Conn, it *sqlite.ChangesetIterator, op *sqlite.ChangesetOperation) error {
	cols, err := queryStrings(c, "SELECT name FROM pragma_table_info(?) ORDER BY cid", op.TableName)
	if err != nil {
		return err
	}
	keys, err := it.PrimaryKey()
	if err != nil {
		return err
	}
	var conditions []string
	var args []any
	for i, pk := range keys {
		if !pk {
			continue
		}
		v, err := it.Old(i)
		if err != nil {
			return err
		}
		value := keyValue(v)
		if value == nil {
			return fmt.Errorf("unsupported identity in %s", op.TableName)
		}
		conditions = append(conditions, quote(cols[i])+" IS ?")
		args = append(args, value)
	}
	q := "INSERT INTO " + quote(op.TableName) + " SELECT * FROM original." + quote(op.TableName) + " WHERE " + strings.Join(conditions, " AND ")
	if err = sqlitex.ExecuteTransient(c, q, &sqlitex.ExecOptions{Args: args}); err != nil {
		return err
	}
	if c.Changes() != 1 {
		return fmt.Errorf("cannot recover missing %s entity", op.TableName)
	}
	return nil
}

func removeDatabase(path string) error {
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if err := os.Remove(path + suffix); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}
