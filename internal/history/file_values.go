package history

import (
	"context"
	"os"
	"path/filepath"
)

// FileTagReader reads the embedded tag values of one audio file, keyed by
// lowercase field name.
type FileTagReader func(ctx context.Context, path string) (map[string]string, error)

var fileTagFieldOrder = []string{"title", "artist", "album", "genre", "date", "comment"}

// fileValues is what undoing one record does to one file's embedded tags: the
// values the record left in the file (written), the values in the file now and
// the values from before the record, which the undo restores.
type fileValues struct {
	order   []string
	written map[string]any
	now     map[string]any
	before  map[string]any
	// writtenKnown reports that written holds what the record left in the file.
	writtenKnown bool
	// unknown reports that Engine could not determine the values now or before.
	unknown bool
	// untracked files are not track audio and have no recorded tag values; the
	// undo names no values for them.
	untracked bool
}

// restores go from the value in the file now to the value the undo restores.
func (v fileValues) restores() []FieldChange {
	if v.unknown || v.untracked {
		return nil
	}
	var result []FieldChange
	for _, name := range v.order {
		if !sameCell(v.now[name], v.before[name]) {
			result = append(result, FieldChange{Field: name, From: v.now[name], To: v.before[name]})
		}
	}
	return result
}

// laterFields go from the value the record wrote to the value in the file now,
// for every field changed after the record. They are empty when Engine cannot
// tell what the record wrote.
func (v fileValues) laterFields() []FieldChange {
	if v.unknown || v.untracked || !v.writtenKnown {
		return nil
	}
	var result []FieldChange
	for _, name := range v.order {
		if !sameCell(v.written[name], v.now[name]) {
			result = append(result, FieldChange{Field: name, From: v.written[name], To: v.now[name]})
		}
	}
	return result
}

// restoreChange is the file change an undo records for the file it restores, so
// a later undo of that undo (Redo) can name what it puts back.
func (v fileValues) restoreChange(path string, trackID int64, title string) (FileChange, bool) {
	if v.untracked {
		return FileChange{}, false
	}
	return FileChange{Path: path, TrackID: trackID, Title: title, Fields: v.restores(), FieldsUnknown: v.unknown}, true
}

// knownChange reports a recorded file change whose values are known.
func knownChange(e *Entry, path string) (FileChange, bool) {
	fc, ok := entryFileChange(e, path)
	return fc, ok && !fc.FieldsUnknown
}

// resolveFileValues works out what undoing record does to the tags of path,
// whose content is current now. It trusts recorded values only along an
// unbroken chain of history: every later write of the file must start from the
// bytes the previous one left and record known values that continue the
// previous ones, and the last must have left the file as it is now. Otherwise
// it reads the saved and current files, and reports unknown values when they
// cannot be read.
func resolveFileValues(ctx context.Context, lib, dir string, all []Entry, record *Entry, path string, current fileState, readTags FileTagReader) fileValues {
	base, known := knownChange(record, path)
	_, recorded := entryFileChange(record, path)
	if known {
		if later, ok := laterFileChain(all, record, path, current); ok {
			if v, ok := valuesFromHistory(base, later, path); ok {
				return v
			}
		}
	}
	if !recorded && current == record.After.Files[path] {
		// Nothing recorded the record's tag values and nothing changed the file
		// since: as before, the undo names no values.
		return fileValues{untracked: true}
	}
	v, ok := valuesFromDisk(ctx, dir, record, path, current, base, known, readTags)
	if ok {
		return v
	}
	if recorded || chainRecordsTags(all, record, path) {
		return fileValues{unknown: true}
	}
	if id, _ := trackForFile(ctx, lib, path); id != 0 {
		return fileValues{unknown: true}
	}
	return fileValues{untracked: true}
}

// laterFileChain lists the completed writes of path after record, oldest first,
// when they form an unbroken chain from the bytes record left to the bytes now,
// each with known recorded values.
func laterFileChain(all []Entry, record *Entry, path string, current fileState) ([]FileChange, bool) {
	previous := record.After.Files[path]
	var changes []FileChange
	for _, e := range laterFileEntries(all, record, path) {
		if e.Before.Files[path] != previous {
			return nil, false
		}
		fc, ok := knownChange(e, path)
		if !ok {
			return nil, false
		}
		changes = append(changes, fc)
		previous = e.After.Files[path]
	}
	return changes, previous == current
}

