package history

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"zombiezen.com/go/sqlite"
	"zombiezen.com/go/sqlite/sqlitex"
)

// trackProvenance decides, for every Track column a record in an undo
// changed, which change set the column's current value: its owner. One
// provenance serves the whole undo, every record in it, under every policy.
//
// It replays the collection database images of the history once, oldest
// first, from the oldest record the undo takes back:
//
//   - a write that changes a column owns it; each record the undo takes back
//     counts as a write, even one that is itself an undo;
//   - an undo that changes a column gives it back to the owner it had before
//     the entry it undid changed it. It follows the undone entries newest first
//     while each still owns the column, which is what an undo that kept later
//     edits does, and takes the owner before the oldest of them when the value
//     shows the undo overwrote a later edit instead. When neither matches the
//     value it wrote, the undo owns the column itself;
//   - a value that differs from the one the previous recorded change left is an
//     outside edit, such as one made in Engine DJ Desktop, which owns it;
//   - a change whose saved images are missing makes every column of the rows it
//     may have changed unknown.
//
// As the undo plans its records, newest first, each record's actual effect on
// the plan's database image is replayed as an undo of that record, so an
// older record sees the owners the newer ones leave: a column a newer record
// handed back to an unselected change keeps belonging to it.
//
// A record's undo restores a column only while the record owns it.
type trackProvenance struct {
	path    string
	history []Entry
	targets []*Entry
	// position orders the replayed entries, and the plan's own steps after them.
	position map[string]int
	rows     map[string]*provenanceRow
	order    []*provenanceRow
	byEntity map[string][]*provenanceRow
	replayed bool
	err      error
	// opened counts the snapshot pairs the replay read, and walked the owners an
	// undo step looked up, so tests can bound the work of a long history.
	opened, walked int
}

type ownerKind uint8

const (
	entryOwner ownerKind = iota
	// baseOwner holds a value from before the oldest record the undo takes back.
	baseOwner
	outsideOwner
	unknownOwner
)

// owner is one setter of a column value. entry names the entry that wrote it,
// or whose images are missing; value is what it wrote when known.
type owner struct {
	kind  ownerKind
	entry string
	value any
	known bool
}

// columnState is one Track column's replay state. prev and result index, by
// entry, the owners the column had before and after that entry changed it.
type columnState struct {
	owner        *owner
	value        any
	known        bool
	prev, result map[string]*owner
}

func (s *columnState) step(entry string, next *owner) {
	if s.prev == nil {
		s.prev, s.result = map[string]*owner{}, map[string]*owner{}
	}
	s.prev[entry], s.result[entry] = s.owner, next
	s.owner = next
}

// provenanceRow is one Track row the undo changes. entities names it the way
// history entries record their changed entities.
type provenanceRow struct {
	key      []any
	columns  map[string]*columnState
	entities map[string]bool
}

func (r *provenanceRow) column(name string) *columnState {
	s, ok := r.columns[name]
	if !ok {
		s = &columnState{owner: &owner{kind: baseOwner}}
		r.columns[name] = s
	}
	return s
}

// provenanceStep is one change to the collection database: a history entry, or
// the plan's undo of a record. Its images are empty when they cannot be read.
type provenanceStep struct {
	id     string
	undoes []string
	write  bool
	before string
	after  string
}

func newTrackProvenance(path string, history []Entry, targets []*Entry) *trackProvenance {
	return &trackProvenance{path: path, history: history, targets: targets, position: map[string]int{}, rows: map[string]*provenanceRow{}}
}

// columnDecision identifies the columns a later change set or whose current
// value history cannot account for. An empty owner denotes an outside edit,
// a value predating the retained history, or missing evidence.
type columnDecision struct {
	key     []any
	columns []string
	owners  map[string]string
}

func (d columnDecision) sharedOwner(columns []string) string {
	first := d.owners[columns[0]]
	for _, col := range columns[1:] {
		if d.owners[col] != first {
			return ""
		}
	}
	return first
}

