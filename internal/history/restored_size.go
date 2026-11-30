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
// undone record wrote together with that file.
type restoredSize struct {
	track  int64
	stored string
	bytes  int64
}

// restoredSizes lists the rows a file tags record wrote whose files the plan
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
	// A reviewed edit also changes rows that only took values from a file.
	isEdit := e.Operation == "track.tags.edit"
	candidates := make(map[string][]restoredSize)
	err = sqlitex.ExecuteTransient(c, "SELECT id, path FROM main.Track", &sqlitex.ExecOptions{ResultFunc: func(s *sqlite.Stmt) error {
		row := restoredSize{track: s.ColumnInt64(0), stored: s.ColumnText(1)}
		path := filepath.FromSlash(row.stored)
		if !filepath.IsAbs(path) {
			path = filepath.Join(lib, path)
		}
		path = filepath.Clean(path)
		state := plan.files[path]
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
		if isEdit {
			written, known, err := writtenSize(dir, path, e, plan)
			if err != nil || (known && now["fileBytes"] != written) {
				return err
			}
		}
		info, err := os.Stat(filepath.Join(dir, "objects", state.Hash))
		if err != nil {
			return err
		}
		row.bytes = info.Size()
		candidates[path] = append(candidates[path], row)
		return nil
	}})
	if err != nil {
		return nil, err
	}
	var sizes []restoredSize
	for _, rows := range candidates {
		// Several rows of one file leave open which of them the edit wrote.
		if !isEdit || len(rows) == 1 {
			sizes = append(sizes, rows...)
		}
	}
	return sizes, nil
}

// writtenSize is the size of the file a record wrote, which the record's write
// also stored in its row. Its content is still the live file, or an object a
// later record saved; otherwise the size is not known.
func writtenSize(dir, path string, e *Entry, plan *undoPlan) (size any, known bool, err error) {
	written := e.After.Files[path].Hash
	source := filepath.Join(dir, "objects", written)
	if plan.expectedFiles[path].Hash == written {
		source = path
	}
	info, err := os.Stat(source)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return info.Size(), true, nil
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
