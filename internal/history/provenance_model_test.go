package history

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alexgorbatchev/engine-cli/internal/db"
)

// These tests generate histories of one track and check every Undo in them
// against an independent model of which change owns each Track column.
//
// The model works on operations, not database images: it knows which values
// each write set, which record each undo's restore came from, and which
// history entries lost their saved images. From those it replays ownership
// with the rule Undo states: a write owns the columns it changes, an undo
// hands a column back to the owner it had before the record whose restore set
// it, an edit outside history owns what it changes while history can see it,
// and an entry whose images are missing makes every column unknown. A record's
// undo restores a column it owns, reports one history cannot account for as a
// conflict, and reports one a later change owns as a conflict unless the
// record is a file tags write, which keeps it.
//
// Each Undo is reviewed, then applied reviewed on one copy of the library and
// forced on another. Both results must match the model, and must match what
// the review said: its changes for a reviewed apply, and its restores over
// its changes for Undo anyway.

// modelColumns are the Track columns the histories change; shownColumns are
// the ones a review names.
var (
	modelColumns = []string{"artist", "album", "comment", "lastEditTime"}
	shownColumns = []string{"artist", "album", "comment"}
)

// historyOp is one step of a generated history. Entries are numbered in the
// order history records them, undos included.
type historyOp struct {
	kind    string            // take, save, undo, outside or drop
	set     map[string]string // the values a take, save or outside edit sets
	targets []int             // the entries an undo takes back, or the entry drop loses
	exclude string            // a field the undo keeps
	force   bool              // whether the history continues with Undo anyway
}

type modelOwner struct {
	kind  string // entry, base, outside or unknown
	entry int
	at    int
}

type modelChange struct {
	before, after string
	// by is, for an undo, the record whose restore set the value last.
	by int
}

type modelEntry struct {
	undo     bool
	undoes   []int
	fileTags bool
	changed  map[string]modelChange
	// fileFrom and fileTo are the audio file's versions before and after.
	fileFrom, fileTo int
	dropped          bool
}

// modelItem is one history entry, or an edit made outside history.
type modelItem struct {
	entry   int
	outside map[string]string
}

type historyModel struct {
	values map[string]string
	file   int
	// versions numbers each version of the audio file a take writes.
	versions int
	entries  []*modelEntry
	log      []modelItem
}

func newHistoryModel() *historyModel {
	return &historyModel{values: map[string]string{"artist": "Artist0", "album": "Album0", "comment": "", "lastEditTime": "t0"}}
}

func (m *historyModel) write(set map[string]string, fileTags bool) {
	e := &modelEntry{fileTags: fileTags, changed: map[string]modelChange{}, fileFrom: m.file, fileTo: m.file}
	for col, value := range set {
		if m.values[col] != value {
			e.changed[col] = modelChange{before: m.values[col], after: value}
			m.values[col] = value
		}
	}
	if fileTags {
		m.versions++
		m.file = m.versions
		e.fileTo = m.file
	}
	m.log = append(m.log, modelItem{entry: len(m.entries)})
	m.entries = append(m.entries, e)
}

func (m *historyModel) outside(set map[string]string) {
	maps.Copy(m.values, set)
	m.log = append(m.log, modelItem{entry: -1, outside: set})
}

// owners replays the history from the oldest of targets, which count as
// writes, and returns each column's owner and the owner each entry found when
// it changed a column.
func (m *historyModel) owners(targets []int) (map[string]modelOwner, map[int]map[string]modelOwner) {
	start := slices.IndexFunc(m.log, func(item modelItem) bool { return item.entry == slices.Min(targets) })
	owner := map[string]modelOwner{}
	known := map[string]bool{}
	for _, col := range modelColumns {
		owner[col] = modelOwner{kind: "base"}
	}
	prev := map[int]map[string]modelOwner{}
	for pos := start; pos < len(m.log); pos++ {
		item := m.log[pos]
		if item.entry < 0 {
			for col := range item.outside {
				// After an entry whose images are missing, history cannot tell
				// an outside edit from that entry's own change.
				if known[col] {
					owner[col] = modelOwner{kind: "outside", at: pos}
				}
			}
			continue
		}
		e := m.entries[item.entry]
		if len(e.changed) == 0 {
			continue
		}
		prev[item.entry] = map[string]modelOwner{}
		if e.dropped {
			for _, col := range modelColumns {
				prev[item.entry][col] = owner[col]
				owner[col] = modelOwner{kind: "unknown", entry: item.entry}
				known[col] = false
			}
			continue
		}
		for _, col := range modelColumns {
			known[col] = true
			ch, ok := e.changed[col]
			if !ok {
				continue
			}
			prev[item.entry][col] = owner[col]
			next := modelOwner{kind: "entry", entry: item.entry}
			if e.undo && !slices.Contains(targets, item.entry) {
				if returned, ok := prev[ch.by][col]; ok {
					next = returned
				}
			}
			owner[col] = next
		}
	}
	return owner, prev
}

