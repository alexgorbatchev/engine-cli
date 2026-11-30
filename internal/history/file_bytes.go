package history

import (
	"context"
	"os"
	"path/filepath"
	"slices"

	"zombiezen.com/go/sqlite"
	"zombiezen.com/go/sqlite/sqlitex"
)

// matchFileBytes sets fileBytes of every track whose audio file the undone
// records changed to the size of the file the undo leaves there. The rows alone
// cannot carry it: a write that left the size unchanged recorded no size to
// restore, and a row kept for a later change or an exclusion still describes
// the replaced file. Rows without a known size stay as the undo leaves them.
func (chain *chainedPlan) matchFileBytes(ctx context.Context, lib, objects string) error {
	plan := chain.plan
	sizes, err := plan.fileSizes(objects)
	if err != nil || len(sizes) == 0 {
		return err
	}
	engine := filepath.Join(lib, "Database2", "m.db")
	image, planned := plan.databases[engine]
	if planned {
		if image == "" {
			return nil
		}
		_, err := correctFileBytes(ctx, lib, image, sizes)
		return err
	}
	// The undone records never changed the collection, so nothing planned it.
	if _, err := os.Stat(engine); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	tracks, err := tracksOfFiles(ctx, lib, engine, sizes)
	if err != nil || len(tracks) == 0 {
		return err
	}
	// Bind the collection whether or not a size needs correcting: a review that
	// keeps a later file and an apply that overwrites it share one plan token.
	if plan.expectedDB[engine], err = fingerprint(ctx, engine); err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "engine-undo-")
	if err != nil {
		return err
	}
	previous := chain.cleanup
	chain.cleanup = func() { previous(); os.RemoveAll(work) }
	image = filepath.Join(work, "m.db")
	if err := copyDatabase(ctx, engine, image); err != nil {
		return err
	}
	corrected, err := correctFileBytes(ctx, lib, image, sizes)
	if err != nil {
		return err
	}
	if corrected {
		plan.databases[engine] = image
	}
	return nil
}

// fileSizes maps every file the undone records changed to its size after the
// undo, keyed by canonicalFile. Files the undo removes or leaves missing have none.
func (p *undoPlan) fileSizes(objects string) (map[string]int64, error) {
	sizes := make(map[string]int64)
	set := func(path, content string) error {
		info, err := os.Stat(content)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		sizes[canonicalFile(path)] = info.Size()
		return nil
	}
	for path := range p.expectedFiles {
		if state, restored := p.files[path]; restored {
			if state.Hash == "" {
				continue
			}
			if err := set(path, filepath.Join(objects, state.Hash)); err != nil {
				return nil, err
			}
			continue
		}
		if err := set(path, path); err != nil {
			return nil, err
		}
	}
	for _, move := range p.moves {
		if err := set(move.To, move.From); err != nil {
			return nil, err
		}
	}
	return sizes, nil
}

// trackFile is a track's stored size and the size of its file after an undo.
type trackFile struct {
	id, stored, size int64
}

// tracksOfFiles lists the tracks of a collection image whose audio is one of
// the files in sizes and whose stored size is known.
func tracksOfFiles(ctx context.Context, lib, database string, sizes map[string]int64) (tracks []trackFile, err error) {
	c, err := open(ctx, database, sqlite.OpenReadOnly)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	cols, err := queryStrings(c, "SELECT name FROM pragma_table_info('Track') WHERE name IN ('id','path','fileBytes')")
	if err != nil || len(cols) != 3 {
		return nil, err
	}
	names := make(map[string]bool, len(sizes))
	for path := range sizes {
		names[filepath.Base(path)] = true
	}
	err = sqlitex.ExecuteTransient(c, "SELECT id, path, fileBytes FROM Track WHERE path<>'' AND fileBytes>0", &sqlitex.ExecOptions{ResultFunc: func(s *sqlite.Stmt) error {
		path := filepath.FromSlash(s.ColumnText(1))
		if !names[filepath.Base(path)] {
			return nil
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(lib, path)
		}
		if size, ok := sizes[canonicalFile(path)]; ok {
			tracks = append(tracks, trackFile{id: s.ColumnInt64(0), stored: s.ColumnInt64(2), size: size})
		}
		return nil
	}})
	return tracks, err
}

// correctFileBytes reports whether any track of the image needed a new size.
func correctFileBytes(ctx context.Context, lib, image string, sizes map[string]int64) (corrected bool, err error) {
	tracks, err := tracksOfFiles(ctx, lib, image, sizes)
	if err != nil {
		return false, err
	}
	tracks = slices.DeleteFunc(tracks, func(t trackFile) bool { return t.stored == t.size })
	if len(tracks) == 0 {
		return false, nil
	}
	c, err := open(ctx, image, sqlite.OpenReadWrite)
	if err != nil {
		return false, err
	}
	defer c.Close()
	restoreTriggers, err := suspendTriggers(c)
	if err != nil {
		return false, err
	}
	for _, track := range tracks {
		if err := sqlitex.ExecuteTransient(c, "UPDATE Track SET fileBytes=? WHERE id=?", &sqlitex.ExecOptions{Args: []any{track.size, track.id}}); err != nil {
			return false, err
		}
	}
	return true, restoreTriggers()
}

// canonicalFile resolves the folder of a file that may not exist, so a stored
// path and a history path that reach it through different links compare equal.
func canonicalFile(path string) string {
	if dir, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		return filepath.Join(dir, filepath.Base(path))
	}
	return filepath.Clean(path)
}
