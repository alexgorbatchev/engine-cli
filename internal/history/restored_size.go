package history

import (
	"context"
	"os"
	"path/filepath"
	"reflect"

	"zombiezen.com/go/sqlite"
	"zombiezen.com/go/sqlite/sqlitex"
)

// fileTagOperations rewrite audio files in place and update their track rows.
var fileTagOperations = map[string]bool{"track.tags.edit": true, "track.tags.update": true, "track.artwork.embed": true}

// restoredSize is the size of a file an undo restores, for the track row the
// undone record changed together with that file.
type restoredSize struct {
	track  int64
	stored string
	bytes  int64
}

// restoredSizes lists the rows a file tags record changed whose files the plan
// restores. A stored path names a file the way the write resolved it: relative
// to the library folder, else absolute, without resolving links.
func restoredSizes(ctx context.Context, lib, dir string, e *Entry, plan *undoPlan) ([]restoredSize, error) {
	engine := filepath.Join(lib, "Database2", "m.db")
	before, after := e.Before.Databases[engine], e.After.Databases[engine]
	if !fileTagOperations[e.Operation] || before.Hash == after.Hash || before.Path == "" || after.Path == "" {
		return nil, nil
	}
	c, err := open(ctx, after.Path, sqlite.OpenReadOnly)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if err := execAttach(c, before.Path); err != nil {
		return nil, err
	}
	cols, err := queryStrings(c, "SELECT name FROM pragma_table_info('Track') ORDER BY cid")
	if err != nil {
		return nil, err
	}
	var sizes []restoredSize
	err = sqlitex.ExecuteTransient(c, "SELECT id, path FROM main.Track", &sqlitex.ExecOptions{ResultFunc: func(s *sqlite.Stmt) error {
		row := restoredSize{track: s.ColumnInt64(0), stored: s.ColumnText(1)}
		path := filepath.FromSlash(row.stored)
		if !filepath.IsAbs(path) {
			path = filepath.Join(lib, path)
		}
		state := plan.files[filepath.Clean(path)]
		if state.Hash == "" {
			return nil
		}
		key := []any{row.track}
		was, _, err := readRow(c, "previous", "Track", cols, []string{"id"}, key)
		if err != nil {
			return err
		}
		now, _, err := readRow(c, "main", "Track", cols, []string{"id"}, key)
		if err != nil || reflect.DeepEqual(was, now) {
			return err
		}
		info, err := os.Stat(filepath.Join(dir, "objects", state.Hash))
		if err != nil {
			return err
		}
		row.bytes = info.Size()
		sizes = append(sizes, row)
		return nil
	}})
	return sizes, err
}

// setRestoredSizes stores the sizes of restored files in the collection's final
// restoration image. The inverse of a write cannot carry a size that write left
// unchanged, and a row kept for a later change or an exclusion still describes
// the replaced file. Unknown sizes and tracks stored elsewhere stay as planned.
func setRestoredSizes(ctx context.Context, image string, sizes []restoredSize) error {
	if len(sizes) == 0 || image == "" {
		return nil
	}
	c, err := open(ctx, image, sqlite.OpenReadWrite)
	if err != nil {
		return err
	}
	defer c.Close()
	triggers, err := dropTriggers(c)
	if err != nil {
		return err
	}
	for _, row := range sizes {
		// The last condition excludes unknown sizes, both NULL and zero.
		if err := sqlitex.Execute(c, "UPDATE Track SET fileBytes=? WHERE id=? AND path=? AND fileBytes<>0", &sqlitex.ExecOptions{Args: []any{row.bytes, row.track, row.stored}}); err != nil {
			return err
		}
	}
	return createTriggers(c, triggers)
}
