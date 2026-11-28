package history

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"

	"github.com/alexgorbatchev/engine-cli/internal/companion"
	"github.com/alexgorbatchev/engine-cli/internal/intakecontrol"
	"github.com/alexgorbatchev/engine-cli/internal/intakestate"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/watchcontrol"

	"zombiezen.com/go/sqlite"
	"zombiezen.com/go/sqlite/sqlitex"
)

type undoPlan struct {
	paired        bool
	library       string
	moves         []fileMove
	databases     map[string]string
	files         map[string]fileState
	fileChanges   map[string]FileChange
	expectedDB    map[string]string
	expectedFiles map[string]fileState
}

func prepareUndo(ctx context.Context, lib, dir string, e *Entry, force bool) (*undoPlan, func(), error) {
	policy := refuseConflicts
	if force {
		policy = overwriteConflicts
	}
	return prepareUndoWith(ctx, lib, dir, e, prepareOptions{policy: policy})
}

// prepareOptions shape one record's undo plan. current maps a database path to
// the image an earlier record of the same undo already produced, so several
// records chain; conflicts collects every later change the undo meets.
type prepareOptions struct {
	policy     conflictPolicy
	exclusions []exclusion
	current    map[string]string
	conflicts  *[]planConflict
	// history lists every entry, so file tag values can be traced through the
	// writes after the record; readTags reads them when history cannot.
	history  []Entry
	readTags FileTagReader
	// undone names every record this undo takes back, so a record undone with
	// it never counts as a later change to keep.
	undone map[string]bool
}

// laterDatabaseImages lists the images of database path before and after each
// change recorded after e, other than the records this undo also takes back.
func (o prepareOptions) laterDatabaseImages(e *Entry, path string) []laterImages {
	var result []laterImages
	for _, later := range o.history {
		if later.ID == e.ID || o.undone[later.ID] || later.After == nil || !later.Created.After(e.Created) {
			continue
		}
		before, after := later.Before.Databases[path], later.After.Databases[path]
		if before.Path == "" || after.Path == "" || before.Hash == after.Hash {
			continue
		}
		result = append(result, laterImages{before: before.Path, after: after.Path})
	}
	return result
}

// planConflict is one later change an undo plan met, in one record.
type planConflict struct {
	record   *Entry
	database string
	current  string
	image    imageConflict
	file     string
	move     bool
	// values are a file conflict's tag values, worked out for reviews.
	values *fileValues
}

// fileTagsOperation writes embedded tags and only the track info values taken
// from the files, so undoing it never takes back a later track info edit.
const fileTagsOperation = "track.tags.edit"

func (o prepareOptions) record(c planConflict) {
	if o.conflicts != nil {
		*o.conflicts = append(*o.conflicts, c)
	}
}

