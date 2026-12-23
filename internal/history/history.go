// Package history retains operation snapshots and file contents for selective undo.
package history

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/colors"
	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/engine-cli/internal/tags"

	"zombiezen.com/go/sqlite"
	"zombiezen.com/go/sqlite/sqlitex"
)

type Entry struct {
	RelocationFrom string `json:"relocation_from,omitempty"`
	cleanup        func() error
	ID             string    `json:"id"`
	Operation      string    `json:"operation"`
	Scope          Scope     `json:"scope"`
	Created        time.Time `json:"created"`
	Library        string    `json:"library"`
	LibraryID      string    `json:"library_id"`
	State          string    `json:"state"`
	Error          string    `json:"error,omitempty"`
	ErrorCode      string    `json:"error_code,omitempty"`
	UndoOf         string    `json:"undo_of,omitempty"`
	// UndoneBy names the latest completed entry that undid this one. It is
	// derived on every read and never stored.
	UndoneBy string   `json:"undone_by,omitempty"`
	Summary  *Summary `json:"summary,omitempty"`
	// Source is the caller's label for where the change was made, such as
	// the playlist being edited; GroupID ties together one run's batches.
	Source  string `json:"source,omitempty"`
	GroupID string `json:"group_id,omitempty"`
	// UndoOfIDs lists every record an undo of several records reversed;
	// PlanToken is the reviewed plan it applied, for Check again.
	UndoOfIDs   []string      `json:"undo_of_ids,omitempty"`
	PlanToken   string        `json:"plan_token,omitempty"`
	Entities    []Entity      `json:"entities,omitempty"`
	Moves       []fileMove    `json:"moves,omitempty"`
	TaggedAudio []taggedAudio `json:"tagged_audio,omitempty"`
	// LegacyFileChanges identifies files once described by the old tag history.
	// Its stored before and after values can be wrong and are never used.
	LegacyFileChanges json.RawMessage `json:"file_changes,omitempty"`
	Before            *snapshot       `json:"before"`
	After             *snapshot       `json:"after,omitempty"`
}

// Entry IDs are random, hex encoded, and name the entry and its work directory.
const entryIDBytes = 16

// entryTempPrefix names entries being written atomically.
const entryTempPrefix = "entry-"

type Entity struct {
	ID    string `json:"id"`
	Table string `json:"table"`
	Key   string `json:"key"`
}

func storeDir(lib string) (string, error) {
	if lib == "" {
		return "", fmt.Errorf("empty engine library directory")
	}
	abs, err := filepath.Abs(lib)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if errors.Is(err, fs.ErrNotExist) {
		// The folder goes away with its drive. A missing file inside it has other codes.
		return "", &progress.Error{Code: "library_unavailable", Cause: err}
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("library is not a directory: %s", abs)
	}
	return filepath.Join(abs, ".engine-cli", "history"), nil
}

func lock(ctx context.Context, dir string) (*sqlite.Conn, error) {
	return lockHistory(ctx, dir, false)
}

func lockHistory(ctx context.Context, dir string, wait bool) (*sqlite.Conn, error) {
	// Publish new ancestors before a pending repair can rely on their entries.
	if err := createSmartlistDirectory(filepath.Dir(dir)); err != nil {
		return nil, err
	}
	if err := createSmartlistDirectory(dir); err != nil {
		return nil, err
	}
	c, err := openHistoryLock(ctx, dir, sqlite.OpenReadWrite|sqlite.OpenCreate, wait)
	if err != nil {
		return nil, err
	}
	// Shared read leases exclude publication only in rollback-journal mode.
	err = sqlitex.ExecuteTransient(c, "BEGIN EXCLUSIVE", nil)
	if err == nil {
		err = checkHistoryJournal(c)
	}
	if err != nil {
		closeErr := c.Close()
		if ctx.Err() != nil {
			return nil, errors.Join(ctx.Err(), closeErr)
		}
		return nil, errors.Join(fmt.Errorf("another engine-cli operation is using this library: %w", err), closeErr)
	}
	return c, nil
}

func writeEntry(dir string, e *Entry) error {
	data, err := json.MarshalIndent(portableEntry(*e), "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(dir, e.ID+".json"), append(data, '\n'))
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, entryTempPrefix)
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	err = errors.Join(err, f.Sync(), f.Close())
	if err != nil {
		return err
	}
	return publishEntry(f.Name(), path)
}