// modelUndo is what one undo does by the model.
type modelUndo struct {
	values map[string]string
	// conflicts lists, per record, each conflicting column's value the record
	// wrote and the later value the undo met.
	conflicts map[int]map[string][2]string
	changed   map[string]modelChange
	file      int
}

func (m *historyModel) undo(targets []int, exclude string, force bool) modelUndo {
	owner, prev := m.owners(targets)
	result := modelUndo{values: maps.Clone(m.values), conflicts: map[int]map[string][2]string{}, changed: map[string]modelChange{}, file: m.file}
	order := slices.Clone(targets)
	slices.Sort(order)
	slices.Reverse(order)
	for _, c := range order {
		e := m.entries[c]
		for _, col := range modelColumns {
			ch, ok := e.changed[col]
			if !ok || col == exclude {
				continue
			}
			restore := owner[col] == modelOwner{kind: "entry", entry: c}
			if !restore && (owner[col].kind == "unknown" || !e.fileTags) {
				if result.conflicts[c] == nil {
					result.conflicts[c] = map[string][2]string{}
				}
				result.conflicts[c][col] = [2]string{ch.after, result.values[col]}
				restore = force
			}
			if restore && result.values[col] != ch.before {
				result.values[col] = ch.before
				owner[col] = prev[c][col]
				result.changed[col] = modelChange{before: m.values[col], after: ch.before, by: c}
			}
		}
		if e.fileFrom != e.fileTo && (result.file == e.fileTo || force) {
			result.file = e.fileFrom
		}
	}
	for col, ch := range result.changed {
		if ch.after == ch.before {
			delete(result.changed, col)
		}
	}
	return result
}

func (m *historyModel) commit(u modelUndo, targets []int) {
	e := &modelEntry{undo: true, undoes: targets, changed: u.changed, fileFrom: m.file, fileTo: u.file}
	m.values, m.file = u.values, u.file
	m.log = append(m.log, modelItem{entry: len(m.entries)})
	m.entries = append(m.entries, e)
}

// undoable lists the entries Undo accepts: not undone by an undo that is not
// itself undone, with their saved images.
func (m *historyModel) undoable() []int {
	undone := map[int]bool{}
	var result []int
	for i := len(m.entries) - 1; i >= 0; i-- {
		e := m.entries[i]
		if !undone[i] && !e.dropped {
			result = append(result, i)
		}
		if e.undo && !undone[i] {
			for _, target := range e.undoes {
				undone[target] = true
			}
		}
	}
	return result
}

// historyRun drives one generated history through Engine and the model.
type historyRun struct {
	t     *testing.T
	lib   string
	d     *sql.DB
	file  string
	model *historyModel
	ids   []string
	seq   int
	// tally counts what the history exercised.
	tally map[string]int
}

func (h *historyRun) fresh(prefix string) string {
	h.seq++
	return fmt.Sprintf("%s%d", prefix, h.seq)
}

func (h *historyRun) values(d *sql.DB) map[string]string {
	h.t.Helper()
	var artist, album, comment, edited string
	if err := d.QueryRow("SELECT artist, album, comment, lastEditTime FROM Track WHERE id=1").Scan(&artist, &album, &comment, &edited); err != nil {
		h.t.Fatal(err)
	}
	return map[string]string{"artist": artist, "album": album, "comment": comment, "lastEditTime": edited}
}

func setClause(set map[string]string) (string, []any) {
	var parts []string
	var args []any
	for _, col := range modelColumns {
		if value, ok := set[col]; ok {
			parts = append(parts, col+"=?")
			args = append(args, value)
		}
	}
	return strings.Join(parts, ", "), append(args, int64(1))
}

func (h *historyRun) record(e *Entry) {
	h.ids = append(h.ids, e.ID)
}