func prepareUndoWith(ctx context.Context, lib, dir string, e *Entry, opts prepareOptions) (*undoPlan, func(), error) {
	force := opts.policy == overwriteConflicts
	work, err := os.MkdirTemp("", "engine-undo-")
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() { os.RemoveAll(work) }
	p := &undoPlan{library: lib, databases: make(map[string]string), files: make(map[string]fileState), fileChanges: make(map[string]FileChange), expectedDB: make(map[string]string), expectedFiles: make(map[string]fileState)}
	fail := func(err error) (*undoPlan, func(), error) { cleanup(); return nil, nil, err }
	moveForce := force
	if opts.conflicts != nil {
		// A moved file cannot keep a later edit, so a review reports the
		// conflict as blocking and plans the move as Undo anyway would.
		probe := &undoPlan{expectedFiles: map[string]fileState{}}
		if err := probe.prepareMoves(e, false); err != nil {
			if progress.ErrorCode(err) != UndoConflictCode {
				return fail(err)
			}
			for _, m := range e.Moves {
				opts.record(planConflict{record: e, file: m.To, move: true})
			}
			moveForce = true
		}
	}
	if err = p.prepareMoves(e, moveForce); err != nil {
		return fail(err)
	}
	// sizes holds the size each changed file has once the plan applies, so the
	// tracks that use it can record the size of the file they will point at.
	sizes := make(map[string]int64)
	for _, path := range changedKeys(e.Before.Files, e.After.Files) {
		current, err := fileHash(path)
		if err != nil {
			return fail(err)
		}
		// Expect every affected file's current state, kept or not, so a plan
		// token binds the same state whatever the apply does with conflicts.
		p.expectedFiles[path] = current
		var values *fileValues
		resolve := func() fileValues {
			if values == nil {
				v := resolveFileValues(ctx, lib, dir, opts.history, e, path, current, opts.readTags)
				values = &v
			}
			return *values
		}
		if current != e.After.Files[path] {
			conflict := planConflict{record: e, file: path}
			if opts.conflicts != nil {
				resolve()
				conflict.values = values
			}
			opts.record(conflict)
			if opts.policy == keepConflicts {
				if current.Hash != "" {
					if info, err := os.Stat(path); err == nil {
						sizes[path] = info.Size()
					}
				}
				continue
			}
			if !force {
				return fail(undoConflict("undo conflict: file %s changed after this operation; inspect before using --force", path))
			}
		}
		p.files[path] = e.Before.Files[path]
		if v := resolve(); !v.untracked {
			id, title := fileTrack(ctx, lib, opts.history, e, path)
			if fc, ok := v.restoreChange(path, id, title); ok {
				p.fileChanges[path] = fc
			}
		}
		if state := p.files[path]; state.Hash != "" {
			object := filepath.Join(dir, "objects", state.Hash)
			saved, err := fileHash(object)
			if err != nil || saved.Hash != state.Hash {
				return fail(fmt.Errorf("saved file %s is missing or damaged", state.Hash))
			}
			info, err := os.Stat(object)
			if err != nil {
				return fail(err)
			}
			sizes[path] = info.Size()
		}
	}
	paths := make(map[string]bool)
	for path := range e.Before.Databases {
		paths[path] = true
	}
	for path := range e.After.Databases {
		paths[path] = true
	}
	queue := filepath.Join(lib, ".engine-cli", companion.IntakeName)
	watch := filepath.Join(lib, ".engine-cli", companion.WatchName)
	p.paired = paths[queue] || paths[watch]
	if p.paired {
		paths[queue], paths[watch] = true, true
	}
	for path := range paths {
		before, after := e.Before.Databases[path], e.After.Databases[path]
		paired := p.paired && (path == queue || path == watch)
		if before.Hash == after.Hash && !paired {
			continue
		}
		for _, saved := range []databaseState{before, after} {
			if saved.Hash == "" {
				continue
			}
			digest, err := fingerprint(ctx, saved.Path)
			if err != nil || digest != saved.Hash {
				return fail(fmt.Errorf("saved database %s is missing or damaged", saved.Path))
			}
		}
		// An earlier record of the same undo may already have replaced this
		// database; plan against that image instead of the live file.
		source, chained := opts.current[path]
		if !chained {
			source = path
		}
		current := ""
		if source != "" {
			if _, err := os.Stat(source); err == nil {
				current, err = fingerprint(ctx, source)
				if err != nil {
					return fail(err)
				}
			} else if !os.IsNotExist(err) {
				return fail(err)
			}
		}
		p.expectedDB[path] = current
		// Whole-database replacements cannot keep a later change: a review
		// reports it as blocking and plans as Undo anyway would.
		wholeForce := force || opts.conflicts != nil
		if before.Hash == "" {
			if current != after.Hash {
				opts.record(planConflict{record: e, database: path, current: source, image: imageConflict{wide: true}})
				if !wholeForce {
					return fail(undoConflict("undo conflict: database %s changed", path))
				}
			}
			p.databases[path] = ""
			continue
		}
		image := filepath.Join(work, hashText(path)+".db")
		if paired || current == "" || after.Hash == "" {
			if current != after.Hash {
				opts.record(planConflict{record: e, database: path, current: source, image: imageConflict{wide: true}})
				if !wholeForce {
					return fail(undoConflict("undo conflict: database %s was replaced or removed", path))
				}
			}
			if err = copyDatabase(ctx, before.Path, image); err != nil {
				return fail(err)
			}
		} else {
			if err = checkTrackIdentities(ctx, before.Path, after.Path, source); err != nil {
				return fail(err)
			}
			var found []imageConflict
			imageOpts := imageOptions{policy: opts.policy, conflicts: &found, review: opts.conflicts != nil}
			if path == filepath.Join(lib, "Database2", "m.db") {
				imageOpts.exclusions = opts.exclusions
				imageOpts.keepLaterTrackInfo = e.Operation == fileTagsOperation
				imageOpts.later = opts.laterDatabaseImages(e, path)
			}
			err = restoreImageWith(ctx, source, before.Path, after.Path, image, imageOpts)
			for _, c := range found {
				opts.record(planConflict{record: e, database: path, current: source, image: c})
			}
			if err != nil {
				return fail(err)
			}
		}
		p.databases[path] = image
	}
	if e.Scope.capturesDatabases() && len(changedKeys(e.Before.Files, e.After.Files)) > 0 {
		if err := p.matchFileBytes(ctx, work, opts.current, sizes); err != nil {
			return fail(err)
		}
	}
	return p, cleanup, nil
}

