package history

import (
	"context"
	"os"
	"slices"

	"zombiezen.com/go/sqlite"
)

// Owners that are not history entries. beforeRecord owns a column's value from
// before the undone record; outsideEdit owns a value no recorded change wrote,
// such as an edit made in Engine DJ Desktop; unknownOwner stands for a later
// change whose database images are missing, so what it changed cannot be read.
const (
	beforeRecord = "\x00before"
	outsideEdit  = "\x00outside"
	unknownOwner = "\x00unknown"
)

// trackProvenance decides, for the Track columns an undone record changed,
// which history entry set each column's current value. It replays the
// collection database images of every change recorded after the record:
//
//   - a write takes ownership of every column it changes;
//   - a completed undo returns each column it actually changed to the owner it
//     had before the undone entry took it, so a column the undo left in place
//     (an excluded field, a kept later edit) keeps its owner, and a redo, which
//     undoes the undo, hands the column back to the redone entry;
//   - a value that differs from the one the previous recorded change left, or
//     a live value that differs from the last one, is an outside edit.
//
// Entries the same undo also takes back are not later changes: a column one of
// them owns resolves to the owner it had before that entry.
type trackProvenance struct {
	record   string
	original string
	written  string
	live     string
	steps    []provenanceStep
	request  map[string]bool
}

// provenanceStep is one later change to the collection database. before and
// after are empty when its saved images cannot be read.
type provenanceStep struct {
	id     string
	undoes []string
	before string
	after  string
}

// newTrackProvenance lists the later changes to the database at path, oldest
// first, for undoing e together with the records in request.
func newTrackProvenance(e *Entry, path string, history []Entry, request map[string]bool) *trackProvenance {
	p := &trackProvenance{record: e.ID, original: e.Before.Databases[path].Path, written: e.After.Databases[path].Path, live: path, request: request}
	later := make([]*Entry, 0)
	for i := range history {
		l := &history[i]
		if l.ID == e.ID || l.After == nil || !l.Created.After(e.Created) {
			continue
		}
		later = append(later, l)
	}
	slices.SortStableFunc(later, func(a, b *Entry) int { return a.Created.Compare(b.Created) })
	for _, l := range later {
		before, after := l.Before.Databases[path], l.After.Databases[path]
		if before.Hash == after.Hash {
			continue
		}
		step := provenanceStep{id: l.ID}
		if l.State == "complete" && l.UndoOf != "" {
			step.undoes = append([]string{l.UndoOf}, l.UndoOfIDs...)
		}
		if readable(before) && readable(after) {
			step.before, step.after = before.Path, after.Path
		}
		p.steps = append(p.steps, step)
	}
	return p
}

func readable(s databaseState) bool {
	if s.Path == "" || s.Hash == "" {
		return false
	}
	info, err := os.Stat(s.Path)
	return err == nil && info.Mode().IsRegular()
}

// columnDecision lists, for one Track row, the columns the undone record
// changed that a later change or an outside edit owns, which the undo keeps,
// and the columns whose owner cannot be determined.
type columnDecision struct {
	key        []any
	keep       []string
	unresolved []string
}

// rowProvenance is one row's replay state.
type rowProvenance struct {
	key     []any
	columns []string
	owner   map[string]string
	value   map[string]any
	known   map[string]bool
	// previous[entry][column] is the owner column had before entry took it.
	previous map[string]map[string]string
	// took lists the entries that took a column, oldest first.
	took []string
}

// decide replays the later changes for each Track row in keys. source is the
// database the undo plans against: the live one, or the image the records
// undone before this one in the same undo produced.
func (p *trackProvenance) decide(ctx context.Context, source string, keys [][]any) ([]columnDecision, error) {
	if p == nil || len(keys) == 0 {
		return nil, nil
	}
	cols, keyCols, rows, err := p.start(ctx, keys)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	for _, step := range p.steps {
		if err := p.replay(ctx, step, cols, keyCols, rows); err != nil {
			return nil, err
		}
	}
	c, err := open(ctx, p.live, sqlite.OpenReadOnly)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if err := execAttach(c, source); err != nil {
		return nil, err
	}
	var result []columnDecision
	for _, row := range rows {
		live, _, err := readRow(c, "main", "Track", cols, keyCols, row.key)
		if err != nil {
			return nil, err
		}
		planned, _, err := readRow(c, "previous", "Track", cols, keyCols, row.key)
		if err != nil {
			return nil, err
		}
		if live == nil || planned == nil {
			continue
		}
		decision := columnDecision{key: row.key}
		for _, col := range row.columns {
			// A record undone earlier in the same undo already took back
			// whatever later value the column had.
			if !sameCell(planned[col], live[col]) {
				continue
			}
			if row.known[col] && !sameCell(live[col], row.value[col]) {
				row.owner[col] = outsideEdit
			}
			switch p.resolve(row, col) {
			case p.record, beforeRecord:
			case unknownOwner:
				decision.unresolved = append(decision.unresolved, col)
			default:
				decision.keep = append(decision.keep, col)
			}
		}
		if len(decision.keep) > 0 || len(decision.unresolved) > 0 {
			result = append(result, decision)
		}
	}
	return result, nil
}