func valuesFromHistory(base FileChange, later []FileChange, path string) (fileValues, bool) {
	v := fileValues{written: map[string]any{}, now: map[string]any{}, before: map[string]any{}, writtenKnown: true}
	seen := map[string]bool{}
	var extra []string
	note := func(name string) {
		if seen[name] {
			return
		}
		seen[name] = true
		for _, known := range fileTagFieldOrder {
			if known == name {
				return
			}
		}
		extra = append(extra, name)
	}
	for _, f := range base.Fields {
		note(f.Field)
		v.before[f.Field], v.written[f.Field], v.now[f.Field] = f.From, f.To, f.To
	}
	for _, fc := range later {
		for _, f := range fc.Fields {
			if value, ok := v.now[f.Field]; ok {
				// A write that starts from another value than the previous one
				// left means something else changed the file in between.
				if !sameCell(value, f.From) {
					return fileValues{}, false
				}
			} else {
				v.before[f.Field], v.written[f.Field] = f.From, f.From
			}
			note(f.Field)
			v.now[f.Field] = f.To
		}
	}
	for _, name := range append(append([]string(nil), fileTagFieldOrder...), extra...) {
		if seen[name] {
			v.order = append(v.order, name)
		}
	}
	return v, true
}

func valuesFromDisk(ctx context.Context, dir string, record *Entry, path string, current fileState, base FileChange, known bool, readTags FileTagReader) (fileValues, bool) {
	if readTags == nil {
		return fileValues{}, false
	}
	read := func(state fileState, file string) (map[string]any, bool) {
		values := make(map[string]any, len(fileTagFieldOrder))
		tags := map[string]string{}
		if state.Hash != "" {
			var err error
			if tags, err = readTags(ctx, file); err != nil {
				return nil, false
			}
		}
		for _, name := range fileTagFieldOrder {
			values[name] = tags[name]
		}
		return values, true
	}
	beforeState := record.Before.Files[path]
	before, ok := read(beforeState, filepath.Join(dir, "objects", beforeState.Hash))
	if !ok {
		return fileValues{}, false
	}
	now, ok := read(current, path)
	if !ok {
		return fileValues{}, false
	}
	v := fileValues{order: fileTagFieldOrder, before: before, now: now}
	afterState := record.After.Files[path]
	switch {
	case known:
		v.written, v.writtenKnown = map[string]any{}, true
		for name, value := range before {
			v.written[name] = value
		}
		for _, f := range base.Fields {
			v.written[f.Field] = f.To
		}
	case afterState == current:
		v.written, v.writtenKnown = now, true
	default:
		// A later write preserved the bytes the record left; read them when kept.
		object := filepath.Join(dir, "objects", afterState.Hash)
		if afterState.Hash == "" {
			v.written, v.writtenKnown = read(afterState, object)
		} else if _, err := os.Stat(object); err == nil {
			v.written, v.writtenKnown = read(afterState, object)
		}
	}
	return v, true
}

// chainRecordsTags reports whether any write of path after record recorded its
// tag values, which makes path a file whose tag values history tracks.
func chainRecordsTags(all []Entry, record *Entry, path string) bool {
	for _, e := range laterFileEntries(all, record, path) {
		if _, ok := entryFileChange(e, path); ok {
			return true
		}
	}
	return false
}

// fileTrack names the track a file belongs to, from the record, the later
// writes of the file, or the collection.
func fileTrack(ctx context.Context, lib string, all []Entry, record *Entry, path string) (int64, string) {
	var id int64
	var title string
	candidates := []*Entry{record}
	later := laterFileEntries(all, record, path)
	for i := len(later) - 1; i >= 0; i-- {
		candidates = append(candidates, later[i])
	}
	for _, e := range candidates {
		if fc, ok := entryFileChange(e, path); ok {
			if id == 0 {
				id = fc.TrackID
			}
			if title == "" {
				title = fc.Title
			}
		}
	}
	if id == 0 || title == "" {
		foundID, foundTitle := trackForFile(ctx, lib, path)
		if id == 0 {
			id = foundID
		}
		if title == "" {
			title = foundTitle
		}
	}
	return id, title
}