// matchFileBytes makes each track that uses a changed file record the size the
// file has once the plan applies: the restored bytes, or the file as it stays
// when the plan keeps a later change. The record's own database change cannot
// do this when the record left the size alone but a later write changed it.
//
// The plan always expects the collection database it reads the sizes from, so
// a reviewed plan's token binds the same database state whether the apply
// keeps a later file, needing no size change, or restores the saved file.
func (p *undoPlan) matchFileBytes(ctx context.Context, work string, current map[string]string, sizes map[string]int64) error {
	engine := filepath.Join(p.library, "Database2", "m.db")
	image, planned := p.databases[engine]
	if planned && image == "" {
		return nil
	}
	if !planned {
		source, chained := current[engine]
		if !chained {
			source = engine
		}
		if _, err := os.Stat(source); err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if !chained {
			digest, err := fingerprint(ctx, source)
			if err != nil {
				return err
			}
			p.expectedDB[engine] = digest
		}
		if len(sizes) == 0 {
			return nil
		}
		updates, err := fileBytesUpdates(ctx, source, p.library, sizes)
		if err != nil || len(updates) == 0 {
			return err
		}
		image = filepath.Join(work, hashText(engine)+".db")
		if err := copyDatabase(ctx, source, image); err != nil {
			return err
		}
		p.databases[engine] = image
	}
	updates, err := fileBytesUpdates(ctx, image, p.library, sizes)
	if err != nil || len(updates) == 0 {
		return err
	}
	c, err := open(ctx, image, sqlite.OpenReadWrite)
	if err != nil {
		return err
	}
	defer c.Close()
	return withoutTriggers(c, func() error {
		for id, size := range updates {
			if err := sqlitex.ExecuteTransient(c, "UPDATE Track SET fileBytes=? WHERE id=?", &sqlitex.ExecOptions{Args: []any{size, id}}); err != nil {
				return err
			}
		}
		return nil
	})
}

// fileBytesUpdates lists the tracks in database whose file is one of sizes and
// whose fileBytes differs from that size.
func fileBytesUpdates(ctx context.Context, database, lib string, sizes map[string]int64) (map[int64]int64, error) {
	c, err := open(ctx, database, sqlite.OpenReadOnly)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	cols, err := queryStrings(c, "SELECT name FROM pragma_table_info('Track') WHERE name IN ('path','fileBytes')")
	if err != nil || len(cols) != 2 {
		return nil, err
	}
	updates := make(map[int64]int64)
	err = sqlitex.ExecuteTransient(c, "SELECT id, path, fileBytes FROM Track WHERE path IS NOT NULL AND path <> ''", &sqlitex.ExecOptions{ResultFunc: func(s *sqlite.Stmt) error {
		path := filepath.FromSlash(s.ColumnText(1))
		if !filepath.IsAbs(path) {
			path = filepath.Join(lib, path)
		}
		size, ok := sizes[filepath.Clean(path)]
		if !ok {
			return nil
		}
		if s.ColumnType(2) == sqlite.TypeInteger && s.ColumnInt64(2) == size {
			return nil
		}
		updates[s.ColumnInt64(0)] = size
		return nil
	}})
	return updates, err
}

func (p *undoPlan) apply(ctx context.Context, objects string) error {
	if p.paired {
		return intakestate.With(ctx, p.library, func(ctx context.Context) error {
			return p.applyHeld(ctx, objects)
		})
	}
	return p.applyHeld(ctx, objects)
}