func (h *historyRun) take(set map[string]string) {
	set = maps.Clone(set)
	set["lastEditTime"] = h.fresh("t")
	genre := h.fresh("genre")
	clause, args := setClause(set)
	e, err := Run(h.t.Context(), h.lib, fileTagsOperation, ScopeCollection, []string{h.file}, func(ctx context.Context) error {
		writeJSONTags(h.t, h.file, map[string]string{"title": "A", "genre": genre}, 100)
		if _, err := h.d.Exec("UPDATE Track SET "+clause+" WHERE id=?", args...); err != nil {
			return err
		}
		return RecordFileChange(ctx, FileChange{Path: h.file, TrackID: 1, Fields: []FieldChange{{Field: "genre", To: genre}}})
	})
	if err != nil {
		h.t.Fatal(err)
	}
	h.record(e)
	h.model.write(set, true)
}

func (h *historyRun) save(set map[string]string) {
	set = maps.Clone(set)
	set["lastEditTime"] = h.fresh("t")
	clause, args := setClause(set)
	e, err := Run(h.t.Context(), h.lib, "track.update", ScopeCollection, nil, func(context.Context) error {
		_, err := h.d.Exec("UPDATE Track SET "+clause+" WHERE id=?", args...)
		return err
	})
	if err != nil {
		h.t.Fatal(err)
	}
	h.record(e)
	h.model.write(set, false)
}

func (h *historyRun) outside(set map[string]string) {
	clause, args := setClause(set)
	if _, err := h.d.Exec("UPDATE Track SET "+clause+" WHERE id=?", args...); err != nil {
		h.t.Fatal(err)
	}
	h.model.outside(set)
}

// drop loses an entry's saved collection images, as a partly restored history
// does.
func (h *historyRun) drop(index int) {
	all, err := List(h.lib)
	if err != nil {
		h.t.Fatal(err)
	}
	engine := filepath.Join(h.lib, "Database2", "m.db")
	for _, e := range all {
		if e.ID == h.ids[index] {
			if err := os.Remove(e.After.Databases[engine].Path); err != nil {
				h.t.Fatal(err)
			}
		}
	}
	h.model.entries[index].dropped = true
}

// fork copies the library, history included, so one undo can be applied both
// ways from the same state.
func (h *historyRun) fork() (string, *sql.DB) {
	h.t.Helper()
	dst := filepath.Join(h.t.TempDir(), "fork")
	if err := os.CopyFS(dst, os.DirFS(h.lib)); err != nil {
		h.t.Fatal(err)
	}
	d, err := db.Open(filepath.Join(dst, "Database2", "m.db"))
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { d.Close() })
	return dst, d
}

func (h *historyRun) undo(op historyOp) {
	h.t.Helper()
	live := h.values(h.d)
	if !maps.Equal(live, h.model.values) {
		h.t.Fatalf("library %v, model %v", live, h.model.values)
	}
	ids := make([]string, len(op.targets))
	for i, target := range op.targets {
		ids[i] = h.ids[target]
	}
	var exclude []string
	if op.exclude != "" {
		exclude = []string{"Track:" + keyIdentity([]any{int64(1)}) + "#" + op.exclude}
	}
	review, err := ReviewUndo(h.t.Context(), h.lib, UndoRequest{IDs: ids, Exclude: exclude})
	if err != nil {
		h.t.Fatalf("review: %v", err)
	}
	kept := h.model.undo(op.targets, op.exclude, false)
	forced := h.model.undo(op.targets, op.exclude, true)
	h.count(op, kept, forced)
	h.checkReview(review, live, kept, forced)

	other, otherDB := h.fork()
	otherReview, err := ReviewUndo(h.t.Context(), other, UndoRequest{IDs: ids, Exclude: exclude})
	if err != nil {
		h.t.Fatalf("review of the copy: %v", err)
	}
	h.checkReview(otherReview, live, kept, forced)
	for _, apply := range []struct {
		lib    string
		d      *sql.DB
		review *UndoReview
		force  bool
	}{{other, otherDB, otherReview, !op.force}, {h.lib, h.d, review, op.force}} {
		entry, err := Undo(h.t.Context(), apply.lib, "", UndoOptions{IDs: ids, Exclude: exclude, PlanToken: apply.review.PlanToken, Force: apply.force})
		if err != nil {
			h.t.Fatalf("undo (force %v): %v", apply.force, err)
		}
		if apply.lib == h.lib {
			h.ids = append(h.ids, entry.ID)
		}
		want := kept
		if apply.force {
			want = forced
		}
		got := h.values(apply.d)
		if !maps.Equal(got, want.values) {
			h.t.Fatalf("force %v: library %v, model %v", apply.force, got, want.values)
		}
		if effect := reviewedEffect(apply.review, live, apply.force); !maps.Equal(effect, pick(got, shownColumns)) {
			h.t.Fatalf("force %v: review says %v, applied %v", apply.force, effect, pick(got, shownColumns))
		}
	}
	want := kept
	if op.force {
		want = forced
	}
	h.model.commit(want, op.targets)
}

