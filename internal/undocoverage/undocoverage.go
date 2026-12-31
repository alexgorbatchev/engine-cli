// Package undocoverage states what one Undo of a reviewed write does.
//
// Every reviewed write records one history entry, and Undo reverses exactly what
// that entry captured. Each effect kind names one of the mechanisms history uses:
// the before and after database snapshots that Undo diffs row by row
// (KindRestoresValues, KindRemovesAdded, KindRestoresRemoved), files registered as
// created (KindDeletesCreatedFiles), file bytes preserved before they were removed
// or overwritten (KindRestoresDeletedFiles, KindRestoresFileContents), and recorded
// file moves (KindMovesFilesBack). The scope follows from those mechanisms, so an
// operation declares what its plan changes and never states the scope itself.
//
// The package has no dependencies so that every domain package, including those
// history itself imports, can describe its plan.
package undocoverage

// Kind names what one Undo does to the things a write changed.
type Kind string

const (
	// KindRestoresValues brings back the values a write changed in Engine's
	// databases or the library's companion stores.
	KindRestoresValues Kind = "restores_values"
	// KindRemovesAdded removes rows or stored values the write added.
	KindRemovesAdded Kind = "removes_added"
	// KindRestoresRemoved brings back rows the write removed, such as playlists or tracks.
	KindRestoresRemoved Kind = "restores_removed"
	// KindDeletesCreatedFiles deletes files the write created.
	KindDeletesCreatedFiles Kind = "deletes_created_files"
	// KindRestoresDeletedFiles puts files the write deleted back from history.
	KindRestoresDeletedFiles Kind = "restores_deleted_files"
	// KindRestoresFileContents puts back the bytes of files the write overwrote in place.
	KindRestoresFileContents Kind = "restores_file_contents"
	// KindMovesFilesBack moves files the write moved or renamed back to where they were.
	KindMovesFilesBack Kind = "moves_files_back"
)

// changesFiles reports whether Undo of this kind changes files rather than databases.
func (k Kind) changesFiles() bool {
	switch k {
	case KindDeletesCreatedFiles, KindRestoresDeletedFiles, KindRestoresFileContents, KindMovesFilesBack:
		return true
	}
	return false
}

// Unit is a stable singular noun a client can pluralize.
type Unit string

const (
	UnitTrack       Unit = "track"
	UnitPath        Unit = "path"
	UnitCover       Unit = "cover"
	UnitImage       Unit = "image"
	UnitRow         Unit = "row"
	UnitPlaylist    Unit = "playlist"
	UnitFingerprint Unit = "fingerprint"
	UnitFile        Unit = "file"
	UnitValue       Unit = "value"
	UnitTag         Unit = "tag"
	UnitCategory    Unit = "category"
	UnitLibrary     Unit = "library"
)

// Scope states what one Undo changes.
type Scope string

const (
	// ScopeNone is a write that records no history: Undo has nothing to reverse.
	ScopeNone Scope = "none"
	// ScopeCollection restores Engine databases and companion stores only.
	ScopeCollection Scope = "collection"
	// ScopeFiles changes files only.
	ScopeFiles Scope = "files"
	// ScopeBoth changes databases and files together.
	ScopeBoth Scope = "both"
)

// Effect is one thing one Undo does, with how many of what it affects.
type Effect struct {
	Kind  Kind `json:"kind"`
	Count int  `json:"count"`
	Unit  Unit `json:"unit"`
}

// Coverage states what one Undo of a reviewed write does. SingleRecord is true when
// applying the plan records exactly one history entry, so one Undo reverses every
// effect listed. A client that splits a run into several requests gets one entry per
// request; the counts cover this request only.
type Coverage struct {
	Scope        Scope    `json:"scope"`
	SingleRecord bool     `json:"single_record"`
	Effects      []Effect `json:"effects"`
}

// Of returns the coverage of a write that records one history entry. Effects with no
// count are left out; the scope follows from the effects that remain. A plan with no
// effect left changes nothing, so it has nothing to undo either.
func Of(effects ...Effect) Coverage {
	c := Coverage{Scope: ScopeCollection, SingleRecord: true, Effects: []Effect{}}
	databases, files := false, false
	for _, e := range effects {
		if e.Count <= 0 {
			continue
		}
		c.Effects = append(c.Effects, e)
		if e.Kind.changesFiles() {
			files = true
		} else {
			databases = true
		}
	}
	switch {
	case !databases && !files:
		return None()
	case databases && files:
		c.Scope = ScopeBoth
	case files:
		c.Scope = ScopeFiles
	}
	return c
}

// None is the coverage of a reviewed write that changes no library data and records no history.
func None() Coverage {
	return Coverage{Scope: ScopeNone, Effects: []Effect{}}
}

func RestoresValues(count int, unit Unit) Effect {
	return Effect{Kind: KindRestoresValues, Count: count, Unit: unit}
}

func RemovesAdded(count int, unit Unit) Effect {
	return Effect{Kind: KindRemovesAdded, Count: count, Unit: unit}
}

func RestoresRemoved(count int, unit Unit) Effect {
	return Effect{Kind: KindRestoresRemoved, Count: count, Unit: unit}
}

func DeletesCreatedFiles(count int) Effect {
	return Effect{Kind: KindDeletesCreatedFiles, Count: count, Unit: UnitFile}
}

func RestoresDeletedFiles(count int) Effect {
	return Effect{Kind: KindRestoresDeletedFiles, Count: count, Unit: UnitFile}
}

func RestoresFileContents(count int) Effect {
	return Effect{Kind: KindRestoresFileContents, Count: count, Unit: UnitFile}
}

func MovesFilesBack(count int) Effect {
	return Effect{Kind: KindMovesFilesBack, Count: count, Unit: UnitFile}
}
