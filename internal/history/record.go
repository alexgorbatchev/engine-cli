package history

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

type recorderKey struct{}
type recorder struct {
	mu                 sync.Mutex
	entry              *Entry
	dir                string
	workspaces         []string
	recoveryRequired   bool
	leftCollection     bool
	discardIfUnchanged bool
	smartlistUUID      string
	planToken          string
	mergedGroups       int
}

// RecordPlanToken attaches a reviewed plan token to the running history entry
// so clients can detect an already-applied plan after a lost response.
func RecordPlanToken(ctx context.Context, token string) {
	r, _ := ctx.Value(recorderKey{}).(*recorder)
	if r == nil || token == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.planToken = token
}

// RecordMergedGroups records the number of duplicate groups merged in one batch
// so Undo history can describe the batch count accurately.
func RecordMergedGroups(ctx context.Context, count int) {
	r, _ := ctx.Value(recorderKey{}).(*recorder)
	if r == nil || count <= 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.mergedGroups = count
}

// DiscardIfUnchanged tells history to drop the entry on success when the
// operation left every database and tracked file unchanged (for example a
// membership add whose tracks were already in the playlist).
func DiscardIfUnchanged(ctx context.Context) {
	r, _ := ctx.Value(recorderKey{}).(*recorder)
	if r == nil {
		return
	}
	r.mu.Lock()
	r.discardIfUnchanged = true
	r.mu.Unlock()
}

// NameSmartlist records the identity selected by the operation. History reads
// its names from the snapshots, since saving a playlist can also change siblings.
func NameSmartlist(ctx context.Context, uuid string) {
	r, _ := ctx.Value(recorderKey{}).(*recorder)
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.smartlistUUID = uuid
}

// LeaveCollection reports that the running collection operation decided not
// to change the collection, such as a fetch that kept its download in Staging.
// If no database changed either, its history entry records only the files it
// changed, so undoing it never restores a database snapshot over later edits.
func LeaveCollection(ctx context.Context) {
	r, _ := ctx.Value(recorderKey{}).(*recorder)
	if r == nil {
		return
	}
	r.mu.Lock()
	r.leftCollection = true
	r.mu.Unlock()
}

// RequireRecovery retains the already durable pending entry when one part of a
// cross-file publication failed after another part committed. It does not claim
// that independent SQLite databases and JSON files share an atomic transaction.
func RequireRecovery(ctx context.Context) error {
	r, _ := ctx.Value(recorderKey{}).(*recorder)
	if r == nil {
		return fmt.Errorf("cross-file recovery requires collection history")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recoveryRequired = true
	return nil
}

// Workspace declares a directory that holds the operation's own retryable work,
// such as a staged acquisition. A failed operation whose only changes are inside
// its workspaces leaves no undo history; any other change keeps the failure undoable.
func Workspace(ctx context.Context, path string) error {
	r, _ := ctx.Value(recorderKey{}).(*recorder)
	if r == nil {
		return ctx.Err()
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.workspaces = append(r.workspaces, abs)
	return nil
}

// Preserve durably registers exact files before they are overwritten or removed.
// Domain operations call it after resolving their targets, before touching them.
func Preserve(ctx context.Context, paths ...string) error {
	r, _ := ctx.Value(recorderKey{}).(*recorder)
	if r == nil {
		return ctx.Err()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.preserve(ctx, paths...)
}

// PreserveDatabase enrolls a database before whole-library replacement or
// removal. It captures committed WAL content through SQLite's online backup;
// callers must stop and join operational owners before replacing storage.
func PreserveDatabase(ctx context.Context, path string) error {
	r, _ := ctx.Value(recorderKey{}).(*recorder)
	if r == nil {
		return ctx.Err()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if _, ok := r.entry.Before.Databases[abs]; ok {
		return nil
	}
	info, err := os.Lstat(abs)
	if os.IsNotExist(err) {
		r.entry.Before.Databases[abs] = databaseState{}
	} else if err != nil {
		return err
	} else {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("cannot preserve non-regular database %s", abs)
		}
		if err := captureDatabase(ctx, abs, filepath.Join(r.dir, "before"), r.entry.Before.Databases); err != nil {
			return fmt.Errorf("preserving affected database: %w", err)
		}
	}
	return writeEntry(r.dir, r.entry)
}

// preserve requires the recorder lock, including while a move is published.
func (r *recorder) preserve(ctx context.Context, paths ...string) error {
	for _, path := range paths {
		abs, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		if _, ok := r.entry.Before.Files[abs]; ok {
			continue
		}
		state, err := saveFile(ctx, abs, filepath.Join(r.dir, "objects"))
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("preserving affected file: %w", err)
		}
		r.entry.Before.Files[abs] = state
	}
	return writeEntry(r.dir, r.entry)
}

// Created records a freshly allocated unique path before its contents are written.
// The caller must own an exclusive creation (for example os.CreateTemp).
func Created(ctx context.Context, path string) error {
	r, _ := ctx.Value(recorderKey{}).(*recorder)
	if r == nil {
		return ctx.Err()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if _, ok := r.entry.Before.Files[abs]; ok {
		return fmt.Errorf("file already registered: %s", path)
	}
	r.entry.Before.Files[abs] = fileState{}
	return writeEntry(r.dir, r.entry)
}