func entries(dir string) ([]Entry, error) {
	files, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return []Entry{}, nil
	}
	if err != nil {
		return nil, err
	}
	result := make([]Entry, 0)
	for _, file := range files {
		if file.IsDir() || filepath.Ext(file.Name()) != ".json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, file.Name()))
		if err != nil {
			return nil, err
		}
		var e Entry
		if err = json.Unmarshal(data, &e); err != nil {
			return nil, fmt.Errorf("reading operation history: %w", err)
		}
		// Entries recorded before scopes existed snapshotted every database.
		if e.Scope == "" {
			e.Scope = ScopeCollection
		}
		if e.ID+".json" != file.Name() || e.Library == "" || e.Scope.validate() != nil || e.Before == nil || e.Before.Files == nil || e.Before.Databases == nil || (e.After != nil && (e.After.Files == nil || e.After.Databases == nil)) {
			return nil, fmt.Errorf("operation history %s is incomplete or damaged", file.Name())
		}
		relocateEntry(&e, filepath.Dir(filepath.Dir(dir)))
		result = append(result, e)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Created.After(result[j].Created) })
	return result, nil
}

func List(lib string) ([]Entry, error) {
	dir, err := storeDir(lib)
	if err != nil {
		return nil, err
	}
	list, err := listSmartlistSafeHistory(dir)
	if err != nil {
		return nil, err
	}
	linkUndos(list)
	return list, nil
}

func Run(ctx context.Context, lib, operation string, scope Scope, paths []string, run func(context.Context) error) (result *Entry, err error) {
	return RunPrepared(ctx, lib, RunOptions{Operation: operation, Scope: scope, Paths: paths}, run)
}