func (h *historyRun) count(op historyOp, kept, forced modelUndo) {
	if len(op.targets) > 1 {
		h.tally["grouped undo"]++
	}
	if op.exclude != "" {
		h.tally["excluded field"]++
	}
	if op.force {
		h.tally["undo anyway"]++
	}
	for _, target := range op.targets {
		if h.model.entries[target].undo {
			h.tally["redo"]++
		}
		if h.model.entries[target].fileTags {
			h.tally["take undo"]++
		}
	}
	if len(kept.conflicts) > 0 {
		h.tally["conflict"]++
	}
	if !maps.Equal(kept.values, forced.values) {
		h.tally["policies differ"]++
	}
}

func pick(values map[string]string, cols []string) map[string]string {
	result := map[string]string{}
	for _, col := range cols {
		result[col] = values[col]
	}
	return result
}

// reviewedEffect is what a review says an apply leaves in each shown column:
// its changes for a reviewed apply, and the restores of its conflicts over
// them for Undo anyway.
func reviewedEffect(review *UndoReview, live map[string]string, force bool) map[string]string {
	result := pick(live, shownColumns)
	for _, change := range review.Changes {
		if change.Table == "Track" {
			for _, f := range change.Fields {
				if _, ok := result[f.Field]; ok {
					result[f.Field] = fmt.Sprint(f.To)
				}
			}
		}
	}
	if force {
		for _, conflict := range review.Conflicts {
			if conflict.Kind == "row" && conflict.Table == "Track" {
				for _, f := range conflict.Restores {
					result[f.Field] = fmt.Sprint(f.To)
				}
			}
		}
	}
	return result
}

// checkReview compares a review with the model: the changes of a reviewed
// apply, and each record's conflicting columns with the value it wrote, the
// later value, the value now in the library and the value Undo anyway leaves.
func (h *historyRun) checkReview(review *UndoReview, live map[string]string, kept, forced modelUndo) {
	h.t.Helper()
	changes := map[string][2]any{}
	for _, change := range review.Changes {
		if change.Table != "Track" {
			h.t.Fatalf("change outside Track: %+v", change)
		}
		for _, f := range change.Fields {
			changes[f.Field] = [2]any{f.From, f.To}
		}
	}
	wantChanges := map[string][2]any{}
	for _, col := range shownColumns {
		if kept.values[col] != live[col] {
			wantChanges[col] = [2]any{live[col], kept.values[col]}
		}
	}
	if !maps.Equal(changes, wantChanges) {
		h.t.Fatalf("review changes %v, model %v", changes, wantChanges)
	}
	conflicts := map[string]string{}
	for _, c := range review.Conflicts {
		if c.Kind != "row" || c.Table != "Track" {
			continue
		}
		restores := map[string]FieldChange{}
		for _, f := range c.Restores {
			restores[f.Field] = f
		}
		for _, f := range c.Fields {
			r := restores[f.Field]
			conflicts[c.Record+" "+f.Field] = fmt.Sprintf("%v→%v, %v→%v", f.From, f.To, r.From, r.To)
		}
	}
	wantConflicts := map[string]string{}
	for record, cols := range kept.conflicts {
		for col, values := range cols {
			if slices.Contains(shownColumns, col) {
				wantConflicts[h.ids[record]+" "+col] = fmt.Sprintf("%v→%v, %v→%v", values[0], values[1], live[col], forced.values[col])
			}
		}
	}
	if !maps.Equal(conflicts, wantConflicts) {
		h.t.Fatalf("review conflicts %v, model %v", conflicts, wantConflicts)
	}
}