// start reads which columns the record changed on each row, all owned by it.
func (p *trackProvenance) start(ctx context.Context, keys [][]any) (cols, keyCols []string, rows []*rowProvenance, err error) {
	c, err := open(ctx, p.written, sqlite.OpenReadOnly)
	if err != nil {
		return nil, nil, nil, err
	}
	defer c.Close()
	if err := execAttach(c, p.original); err != nil {
		return nil, nil, nil, err
	}
	if cols, err = queryStrings(c, "SELECT name FROM pragma_table_info('Track') ORDER BY cid"); err != nil {
		return nil, nil, nil, err
	}
	if keyCols, err = queryStrings(c, "SELECT name FROM pragma_table_info('Track') WHERE pk>0 ORDER BY pk"); err != nil || len(keyCols) == 0 {
		return nil, nil, nil, err
	}
	for _, key := range keys {
		original, _, err := readRow(c, "previous", "Track", cols, keyCols, key)
		if err != nil {
			return nil, nil, nil, err
		}
		written, _, err := readRow(c, "main", "Track", cols, keyCols, key)
		if err != nil {
			return nil, nil, nil, err
		}
		if original == nil || written == nil {
			continue
		}
		row := &rowProvenance{key: key, owner: map[string]string{}, value: map[string]any{}, known: map[string]bool{}, previous: map[string]map[string]string{p.record: {}}, took: []string{p.record}}
		for _, col := range cols {
			if slices.Contains(keyCols, col) || sameCell(original[col], written[col]) {
				continue
			}
			row.columns = append(row.columns, col)
			row.owner[col], row.value[col], row.known[col] = p.record, written[col], true
			row.previous[p.record][col] = beforeRecord
		}
		if len(row.columns) > 0 {
			rows = append(rows, row)
		}
	}
	return cols, keyCols, rows, nil
}

// replay applies one later change to every row's owners.
func (p *trackProvenance) replay(ctx context.Context, step provenanceStep, cols, keyCols []string, rows []*rowProvenance) error {
	if step.after == "" {
		for _, row := range rows {
			for _, col := range row.columns {
				row.take(step.id, col, unknownOwner)
				row.known[col] = false
			}
		}
		return nil
	}
	c, err := open(ctx, step.after, sqlite.OpenReadOnly)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := execAttach(c, step.before); err != nil {
		return err
	}
	for _, row := range rows {
		before, _, err := readRow(c, "previous", "Track", cols, keyCols, row.key)
		if err != nil {
			return err
		}
		after, _, err := readRow(c, "main", "Track", cols, keyCols, row.key)
		if err != nil {
			return err
		}
		for _, col := range row.columns {
			if row.known[col] && !sameCell(before[col], row.value[col]) {
				row.owner[col] = outsideEdit
			}
			row.value[col], row.known[col] = before[col], true
			if (before == nil) == (after == nil) && sameCell(before[col], after[col]) {
				continue
			}
			owner := step.id
			if returned, ok := row.returned(step.undoes, col); ok {
				owner = returned
			}
			row.take(step.id, col, owner)
			row.value[col] = after[col]
		}
	}
	return nil
}

// take records that entry changed col, which now belongs to owner.
func (r *rowProvenance) take(entry, col, owner string) {
	if r.previous[entry] == nil {
		r.previous[entry] = map[string]string{}
		r.took = append(r.took, entry)
	}
	r.previous[entry][col] = r.owner[col]
	r.owner[col] = owner
}

// returned is the owner an undo of entries gives col back to: the owner it had
// before the oldest of them took it. It reports false when none of them did.
func (r *rowProvenance) returned(entries []string, col string) (string, bool) {
	for _, entry := range r.took {
		previous, ok := r.previous[entry][col]
		if !ok || !slices.Contains(entries, entry) {
			continue
		}
		for slices.Contains(entries, previous) {
			next, ok := r.previous[previous][col]
			if !ok {
				break
			}
			previous = next
		}
		return previous, true
	}
	return "", false
}

// resolve follows col's owner back past the entries the same undo takes back.
func (p *trackProvenance) resolve(r *rowProvenance, col string) string {
	owner := r.owner[col]
	for range len(r.took) {
		if owner == p.record || !p.request[owner] {
			return owner
		}
		previous, ok := r.previous[owner][col]
		if !ok {
			return owner
		}
		owner = previous
	}
	return owner
}