func (p *undoPlan) applyHeld(ctx context.Context, objects string) (err error) {
	// Recheck all inputs before the first write; --force applies to known
	// conflicts, never to changes racing with preparation of this undo.
	for path, want := range p.expectedFiles {
		got, err := fileHash(path)
		if err != nil {
			return err
		}
		if got != want {
			return fmt.Errorf("file changed while preparing undo: %s", path)
		}
	}
	for path, want := range p.expectedDB {
		got := ""
		if _, err := os.Stat(path); err == nil {
			got, err = fingerprint(ctx, path)
			if err != nil {
				return err
			}
		} else if !os.IsNotExist(err) {
			return err
		}
		if got != want {
			return fmt.Errorf("database changed while preparing undo: %s", path)
		}
	}
	var fence int64
	if p.paired {
		queue := filepath.Join(p.library, ".engine-cli", companion.IntakeName)
		watch := filepath.Join(p.library, ".engine-cli", companion.WatchName)
		if image := p.databases[watch]; image != "" {
			if err := watchcontrol.ValidateDatabase(ctx, image, p.databases[queue]); err != nil {
				return err
			}
		}
		// Capture the complete current pair before any live file/database write.
		// Undo of this replacement must retain presence as well as absence.
		for _, path := range []string{queue, watch} {
			if err := PreserveDatabase(ctx, path); err != nil {
				return err
			}
		}
		fence, err = watchcontrol.Fence(ctx, p.library, p.databases[watch])
		if err != nil {
			return err
		}
		// The authority fence is durable and subsequent writes span independent
		// images. A later failure must retain the complete pending Before pair.
		defer func() {
			if err != nil {
				err = errors.Join(err, RequireRecovery(ctx))
			}
		}()
	}
	beforeMove := make(map[string]bool)
	for _, move := range p.moves {
		if state, ok := p.files[move.To]; ok {
			if err := restoreAffected(ctx, move.To, objects, state); err != nil {
				return err
			}
			beforeMove[move.To] = true
		}
	}
	for _, move := range p.moves {
		if err := os.MkdirAll(filepath.Dir(move.To), 0755); err != nil {
			return err
		}
		if err := MoveFile(ctx, move.From, move.To); err != nil {
			return err
		}
	}
	for path, state := range p.files {
		if beforeMove[path] {
			continue
		}
		if err := restoreAffected(ctx, path, objects, state); err != nil {
			return err
		}
		if fc, ok := p.fileChanges[path]; ok {
			if err := RecordFileChange(ctx, fc); err != nil {
				return err
			}
		}
	}
	for path, image := range p.databases {
		if err := PreserveDatabase(ctx, path); err != nil {
			return err
		}
		if image == "" {
			if err := removeDatabase(path); err != nil {
				return err
			}
		} else {
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				return err
			}
			if err := copyDatabase(ctx, image, path); err != nil {
				return err
			}
			if path == filepath.Join(p.library, ".engine-cli", companion.IntakeName) {
				if err := intakecontrol.Restored(ctx, p.library); err != nil {
					return err
				}
			}
		}
	}
	if p.paired {
		return watchcontrol.Restored(ctx, p.library, fence)
	}
	return nil
}

func restoreAffected(ctx context.Context, path, objects string, state fileState) error {
	if err := Preserve(ctx, path); err != nil {
		return err
	}
	return restoreFile(ctx, path, objects, state)
}

func changedEntities(ctx context.Context, e *Entry) ([]Entity, error) {
	byID := make(map[string]Entity)
	for path, after := range e.After.Databases {
		before := e.Before.Databases[path]
		if before.Hash == after.Hash || before.Path == "" {
			continue
		}
		delta, err := changeset(ctx, before.Path, after.Path)
		if err != nil {
			return nil, err
		}
		if len(delta) == 0 {
			continue
		}
		it, err := sqlite.NewChangesetIterator(bytes.NewReader(delta))
		if err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(e.Library, path)
		if err != nil {
			it.Close()
			return nil, err
		}
		err = collectEntities(ctx, e.LibraryID+"\x00"+rel, before.Path, after.Path, it, byID)
		closeErr := it.Close()
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, closeErr
		}
	}
	result := make([]Entity, 0, len(byID))
	for _, entity := range byID {
		result = append(result, entity)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result, nil
}

