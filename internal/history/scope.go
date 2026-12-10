package history

import "fmt"

// Scope states what an operation can change, and therefore what its history captures.
type Scope string

const (
	// ScopeCollection operations can change Engine databases, so history snapshots
	// every database before and after them.
	ScopeCollection Scope = "collection"
	// ScopeFiles operations change only files they register, such as staged
	// acquisitions or server files outside the collection. They never write Engine
	// databases, so history copies none.
	ScopeFiles Scope = "files"
)

func (s Scope) capturesDatabases() bool { return s == ScopeCollection }

func (s Scope) validate() error {
	switch s {
	case ScopeCollection, ScopeFiles:
		return nil
	}
	return fmt.Errorf("unknown history scope %q", s)
}

// UndoScope reports whether undoing ids touches collection databases or only
// loose/staged files. When every selected record has ScopeFiles and carries no
// database snapshots, callers may skip collection Desktop checks and snapshots.
func UndoScope(lib string, ids []string) (Scope, error) {
	dir, err := storeDir(lib)
	if err != nil {
		return ScopeCollection, err
	}
	all, err := entries(dir)
	if err != nil {
		return ScopeCollection, err
	}
	targets, err := selectUndoTargets(all, ids)
	if err != nil {
		return ScopeCollection, err
	}
	return targetsScope(targets), nil
}

func targetsScope(targets []*Entry) Scope {
	if len(targets) == 0 {
		return ScopeCollection
	}
	for _, t := range targets {
		if t.Scope != ScopeFiles {
			return ScopeCollection
		}
		if t.Before != nil && len(t.Before.Databases) > 0 {
			return ScopeCollection
		}
		if t.After != nil && len(t.After.Databases) > 0 {
			return ScopeCollection
		}
	}
	return ScopeFiles
}