func (h *historyRun) run(ops []historyOp) {
	h.t.Helper()
	for i, op := range ops {
		h.tally[op.kind]++
		// The steps so far explain a failure.
		h.t.Logf("entry %d: %+v", len(h.model.entries), op)
		switch op.kind {
		case "take":
			h.take(op.set)
		case "save":
			h.save(op.set)
		case "outside":
			h.outside(op.set)
		case "drop":
			h.drop(op.targets[0])
		case "undo":
			h.undo(op)
		default:
			h.t.Fatalf("op %d: unknown kind %q", i, op.kind)
		}
	}
}

func newHistoryRun(t *testing.T) *historyRun {
	lib, d, file := fileBytesFixture(t)
	return &historyRun{t: t, lib: lib, d: d, file: file, model: newHistoryModel(), tally: map[string]int{}}
}

// The reported sequences, in the generator's terms.
var historyScenarios = map[string][]historyOp{
	// Grouped Undo of the Take and the newest save keeps the unselected save's Artist.
	"grouped undo around an unselected save": {
		{kind: "take", set: map[string]string{"artist": "B", "album": "Taken"}},
		{kind: "save", set: map[string]string{"artist": "C"}},
		{kind: "save", set: map[string]string{"artist": "D"}},
		{kind: "undo", targets: []int{0, 2}},
	},
	"grouped undo around an unselected save, forced": {
		{kind: "take", set: map[string]string{"artist": "B", "album": "Taken"}},
		{kind: "save", set: map[string]string{"artist": "C"}},
		{kind: "save", set: map[string]string{"artist": "D"}},
		{kind: "undo", targets: []int{0, 2}, force: true},
	},
	// A proven later Artist next to an Album history cannot account for.
	"missing snapshot and a proven later save": {
		{kind: "take", set: map[string]string{"artist": "B", "album": "Taken"}},
		{kind: "save", set: map[string]string{"comment": "x"}},
		{kind: "drop", targets: []int{1}},
		{kind: "save", set: map[string]string{"artist": "C"}},
		{kind: "undo", targets: []int{0}},
	},
	// Grouped Undo anyway names the final value, not the intermediate one.
	"grouped track info undo over a later save": {
		{kind: "save", set: map[string]string{"artist": "B"}},
		{kind: "save", set: map[string]string{"artist": "C"}},
		{kind: "save", set: map[string]string{"artist": "D"}},
		{kind: "undo", targets: []int{0, 1}, force: true},
	},
	// A same-value Artist two selective undos left in place, with no SQLite conflict.
	"track info undo after selective undos": {
		{kind: "save", set: map[string]string{"artist": "B"}},
		{kind: "save", set: map[string]string{"artist": "C", "comment": "x"}},
		{kind: "undo", targets: []int{1}, exclude: "artist"},
		{kind: "save", set: map[string]string{"artist": "B", "comment": "y"}},
		{kind: "undo", targets: []int{3}, exclude: "artist"},
		{kind: "undo", targets: []int{0}},
	},
	"take undo after selective undos": {
		{kind: "take", set: map[string]string{"artist": "B", "album": "Taken"}},
		{kind: "save", set: map[string]string{"artist": "C", "comment": "x"}},
		{kind: "undo", targets: []int{1}, exclude: "artist"},
		{kind: "save", set: map[string]string{"artist": "B", "comment": "y"}},
		{kind: "undo", targets: []int{3}, exclude: "artist"},
		{kind: "undo", targets: []int{0}},
	},
	"undone, redone and undone again later save": {
		{kind: "take", set: map[string]string{"artist": "B", "album": "Taken"}},
		{kind: "save", set: map[string]string{"artist": "C"}},
		{kind: "save", set: map[string]string{"artist": "D"}},
		{kind: "undo", targets: []int{2}},
		{kind: "undo", targets: []int{3}},
		{kind: "undo", targets: []int{4}},
		{kind: "save", set: map[string]string{"comment": "Later"}},
		{kind: "undo", targets: []int{0, 1}, force: true},
	},
	// A grouped undo that kept the unselected save between its records leaves
	// Artist to that save, so undoing the save with an older one restores it.
	"undo of a save a grouped undo kept": {
		{kind: "save", set: map[string]string{"artist": "B"}},
		{kind: "save", set: map[string]string{"artist": "C"}},
		{kind: "save", set: map[string]string{"artist": "D"}},
		{kind: "save", set: map[string]string{"artist": "E"}},
		{kind: "undo", targets: []int{1, 3}},
		{kind: "undo", targets: []int{0, 2}},
	},
	"later save back to the taken value": {
		{kind: "take", set: map[string]string{"artist": "B", "album": "Taken"}},
		{kind: "save", set: map[string]string{"artist": "C"}},
		{kind: "save", set: map[string]string{"artist": "B"}},
		{kind: "undo", targets: []int{0}},
	},
	"outside edit": {
		{kind: "take", set: map[string]string{"artist": "B", "album": "Taken"}},
		{kind: "outside", set: map[string]string{"artist": "Desktop"}},
		{kind: "save", set: map[string]string{"comment": "Later"}},
		{kind: "undo", targets: []int{0}, force: true},
	},
}

