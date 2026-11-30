package history

import (
	"context"
	"os"
	"path/filepath"

	"zombiezen.com/go/sqlite"
	"zombiezen.com/go/sqlite/sqlitex"
)

// matchFileBytes sets fileBytes of every track whose audio file the undone
// records changed to the size of the file the undo leaves there. The rows alone
// cannot carry it: a write that left the size unchanged recorded no size to
// restore, and a row kept for a later change or an exclusion still describes
// the replaced file. Rows without a known size stay as the undo leaves them.
func (chain *chainedPlan) matchFileBytes(ctx context.Context, lib, dir string, targets []*Entry) error {
	plan := chain.plan
	engine := filepath.Join(lib, "Database2", "m.db")
	image, planned := plan.databases[engine]
	if !planned {
		if plan.expectedDB[engine] == "" {
			return nil
		}
		image = engine
	}
	if image == "" {
		return nil
	}
	if err := plan.expectUndoneFiles(dir, targets); err != nil {
		return err
	}
	sizes, err := plan.fileSizes(filepath.Join(dir, "objects"))
	if err != nil {
		return err
	}
	tracks, err := mismatchedTracks(ctx, lib, image, sizes)
	if err != nil || len(tracks) == 0 {
		return err
	}
	if !planned {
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
		plan.databases[engine] = image
	}
	return setFileBytes(ctx, image, tracks)
}

// expectUndoneFiles adds the files of the records a redo's undo reversed. An
// undo that kept a later edit of a file recorded no change of it, only the size
// it left on the row, so the redo must look at that file again.
func (p *undoPlan) expectUndoneFiles(dir string, targets []*Entry) error {
	var ids []string
	for _, t := range targets {
		ids = append(ids, t.undoneIDs()...)
	}
	if len(ids) == 0 {
		return nil
	}
	all, err := entries(dir)
	if err != nil {
		return err
	}
	byID := make(map[string]*Entry, len(all))
	for i := range all {
		byID[all[i].ID] = &all[i]
	}
	for len(ids) > 0 {
		e := byID[ids[0]]
		delete(byID, ids[0])
		ids = ids[1:]
		if e == nil || e.After == nil {
			continue
		}
		ids = append(ids, e.undoneIDs()...)
		for _, path := range e.affectedFiles() {
			if _, ok := p.expectedFiles[path]; ok {
				continue
			}
			// The undone records do not own this file, so a link may stand there.
			path = physicalPath(path)
			if p.expectedFiles[path], err = fileHash(path); err != nil {
				return err
			}
		}
	}
	return nil
}

// fileSizes maps every file the plan expects to its size after the undo, keyed
// by physicalPath. Files the undo removes or leaves missing have none.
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
		sizes[physicalPath(path)] = info.Size()
		return nil
	}
	for path := range p.expectedFiles {
		content := path
		if state, restored := p.files[path]; restored {
			if state.Hash == "" {
				continue
			}
			content = filepath.Join(objects, state.Hash)
		}
		if err := set(path, content); err != nil {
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

// mismatchedTracks maps the ID of every track of a collection image whose known
// stored size differs from its file's entry in sizes to that size.
func mismatchedTracks(ctx context.Context, lib, database string, sizes map[string]int64) (map[int64]int64, error) {
	if len(sizes) == 0 {
		return nil, nil
	}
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
	tracks := make(map[int64]int64)
	err = sqlitex.ExecuteTransient(c, "SELECT id, path, fileBytes FROM Track WHERE path<>'' AND fileBytes>0", &sqlitex.ExecOptions{ResultFunc: func(s *sqlite.Stmt) error {
		path := filepath.FromSlash(s.ColumnText(1))
		if !filepath.IsAbs(path) {
			path = filepath.Join(lib, path)
		}
		// Only a link to a file can give it another name.
		if !names[filepath.Base(path)] {
			if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
				return nil
			}
		}
		if size, ok := sizes[physicalPath(path)]; ok && size != s.ColumnInt64(2) {
			tracks[s.ColumnInt64(0)] = size
		}
		return nil
	}})
	return tracks, err
}

// setFileBytes stores new sizes in an offline image, by track ID. A corrected
// size is not a track edit, so no trigger fires.
func setFileBytes(ctx context.Context, image string, sizes map[int64]int64) (err error) {
	c, err := open(ctx, image, sqlite.OpenReadWrite)
	if err != nil {
		return err
	}
	defer c.Close()
	end, err := sqlitex.ImmediateTransaction(c)
	if err != nil {
		return err
	}
	defer end(&err)
	restoreTriggers, err := suspendTriggers(c)
	if err != nil {
		return err
	}
	for id, size := range sizes {
		if err = sqlitex.Execute(c, "UPDATE Track SET fileBytes=? WHERE id=?", &sqlitex.ExecOptions{Args: []any{size, id}}); err != nil {
			return err
		}
	}
	return restoreTriggers()
}

// maxPathLinks stops a chain of links that point at each other.
const maxPathLinks = 40

// physicalPath resolves every link of a path whose file or folders may not
// exist, so a stored path and a history path of the same file compare equal.
func physicalPath(path string) string {
	for range maxPathLinks {
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			return resolved
		}
		dir := filepath.Dir(path)
		if dir == path {
			return path
		}
		path = filepath.Join(physicalPath(dir), filepath.Base(path))
		target, err := os.Readlink(path)
		if err != nil {
			return path
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		path = target
	}
	return path
}