// RunPrepared holds publication exclusion across preparation and the operation.
// Callers must establish fresh Desktop absence before enabling Smartlist repair.
// Prepare runs after repair and before the operation's Before snapshot, allowing
// safety backups to observe the repaired state without an unlocked interval.
func RunPrepared(ctx context.Context, lib string, options RunOptions, run func(context.Context) error) (result *Entry, err error) {
	if err = options.Scope.validate(); err != nil {
		return nil, err
	}
	dir, err := storeDir(lib)
	if err != nil {
		return nil, err
	}
	abs := filepath.Dir(filepath.Dir(dir))
	l, err := lock(ctx, dir)
	if err != nil {
		return nil, err
	}
	defer func() {
		err = errors.Join(err, l.Close())
		if result != nil && result.cleanup != nil {
			err = errors.Join(err, result.cleanup())
		}
	}()
	if err := checkSmartlistRepair(dir); err != nil {
		return nil, err
	}
	previous, err := entries(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range previous {
		if e.After == nil {
			return nil, recoveryRequired(e.ID)
		}
	}
	repairToken := ""
	if options.ObserveSmartlists != nil {
		if !options.RepairSmartlists || !options.Scope.capturesDatabases() {
			return nil, errors.New("Smartlist observation requires collection repair ownership")
		}
		var proceed bool
		repairToken, proceed, err = observeSmartlistMutation(ctx, abs, options.ObserveSmartlists)
		if err != nil {
			return nil, err
		}
		if !proceed {
			return nil, nil
		}
	}
	if err = collect(dir, previous); err != nil {
		return nil, fmt.Errorf("removing unreferenced operation history: %w", err)
	}
	if options.RepairSmartlists && options.Scope.capturesDatabases() {
		repair, err := applySmartlistRepairLocked(ctx, abs, dir, repairToken)
		if err != nil {
			return nil, err
		}
		if repair.Applied {
			data, err := json.Marshal(repair)
			if err != nil {
				return nil, err
			}
			progress.Emit(ctx, progress.Event{Type: "smartlist_repair", Phase: "library.smartlist-repair.apply", Result: data})
		}
	}
	if options.Prepare != nil {
		if err := options.Prepare(ctx); err != nil {
			return nil, err
		}
	}
	return runLocked(ctx, abs, dir, options.Operation, "", options.Scope, options.Paths, run)
}

func runLocked(ctx context.Context, lib, dir, operation, undoOf string, scope Scope, paths []string, run func(context.Context) error) (*Entry, error) {
	var id [entryIDBytes]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	meta := metadataFrom(ctx)
	details, _ := ctx.Value(undoDetailsKey{}).(undoDetails)
	e := &Entry{ID: hex.EncodeToString(id[:]), Operation: operation, Created: time.Now().UTC(), Library: lib, LibraryID: hex.EncodeToString(id[:]), State: "pending", UndoOf: undoOf, Scope: scope, Source: meta.Source, GroupID: meta.GroupID, UndoOfIDs: details.ids, PlanToken: details.token}
	previous, err := entries(dir)
	if err != nil {
		return nil, err
	}
	if len(previous) > 0 {
		e.LibraryID = previous[0].LibraryID
	}
	work := filepath.Join(dir, e.ID)
	objects := filepath.Join(dir, "objects")
	before, err := capture(ctx, lib, scope, filepath.Join(work, "before"), objects, paths)
	if err != nil {
		return nil, fmt.Errorf("preserving library before operation: %w", err)
	}
	e.Before = before
	if err = writeEntry(dir, e); err != nil {
		return nil, err
	}
	r := &recorder{entry: e, dir: dir}
	runErr := run(context.WithValue(ctx, recorderKey{}, r))
	r.mu.Lock()
	recoveryRequired := r.recoveryRequired
	r.mu.Unlock()
	if recoveryRequired {
		return e, &progress.Error{Code: RecoveryRequiredCode, Cause: errors.Join(runErr, fmt.Errorf("operation %s has an incomplete cross-file publication; inspect it and use library undo %s --force to recover", e.ID, e.ID))}
	}
	lib, dir = e.Library, r.dir
	work = filepath.Join(dir, e.ID)
	// Capture actual partial changes after a cancellation or failure too.
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer cancel()
	if scope.capturesDatabases() {
		// RelocateLibrary rebases snapshot paths in place when the library moves.
		engineBefore := before.Databases[filepath.Join(lib, "Database2", "m.db")]
		if engineBefore.Path != "" {
			if err := tags.ReconcileRemoved(finish, lib, engineBefore.Path); err != nil {
				return e, &progress.Error{Code: RecoveryRequiredCode, Cause: errors.Join(runErr, fmt.Errorf("reconciling custom tags; operation %s remains pending for recovery: %w", e.ID, err))}
			}
			if err := colors.ReconcileRemoved(finish, lib, engineBefore.Path); err != nil {
				return e, &progress.Error{Code: RecoveryRequiredCode, Cause: errors.Join(runErr, fmt.Errorf("reconciling track colors; operation %s remains pending for recovery: %w", e.ID, err))}
			}
		}
	}
	e.After, err = captureAfter(finish, lib, scope, filepath.Join(work, "after"), before)
	if err != nil {
		return e, errors.Join(runErr, fmt.Errorf("operation history is pending; original data is retained: %w", err))
	}
	r.mu.Lock()
	workspaces := r.workspaces
	leftCollection := r.leftCollection
	discardIfUnchanged := r.discardIfUnchanged
	smartlistUUID := r.smartlistUUID
	planToken := r.planToken
	mergedGroups := r.mergedGroups
	r.mu.Unlock()
	if planToken != "" && e.PlanToken == "" {
		e.PlanToken = planToken
	}
	if leftCollection && scope.capturesDatabases() && sameDatabases(e.Before, e.After) {
		if err := keepFilesOnly(e, work); err != nil {
			return e, errors.Join(runErr, err)
		}
	}
	// Refusals and failures confined to retryable workspaces have no library change to undo.
	// Explicit no-op operations (such as adding already-present tracks) also leave no history.
	if (runErr != nil || discardIfUnchanged) && onlyWorkspaceChanges(e, workspaces) {
		if err = discard(dir, e); err != nil {
			return nil, errors.Join(runErr, fmt.Errorf("discarding history of an unchanged operation: %w", err))
		}
		return nil, runErr
	}
	e.State = "complete"
	if runErr != nil {
		e.State = "failed"
		e.Error = runErr.Error()
		e.ErrorCode = progress.ErrorCode(runErr)
	}
	e.Entities, err = changedEntities(finish, e)
	if err != nil {
		return e, errors.Join(runErr, err)
	}
	e.Summary, err = summarize(finish, e, smartlistUUID)
	if err != nil {
		return e, errors.Join(runErr, err)
	}
	if mergedGroups > 0 && e.Summary != nil {
		e.Summary.MergedGroups = mergedGroups
	}
	return e, errors.Join(runErr, writeEntry(dir, e))
}

type UndoOptions struct {
	Force bool
	// IDs undoes several records together, newest first, as one operation.
	IDs []string
	// Exclude keeps reviewed rows, or fields of them, as they are now.
	Exclude []string
	// KeepLater leaves rows later changes touched as they are. An apply with a
	// PlanToken keeps them too, as its review showed.
	KeepLater bool
	// PlanToken binds the apply to its review; a changed library or history
	// refuses it with undo_plan_stale.
	PlanToken string
	// PeerMedia lists the audio paths held by other known collections and any
	// collections that could not be checked.
	PeerMedia PeerMediaLookup
	// Prepare runs under the history owner after validation, before Undo captures its snapshot.
	Prepare func(context.Context) error
	// CheckCollection runs under the history lock only when the undo touches
	// collection databases (ScopeCollection), allowing callers to enforce the
	// Engine DJ Desktop guard without blocking files-only undos.
	CheckCollection func(context.Context) error
}

type undoDetailsKey struct{}

// undoDetails are recorded on an undo's own entry: every record it reverses
// and the plan token it applied.
type undoDetails struct {
	ids   []string
	token string
}

func Undo(ctx context.Context, lib, id string, opts UndoOptions) (result *Entry, err error) {
	dir, err := storeDir(lib)
	if err != nil {
		return nil, err
	}
	abs := filepath.Dir(filepath.Dir(dir))
	ids := opts.IDs
	if len(ids) == 0 && id != "" {
		ids = []string{id}
	}
	ownership, err := ownUndo(ctx, abs, dir, ids)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, ownership.lease.Close()) }()
	l, err := lock(ctx, dir)
	if err != nil {
		return nil, err
	}
	defer func() {
		err = errors.Join(err, l.Close())
		if result != nil && result.cleanup != nil {
			err = errors.Join(err, result.cleanup())
		}
	}()
	if err := checkSmartlistRepair(dir); err != nil {
		return nil, err
	}
	all, err := entries(dir)
	if err != nil {
		return nil, err
	}
	targets, err := selectUndoTargets(all, ids)
	if err != nil {
		return nil, err
	}
	if err := ownership.validate(targets); err != nil {
		return nil, err
	}
	if err := refuseWhileInterrupted(all, targets); err != nil {
		return nil, err
	}
	target := targets[0]
	if target.RelocationFrom != "" {
		if _, e := os.Lstat(target.RelocationFrom); !os.IsNotExist(e) {
			return nil, undoConflict("undo conflict: previous library location is occupied")
		}
	}
	recovered := target.After == nil
	if recovered {
		if !opts.Force {
			return nil, &progress.Error{Code: RecoveryRequiredCode, Cause: fmt.Errorf("operation %s was interrupted; --force recovers changes since its snapshot", target.ID)}
		}
		target.After, err = captureAfter(ctx, abs, target.Scope, filepath.Join(dir, target.ID, "recovered"), target.Before)
		if err != nil {
			return nil, err
		}
	}
	req := UndoRequest{IDs: ids, Exclude: opts.Exclude, KeepLater: opts.KeepLater || opts.PlanToken != "", Force: opts.Force}
	chain, err := prepareChain(ctx, abs, dir, all, targets, req, false)
	if err != nil {
		return nil, err
	}
	defer chain.cleanup()
	if opts.PlanToken != "" {
		token, err := planToken(targets, req, chain.plan)
		if err != nil {
			return nil, err
		}
		if token != opts.PlanToken {
			return nil, &progress.Error{Code: UndoPlanStaleCode, Cause: errors.New("the library or its history changed after this undo was reviewed; review it again")}
		}
	}
	if err := chain.plan.checkSharedTagAudio(ctx, dir, reviewedTagPaths(abs, all, targets), opts.PeerMedia); err != nil {
		return nil, err
	}
	scope := targetsScope(targets)
	if len(chain.plan.databases) > 0 {
		scope = ScopeCollection
	}
	if scope == ScopeCollection && opts.CheckCollection != nil {
		if err := opts.CheckCollection(ctx); err != nil {
			return nil, err
		}
	}
	if opts.Prepare != nil {
		if err := opts.Prepare(ctx); err != nil {
			return nil, err
		}
	}
	details := undoDetails{token: opts.PlanToken}
	if len(targets) > 1 {
		for _, t := range targets {
			details.ids = append(details.ids, t.ID)
		}
	}
	ctx = context.WithValue(ctx, undoDetailsKey{}, details)
	plan := chain.plan
	entry, err := runLocked(ctx, abs, dir, "library.undo", target.ID, scope, nil, func(ctx context.Context) error {
		if err := plan.apply(ctx, filepath.Join(dir, "objects")); err != nil {
			return err
		}
		if target.RelocationFrom != "" {
			return RelocateLibrary(ctx, abs, target.RelocationFrom)
		}
		return nil
	})
	if err == nil && recovered {
		target.State = "recovered"
		err = writeEntry(dir, target)
	}
	return entry, err
}