func TestUndoMatchesTheOwnershipModel(t *testing.T) {
	for name, ops := range historyScenarios {
		t.Run(name, func(t *testing.T) {
			newHistoryRun(t).run(ops)
		})
	}
}

// The generator checks generatedHistories seeded histories of historyLength
// steps each, and requires every kind of step and outcome at least
// minimumExercised times across them.
const (
	generatedHistories = 40
	historyLength      = 12
	minimumExercised   = 5
	// historyStream selects the generator's random stream; every seed uses it.
	historyStream = 1
)

func TestUndoMatchesTheOwnershipModelOnGeneratedHistories(t *testing.T) {
	tally := map[string]int{}
	ran := 0
	for seed := range uint64(generatedHistories) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			ran++
			h := newHistoryRun(t)
			rng := rand.New(rand.NewPCG(seed, historyStream))
			for range historyLength {
				h.run([]historyOp{h.generate(rng)})
			}
			for kind, n := range h.tally {
				tally[kind] += n
			}
		})
	}
	// The seeds must keep exercising every kind of step and outcome; a run of
	// selected histories exercises less.
	if ran < generatedHistories {
		return
	}
	for _, kind := range []string{"take", "save", "outside", "drop", "undo", "grouped undo", "excluded field", "undo anyway", "redo", "take undo", "conflict", "policies differ"} {
		if tally[kind] < minimumExercised {
			t.Errorf("generated histories exercised %q %d times, want at least %d: %v", kind, tally[kind], minimumExercised, tally)
		}
	}
	t.Logf("exercised %v", tally)
}

// generate picks the next operation of a history from what the model allows.
func (h *historyRun) generate(rng *rand.Rand) historyOp {
	m := h.model
	value := func(col string) string {
		// Now and then set a value the column had before, as a save back to it.
		if rng.IntN(5) == 0 {
			var seen []string
			for _, e := range m.entries {
				if ch, ok := e.changed[col]; ok {
					seen = append(seen, ch.before, ch.after)
				}
			}
			if len(seen) > 0 {
				return seen[rng.IntN(len(seen))]
			}
		}
		return h.fresh(col)
	}
	candidates := m.undoable()
	var droppable []int
	for i, e := range m.entries {
		if !e.dropped && len(e.changed) > 0 {
			droppable = append(droppable, i)
		}
	}
	switch roll := rng.IntN(100); {
	case roll < 15:
		return historyOp{kind: "take", set: map[string]string{"artist": value("artist"), "album": value("album")}}
	case roll < 45:
		set := map[string]string{}
		for _, col := range shownColumns {
			if rng.IntN(2) == 0 {
				set[col] = value(col)
			}
		}
		if len(set) == 0 {
			set["comment"] = value("comment")
		}
		return historyOp{kind: "save", set: set}
	case roll < 50:
		return historyOp{kind: "outside", set: map[string]string{shownColumns[rng.IntN(len(shownColumns))]: h.fresh("outside")}}
	case roll < 55 && len(droppable) > 0:
		return historyOp{kind: "drop", targets: []int{droppable[rng.IntN(len(droppable))]}}
	case len(candidates) > 0:
		op := historyOp{kind: "undo", targets: []int{candidates[rng.IntN(len(candidates))]}, force: rng.IntN(5) < 2}
		if rng.IntN(3) == 0 {
			// Records undone together must not change the same audio file.
			for _, other := range candidates {
				first, second := m.entries[op.targets[0]], m.entries[other]
				if other != op.targets[0] && (first.fileFrom == first.fileTo || second.fileFrom == second.fileTo) && rng.IntN(2) == 0 {
					op.targets = append(op.targets, other)
					break
				}
			}
		}
		if rng.IntN(4) == 0 {
			op.exclude = shownColumns[rng.IntN(len(shownColumns))]
		}
		return op
	}
	return historyOp{kind: "save", set: map[string]string{"comment": h.fresh("comment")}}
}