func collectEntities(ctx context.Context, lib, before, after string, it *sqlite.ChangesetIterator, entities map[string]Entity) error {
	for {
		more, err := it.Next()
		if err != nil {
			return err
		}
		if !more {
			return nil
		}
		op, err := it.Operation()
		if err != nil {
			return err
		}
		keys, err := it.PrimaryKey()
		if err != nil {
			return err
		}
		var key []string
		for i, pk := range keys {
			if !pk {
				continue
			}
			v, err := it.Old(i)
			if op.Type == sqlite.OpInsert {
				v, err = it.New(i)
			}
			if err != nil {
				return err
			}
			kind := v.Type()
			var value string
			if kind == sqlite.TypeBlob {
				value = hex.EncodeToString(v.Blob())
			} else if kind == sqlite.TypeFloat {
				value = strconv.FormatFloat(v.Float(), 'g', -1, 64)
			} else if kind == sqlite.TypeText {
				value = hex.EncodeToString([]byte(v.Text()))
			} else {
				value = v.Text()
			}
			key = append(key, fmt.Sprintf("%s:%s", kind, value))
		}
		encoded, err := json.Marshal(key)
		if err != nil {
			return err
		}
		identity := string(encoded)
		if op.TableName == "Track" {
			v, err := it.Old(0)
			source := before
			if op.Type == sqlite.OpInsert {
				v, err = it.New(0)
				source = after
			}
			if err != nil {
				return err
			}
			natural, _, err := trackIdentity(ctx, source, v.Int64())
			if err != nil {
				return err
			}
			if natural != "" {
				identity = natural
			}
		}
		id := hashText(lib + "\x00" + op.TableName + "\x00" + identity)
		entities[id] = Entity{ID: id, Table: op.TableName, Key: identity}
		if op.TableName == "PlaylistEntity" {
			for _, source := range []string{before, after} {
				v, err := it.Old(0)
				if op.Type == sqlite.OpInsert {
					v, err = it.New(0)
				}
				if err != nil {
					return err
				}
				if err = membershipEntities(ctx, lib, source, v.Int64(), entities); err != nil {
					return err
				}
			}
		}
	}
}

func trackIdentity(ctx context.Context, path string, id int64) (identity string, present bool, err error) {
	c, err := open(ctx, path, sqlite.OpenReadOnly)
	if err != nil {
		return "", false, err
	}
	defer c.Close()
	cols, err := queryStrings(c, "SELECT name FROM pragma_table_info('Track') WHERE name IN ('originDatabaseUuid','originTrackId')")
	if err != nil {
		return "", false, err
	}
	if len(cols) != 2 {
		return "", false, nil
	}
	ids, err := queryStrings(c, "SELECT CASE WHEN originDatabaseUuid<>'' AND originTrackId>0 THEN json_array(originDatabaseUuid,originTrackId) ELSE '' END FROM Track WHERE id=?", id)
	if err != nil {
		return "", false, err
	}
	if len(ids) == 0 {
		return "", false, nil
	}
	return ids[0], true, nil
}

func checkTrackIdentities(ctx context.Context, before, after, current string) error {
	delta, err := changeset(ctx, before, after)
	if err != nil || len(delta) == 0 {
		return err
	}
	it, err := sqlite.NewChangesetIterator(bytes.NewReader(delta))
	if err != nil {
		return err
	}
	defer it.Close()
	for {
		more, err := it.Next()
		if err != nil {
			return err
		}
		if !more {
			return nil
		}
		op, err := it.Operation()
		if err != nil {
			return err
		}
		if op.TableName != "Track" {
			continue
		}
		v, err := it.Old(0)
		source := after
		if op.Type == sqlite.OpDelete {
			source = before
		}
		if op.Type == sqlite.OpInsert {
			v, err = it.New(0)
		}
		if err != nil {
			return err
		}
		want, _, err := trackIdentity(ctx, source, v.Int64())
		if err != nil {
			return err
		}
		got, present, err := trackIdentity(ctx, current, v.Int64())
		if err != nil {
			return err
		}
		if want != "" && got == "" && present {
			return fmt.Errorf("track ID %d has lost its persistent identity; --force cannot resolve it", v.Int64())
		}
		if want != "" && got != "" && got != want {
			return fmt.Errorf("track ID %d now belongs to a different entity; --force cannot override ambiguous identity", v.Int64())
		}
	}
}