// decide says who owns each column record changed on the Track rows in keys,
// in the database source the undo plans against: the live one, or the image
// the newer records of the same undo produced.
func (p *trackProvenance) decide(ctx context.Context, record string, source string, keys [][]any) ([]columnDecision, error) {
	if p == nil || len(keys) == 0 {
		return nil, nil
	}
	if err := p.replay(ctx); err != nil {
		return nil, err
	}
	c, err := open(ctx, source, sqlite.OpenReadOnly)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	cols, keyCols, err := trackColumns(c, "main")
	if err != nil {
		return nil, err
	}
	var result []columnDecision
	for _, key := range keys {
		row := p.rows[keyIdentity(key)]
		if row == nil {
			continue
		}
		values, _, err := readRow(c, "main", "Track", cols, keyCols, key)
		if err != nil {
			return nil, err
		}
		if values == nil {
			continue
		}
		decision := columnDecision{key: key, owners: make(map[string]string)}
		for _, col := range cols {
			s := row.columns[col]
			if s == nil || s.result[record] == nil {
				continue
			}
			s.observe(values[col])
			if s.owner.kind == entryOwner && s.owner.entry == record {
				continue
			}
			decision.columns = append(decision.columns, col)
			if s.owner.kind == entryOwner {
				decision.owners[col] = s.owner.entry
			}
		}
		if len(decision.columns) > 0 {
			result = append(result, decision)
		}
	}
	return result, nil
}

// planned replays the plan's undo of record, which turned the database at
// source into image, so the records the undo plans next see its effect.
func (p *trackProvenance) planned(ctx context.Context, record, source, image string) error {
	if p == nil {
		return nil
	}
	if err := p.replay(ctx); err != nil || len(p.order) == 0 {
		return err
	}
	step := provenanceStep{id: "\x00plan\x00" + record, undoes: []string{record}}
	if _, err := os.Stat(source); err == nil && image != "" {
		step.before, step.after = source, image
	}
	p.position[step.id] = len(p.position)
	return p.apply(ctx, step, p.order)
}

// observe compares a column's value with the one the replay expects; a
// different value is an outside edit.
func (s *columnState) observe(value any) {
	if s.known && !sameCell(value, s.value) {
		s.owner = &owner{kind: outsideOwner, value: value, known: true}
	}
	if s.owner.kind == baseOwner && !s.owner.known {
		s.owner.value, s.owner.known = value, true
	}
	s.value, s.known = value, true
}

// replay reads the history once, on the first decision of the undo.
func (p *trackProvenance) replay(ctx context.Context) error {
	if p.replayed {
		return p.err
	}
	p.replayed = true
	p.err = p.replayHistory(ctx)
	return p.err
}

func (p *trackProvenance) replayHistory(ctx context.Context) error {
	if len(p.targets) == 0 {
		return nil
	}
	oldest := p.targets[0]
	targets := make(map[string]bool, len(p.targets))
	for _, t := range p.targets {
		targets[t.ID] = true
		if t.Created.Before(oldest.Created) {
			oldest = t
		}
	}
	for _, t := range p.targets {
		if err := p.track(ctx, t); err != nil {
			return err
		}
	}
	if len(p.order) == 0 {
		return nil
	}
	if err := p.identify(ctx); err != nil {
		return err
	}
	p.byEntity = make(map[string][]*provenanceRow, len(p.order))
	for _, row := range p.order {
		for identity := range row.entities {
			p.byEntity[identity] = append(p.byEntity[identity], row)
		}
	}
	// The records undone come from the request, which holds a recovered
	// record's state after it; the other entries from the history.
	later := slices.Clone(p.targets)
	for i := range p.history {
		e := &p.history[i]
		if e.After == nil || targets[e.ID] || !e.Created.After(oldest.Created) {
			continue
		}
		later = append(later, e)
	}
	slices.SortStableFunc(later, func(a, b *Entry) int { return a.Created.Compare(b.Created) })
	for _, e := range later {
		p.position[e.ID] = len(p.position)
		before, after := e.Before.Databases[p.path], e.After.Databases[p.path]
		if before.Hash == after.Hash {
			continue
		}
		rows := p.touched(e)
		if len(rows) == 0 {
			continue
		}
		step := provenanceStep{id: e.ID, write: targets[e.ID] || e.State != "complete" || e.UndoOf == ""}
		if !step.write {
			step.undoes = append([]string{e.UndoOf}, e.UndoOfIDs...)
		}
		if readable(before) && readable(after) {
			step.before, step.after = before.Path, after.Path
		}
		if err := p.apply(ctx, step, rows); err != nil {
			return err
		}
	}
	return nil
}

