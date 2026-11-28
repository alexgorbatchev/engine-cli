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
	wide bool
}

// imageOptions shape one restoration image beyond the policy itself.
type imageOptions struct {
	policy     conflictPolicy
	exclusions []exclusion
	conflicts  *[]imageConflict
	// review plans a database-wide conflict as Undo anyway would, so a review
	// can report it instead of failing.
	review bool
	// keepLaterTrackInfo keeps every Track column a later change edited after
	// the undone record wrote it, without a conflict; see keepsLaterTrackInfo.
	keepLaterTrackInfo bool
}

// keepsLaterTrackInfo reports whether undoing record keeps later Track info.
// A file tags write changes the file; the Track info values it took from the
// file are library fields that a later Edit track info change owns, so undoing
// the write restores them only where nothing changed them since and never
// conflicts with such a change. A later write to the same file still conflicts
// through the file itself.
func keepsLaterTrackInfo(record *Entry) bool {
	return record.Operation == "track.tags.edit"
}

// laterTrackColumns selects, per Track column, the rows whose value the undone
// record wrote (written differs from original) and a later change replaced
// (later differs from written).
const laterTrackColumns = `SELECT w.%[2]s FROM written.Track w JOIN original.Track o ON o.%[2]s IS w.%[2]s JOIN later.Track l ON l.%[2]s IS w.%[2]s WHERE w.%[1]s IS NOT o.%[1]s AND l.%[1]s IS NOT w.%[1]s`

// laterTrackInfo plans the image with each later-edited Track column set back
// to the value the record wrote, so the inverse change meets no conflict there,
// and returns the restore that puts the later values back once it is applied.
// fileBytes follows the file rather than track info: a later write to the file
// changes its size, and the file's own conflict decides whether the undo keeps
// that write or restores the pre-change bytes. restoresFile reports the latter,
// so the inverse change restores the pre-change size; otherwise the later size
// stays. Either way the rest of the row, such as a taken value nothing changed
// since, is restored rather than skipped along with the size.
func laterTrackInfo(c *sqlite.Conn, current, after string, restoresFile bool) (func() error, error) {
	tables, err := queryStrings(c, "SELECT name FROM sqlite_schema WHERE type='table' AND name='Track'")
	if err != nil || len(tables) == 0 {
		return func() error { return nil }, err
	}
	keys, err := queryStrings(c, "SELECT name FROM pragma_table_info('Track') WHERE pk>0")
	if err != nil || len(keys) != 1 {
		return func() error { return nil }, err
	}
	cols, err := queryStrings(c, "SELECT name FROM pragma_table_info('Track') WHERE pk=0 ORDER BY cid")
	if err != nil {
		return nil, err
	}
	kept := cols
	if restoresFile {
		kept = slices.DeleteFunc(slices.Clone(cols), func(col string) bool { return col == "fileBytes" })
	}
	for name, path := range map[string]string{"written": after, "later": current} {
		if err := sqlitex.ExecuteTransient(c, "ATTACH ? AS "+name, &sqlitex.ExecOptions{Args: []any{path}}); err != nil {
			return nil, err
		}
	}
	key := quote(keys[0])
	set := func(source string, cols []string) error {
		for _, col := range cols {
			column := quote(col)
			q := "UPDATE main.Track SET " + column + "=(SELECT s." + column + " FROM " + source + ".Track s WHERE s." + key + " IS main.Track." + key + ") WHERE " + key + " IN (" + fmt.Sprintf(laterTrackColumns, column, key) + ")"
			if err := sqlitex.ExecuteTransient(c, q, nil); err != nil {
				return err
			}
		}
		return nil
	}
	if err := set("written", cols); err != nil {
		return nil, err
	}
	return func() error {
		err := set("later", kept)
		for _, name := range []string{"written", "later"} {
			err = errors.Join(err, sqlitex.ExecuteTransient(c, "DETACH "+name, nil))
		}
		return err
	}, nil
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
	triggers, err := queryStrings(c, `SELECT sql FROM sqlite_schema WHERE type='trigger' ORDER BY name`)
	if err != nil {
		return err
	}
	names, err := queryStrings(c, `SELECT name FROM sqlite_schema WHERE type='trigger' ORDER BY name`)
	if err != nil {
		return err
	}
	// This is an offline restoration image. Changesets already contain trigger
	// effects; replaying triggers a second time would corrupt the restored state.
	// The published image always has the original trigger definitions restored.
	for _, name := range names {
		if err = sqlitex.ExecuteTransient(c, "DROP TRIGGER "+quote(name), nil); err != nil {
			return err
		}
	}
	restoreLater := func() error { return nil }
	if opts.keepLaterTrackInfo {
		if restoreLater, err = laterTrackInfo(c, current, after, force); err != nil {
			return err
		}
	}
	var conflict error
	var inverse bytes.Buffer
	// v1.4.2 ApplyInverseChangeset reads its own pipe instead of its input and
	// deadlocks. Use the separate native inversion and application APIs.
	if err = sqlite.InvertChangeset(&inverse, bytes.NewReader(delta)); err != nil {
		return err
	}
	err = c.ApplyChangeset(&inverse, nil, func(kind sqlite.ConflictType, it *sqlite.ChangesetIterator) sqlite.ConflictAction {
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
		// Constraint and foreign-key conflicts are not later edits to keep.
		if kind == sqlite.ChangesetData || kind == sqlite.ChangesetNotFound || kind == sqlite.ChangesetConflict {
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
	if err = restoreLater(); err != nil {
		return err
	}
	if len(opts.exclusions) > 0 {
		if err = keepExcluded(c, current, opts.exclusions); err != nil {
			return err
		}
	}
	for _, q := range triggers {
		if err = sqlitex.ExecuteTransient(c, q, nil); err != nil {
			return err
		}
	}
	return sqlitex.ExecuteTransient(c, "PRAGMA foreign_key_check", &sqlitex.ExecOptions{ResultFunc: func(s *sqlite.Stmt) error { return fmt.Errorf("undo would break a reference in %s", s.ColumnText(0)) }})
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
		conditions = append(conditions, quote(cols[i])+" IS ?")
		switch v.Type() {
		case sqlite.TypeInteger:
			args = append(args, v.Int64())
		case sqlite.TypeText:
			args = append(args, v.Text())
		case sqlite.TypeBlob:
			args = append(args, v.Blob())
		default:
			return fmt.Errorf("unsupported identity in %s", op.TableName)
		}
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