// track adds the Track rows record updated in the collection database.
func (p *trackProvenance) track(ctx context.Context, record *Entry) error {
	before, after := record.Before.Databases[p.path], record.After.Databases[p.path]
	if before.Path == "" || after.Path == "" || before.Hash == after.Hash {
		return nil
	}
	delta, err := changeset(ctx, before.Path, after.Path)
	if err != nil || len(delta) == 0 {
		return err
	}
	keys, err := updatedTrackRows(delta)
	if err != nil {
		return err
	}
	for _, key := range keys {
		id := keyIdentity(key)
		if p.rows[id] == nil {
			row := &provenanceRow{key: key, columns: map[string]*columnState{}, entities: map[string]bool{id: true}}
			p.rows[id] = row
			p.order = append(p.order, row)
		}
	}
	return nil
}

// identify names each tracked row as history entries record it: by its primary
// key, or by its persistent identity as the records and the library know it.
// It also starts every row's columns, so a change whose images are missing
// makes each of them unknown.
func (p *trackProvenance) identify(ctx context.Context) error {
	sources := []string{p.path}
	for _, t := range p.targets {
		sources = append(sources, t.Before.Databases[p.path].Path, t.After.Databases[p.path].Path)
	}
	started := false
	for _, source := range sources {
		if source == "" {
			continue
		}
		if _, err := os.Stat(source); err != nil {
			continue
		}
		c, err := open(ctx, source, sqlite.OpenReadOnly)
		if err != nil {
			return err
		}
		err = p.identifyIn(c, !started)
		started = true
		if closeErr := c.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (p *trackProvenance) identifyIn(c *sqlite.Conn, start bool) error {
	cols, keyCols, err := trackColumns(c, "main")
	if err != nil {
		return err
	}
	if start {
		for _, row := range p.order {
			for _, col := range cols {
				if !slices.Contains(keyCols, col) {
					row.column(col)
				}
			}
		}
	}
	if !slices.Contains(cols, "originDatabaseUuid") || !slices.Contains(cols, "originTrackId") {
		return nil
	}
	for _, row := range p.order {
		id, ok := row.key[0].(int64)
		if len(row.key) != 1 || !ok {
			continue
		}
		err := sqlitex.Execute(c, "SELECT CASE WHEN originDatabaseUuid<>'' AND originTrackId>0 THEN json_array(originDatabaseUuid,originTrackId) ELSE '' END FROM Track WHERE id=?", &sqlitex.ExecOptions{
			Args: []any{id},
			ResultFunc: func(s *sqlite.Stmt) error {
				if natural := s.ColumnText(0); natural != "" {
					row.entities[natural] = true
				}
				return nil
			},
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// touched lists the tracked rows entry may have changed. An entry whose
// recorded entities show it changed collection rows names every one it
// changed, so the rows it does not name are left out without reading its
// images; an entry without them may have changed any row.
func (p *trackProvenance) touched(e *Entry) []*provenanceRow {
	rel, err := filepath.Rel(e.Library, p.path)
	if err != nil {
		return p.order
	}
	prefix := e.LibraryID + "\x00" + rel + "\x00"
	recorded := false
	seen := make(map[*provenanceRow]bool)
	var rows []*provenanceRow
	for _, entity := range e.Entities {
		if hashText(prefix+entity.Table+"\x00"+entity.Key) != entity.ID {
			continue
		}
		recorded = true
		if entity.Table != "Track" {
			continue
		}
		for _, row := range p.byEntity[entity.Key] {
			if !seen[row] {
				rows = append(rows, row)
				seen[row] = true
			}
		}
	}
	if !recorded {
		return p.order
	}
	return rows
}

func readable(s databaseState) bool {
	if s.Path == "" || s.Hash == "" {
		return false
	}
	info, err := os.Stat(s.Path)
	return err == nil && info.Mode().IsRegular()
}

// trackColumns reads the Track columns and primary key of one schema.
func trackColumns(c *sqlite.Conn, schema string) (cols, keyCols []string, err error) {
	if cols, err = queryStrings(c, "SELECT name FROM pragma_table_info('Track', ?) ORDER BY cid", schema); err != nil {
		return nil, nil, err
	}
	keyCols, err = queryStrings(c, "SELECT name FROM pragma_table_info('Track', ?) WHERE pk>0 ORDER BY pk", schema)
	return cols, keyCols, err
}

// apply replays one step on rows.
func (p *trackProvenance) apply(ctx context.Context, step provenanceStep, rows []*provenanceRow) error {
	if step.after == "" {
		for _, row := range rows {
			for _, s := range row.columns {
				s.step(step.id, &owner{kind: unknownOwner, entry: step.id})
				s.known = false
			}
		}
		return nil
	}
	p.opened++
	c, err := open(ctx, step.after, sqlite.OpenReadOnly)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := execAttach(c, step.before); err != nil {
		return err
	}
	beforeCols, beforeKeys, err := trackColumns(c, "previous")
	if err != nil {
		return err
	}
	afterCols, afterKeys, err := trackColumns(c, "main")
	if err != nil {
		return err
	}
	if len(beforeKeys) == 0 || len(afterKeys) == 0 {
		return fmt.Errorf("track table without a primary key in %s", step.after)
	}
	for _, row := range rows {
		before, _, err := readRow(c, "previous", "Track", beforeCols, beforeKeys, row.key)
		if err != nil {
			return err
		}
		after, _, err := readRow(c, "main", "Track", afterCols, afterKeys, row.key)
		if err != nil {
			return err
		}
		for _, col := range afterCols {
			if slices.Contains(afterKeys, col) {
				continue
			}
			p.change(step, row.column(col), before[col], after[col], (before == nil) != (after == nil))
		}
	}
	return nil
}

// change replays one step's change of one column from b to a.
func (p *trackProvenance) change(step provenanceStep, s *columnState, b, a any, presence bool) {
	s.observe(b)
	if !presence && sameCell(b, a) {
		return
	}
	s.value = a
	if step.write {
		s.step(step.id, &owner{kind: entryOwner, entry: step.id, value: a, known: true})
		return
	}
	next := p.returned(step.undoes, s, a)
	if next == nil {
		next = &owner{kind: entryOwner, entry: step.id, value: a, known: true}
	}
	s.step(step.id, next)
}

// returned is the owner an undo of entries, which set the column to value,
// gives it back to, or nil when neither way of undoing them leaves that value.
func (p *trackProvenance) returned(entries []string, s *columnState, value any) *owner {
	var undone []string
	for _, entry := range entries {
		if s.result[entry] != nil && !slices.Contains(undone, entry) {
			undone = append(undone, entry)
		}
	}
	if len(undone) == 0 {
		return nil
	}
	slices.SortFunc(undone, func(a, b string) int { return p.position[b] - p.position[a] })
	// An undo that kept later edits: each undone entry that still owns the
	// column hands it back to its owner before it, newest first.
	kept := s.owner
	for _, entry := range undone {
		p.walked++
		if kept == s.result[entry] {
			kept = s.prev[entry]
		}
	}
	if kept != s.owner && kept.holds(value) {
		return kept
	}
	// An undo that overwrote later edits leaves the value from before the
	// oldest undone entry.
	if forced := s.prev[undone[len(undone)-1]]; forced.holds(value) {
		return forced
	}
	return nil
}

// holds reports whether the owner's value can be value: it is, or it is not
// known.
func (o *owner) holds(value any) bool {
	return !o.known || sameCell(o.value, value)
}
