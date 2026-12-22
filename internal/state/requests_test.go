package state

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var fenceStart = time.Unix(1_800_000_000, 0)

const fenceDay = 24 * time.Hour

func openFence(t *testing.T, path string) *Store {
	t.Helper()
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func fencePath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "state.db")
}

// fenceID returns the n-th ID of an epoch.
func fenceID(epoch RequestEpoch, n int) RequestID {
	var id RequestID
	copy(id[:], epoch[:])
	binary.BigEndian.PutUint64(id[16:], uint64(n))
	return id
}

func startEpoch(t *testing.T, store *Store, now time.Time) RequestEpoch {
	t.Helper()
	epoch, err := store.StartEpoch(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	return epoch
}

func admit(t *testing.T, store *Store, epoch RequestEpoch, id RequestID, job string) AdmitResult {
	t.Helper()
	result, err := store.Admit(context.Background(), Admission{Epoch: epoch, ID: id, JobID: job, Now: fenceStart})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func closeRequest(t *testing.T, store *Store, epoch RequestEpoch, id RequestID) CloseResult {
	t.Helper()
	result, err := store.CloseRequest(context.Background(), epoch, id, fenceStart)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// busyStore reports an error from a call that gave up waiting for the store.
func busyStore(err error) bool { return err != nil && strings.Contains(err.Error(), "SQLITE_BUSY") }

func storedRequest(t *testing.T, store *Store, id RequestID) (Request, bool) {
	t.Helper()
	request, found, err := store.Request(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return request, found
}

type epochRow struct {
	started, active, rows int64
	sealed                sql.NullInt64
}

func storedEpoch(t *testing.T, store *Store, epoch RequestEpoch) (epochRow, bool) {
	t.Helper()
	var row epochRow
	err := store.database.QueryRow("SELECT started_at, active_at, sealed_at, row_count FROM request_epochs WHERE epoch=?", epoch[:]).Scan(&row.started, &row.active, &row.sealed, &row.rows)
	if errors.Is(err, sql.ErrNoRows) {
		return row, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return row, true
}

func countRequests(t *testing.T, store *Store) (rows, counted int) {
	t.Helper()
	if err := store.database.QueryRow("SELECT (SELECT count(*) FROM requests), (SELECT COALESCE(SUM(row_count),0) FROM request_epochs)").Scan(&rows, &counted); err != nil {
		t.Fatal(err)
	}
	return rows, counted
}

func TestRequestTablesAreAddedWithoutChangingTheSchemaVersion(t *testing.T) {
	path := fencePath(t)
	writeOlderStore(t, path, "")
	for _, kind := range []string{"older store", "new store", "in memory"} {
		t.Run(kind, func(t *testing.T) {
			target := map[string]string{"older store": path, "new store": fencePath(t), "in memory": ""}[kind]
			store := openFence(t, target)
			var version, tables, epochs int
			if err := store.database.QueryRow("SELECT user_version, (SELECT count(*) FROM sqlite_schema WHERE type='table' AND name IN ('request_epochs','requests')), (SELECT count(*) FROM request_epochs) FROM pragma_user_version").Scan(&version, &tables, &epochs); err != nil {
				t.Fatal(err)
			}
			if version != schemaVersion || tables != 2 || epochs != 0 {
				t.Fatalf("version %d, request tables %d, epochs %d", version, tables, epochs)
			}
			if kind != "older store" {
				return
			}
			libraries, err := store.List(context.Background())
			if err != nil || len(libraries) != 1 || libraries[0] != (Library{Path: "/music/library", Name: "Evening sets", Hidden: true}) {
				t.Fatalf("library rows changed: %+v %v", libraries, err)
			}
		})
	}
}

func TestRequestIDsAreFortyEightLowercaseHexCharacters(t *testing.T) {
	valid := strings.Repeat("0123456789abcdef", 3)
	id, ok := ParseRequestID(valid)
	if !ok || id.String() != valid || id.Epoch().String() != valid[:16] {
		t.Fatalf("valid ID: %v %s %s", ok, id, id.Epoch())
	}
	for name, text := range map[string]string{
		"empty":     "",
		"short":     valid[:47],
		"long":      valid + "0",
		"uppercase": strings.ToUpper(valid),
		"not hex":   valid[:47] + "g",
		"spaced":    " " + valid[:47],
	} {
		if _, ok := ParseRequestID(text); ok {
			t.Errorf("%s ID %q was accepted", name, text)
		}
	}
}

func TestAdmitReportsEveryOutcome(t *testing.T) {
	ctx := context.Background()
	store := openFence(t, fencePath(t))
	epoch := startEpoch(t, store, fenceStart)
	first := fenceID(epoch, 1)
	if result := admit(t, store, epoch, first, "job-1"); result.Outcome != AdmitGranted {
		t.Fatalf("first admission: %+v", result)
	}
	if request, found := storedRequest(t, store, first); !found || request != (Request{ID: first, State: RequestAdmitted, JobID: "job-1"}) {
		t.Fatalf("admitted row: %+v %v", request, found)
	}
	if row, _ := storedEpoch(t, store, epoch); row.rows != 1 || row.active != fenceStart.Unix() {
		t.Fatalf("epoch after one admission: %+v", row)
	}
	if result := admit(t, store, epoch, first, "job-2"); result.Outcome != AdmitExists || result.Existing.JobID != "job-1" || result.Existing.State != RequestAdmitted {
		t.Fatalf("repeated admission: %+v", result)
	}

	other := startEpoch(t, store, fenceStart)
	for name, admission := range map[string]Admission{
		"another epoch's ID": {Epoch: epoch, ID: fenceID(other, 1), JobID: "job"},
		"no epoch":           {ID: fenceID(RequestEpoch{}, 1), JobID: "job"},
	} {
		result, err := store.Admit(ctx, admission)
		if err != nil || result.Outcome != AdmitEpochMismatch {
			t.Fatalf("%s: %+v %v", name, result, err)
		}
		if _, found := storedRequest(t, store, admission.ID); found {
			t.Fatalf("%s was stored", name)
		}
	}
	if _, err := store.Admit(ctx, Admission{Epoch: epoch, ID: fenceID(epoch, 2)}); err == nil {
		t.Fatal("an admission without a job ID was accepted")
	}

	// Each stored state is reported, also at the limit and after the seal.
	states := map[RequestState]RequestID{RequestAdmitted: first}
	closed := fenceID(epoch, 3)
	if result := closeRequest(t, store, epoch, closed); result.Outcome != CloseInserted {
		t.Fatalf("closing an absent ID: %+v", result)
	}
	states[RequestClosed] = closed
	for n, state := range []RequestState{RequestSucceeded, RequestFailed, RequestCancelled} {
		id := fenceID(epoch, 10+n)
		admit(t, store, epoch, id, "job-end")
		if changed, err := store.FinishRequest(ctx, id, "job-end", RequestEnd{State: state, HistoryID: "history", ErrorCode: "code"}); err != nil || !changed {
			t.Fatalf("finish %d: %v %v", state, changed, err)
		}
		states[state] = id
	}
	rows, _ := countRequests(t, store)
	store.LimitRequests(rows)
	if result := admit(t, store, epoch, fenceID(epoch, 20), "job"); result.Outcome != AdmitFull {
		t.Fatalf("admission at the limit: %+v", result)
	}
	if sealed, err := store.SealEpoch(ctx, epoch, fenceStart); err != nil || !sealed {
		t.Fatalf("seal: %v %v", sealed, err)
	}
	for state, id := range states {
		result := admit(t, store, epoch, id, "job-again")
		if result.Outcome != AdmitExists || result.Existing.State != state || result.Existing.ID != id {
			t.Errorf("state %d at the limit under a sealed epoch: %+v", state, result)
		}
	}
	store.LimitRequests(0)
	if result := admit(t, store, epoch, fenceID(epoch, 21), "job"); result.Outcome != AdmitEpochSealed {
		t.Fatalf("admission under a sealed epoch: %+v", result)
	}
	if _, err := store.database.Exec("DELETE FROM request_epochs WHERE epoch=?", epoch[:]); err != nil {
		t.Fatal(err)
	}
	if result := admit(t, store, epoch, fenceID(epoch, 22), "job"); result.Outcome != AdmitEpochLost {
		t.Fatalf("admission under a removed epoch: %+v", result)
	}
	for _, n := range []int{20, 21, 22} {
		if _, found := storedRequest(t, store, fenceID(epoch, n)); found {
			t.Fatalf("refused admission %d was stored", n)
		}
	}
}

func TestCloseRequestReportsEveryOutcome(t *testing.T) {
	ctx := context.Background()
	path := fencePath(t)
	store := openFence(t, path)
	epoch := startEpoch(t, store, fenceStart)

	admitted := fenceID(epoch, 1)
	admit(t, store, epoch, admitted, "job-1")
	if result := closeRequest(t, store, epoch, admitted); result.Outcome != CloseExists || result.Existing != (Request{ID: admitted, State: RequestAdmitted, JobID: "job-1"}) {
		t.Fatalf("closing an admitted ID: %+v", result)
	}
	if request, _ := storedRequest(t, store, admitted); request.State != RequestAdmitted || request.JobID != "job-1" {
		t.Fatalf("a close changed an admitted row: %+v", request)
	}

	absent := fenceID(epoch, 2)
	if result := closeRequest(t, store, epoch, absent); result.Outcome != CloseInserted || result.EpochLost {
		t.Fatalf("closing an absent ID of the live epoch: %+v", result)
	}
	if request, found := storedRequest(t, store, absent); !found || request != (Request{ID: absent, State: RequestClosed}) {
		t.Fatalf("closing row: %+v %v", request, found)
	}
	if result := closeRequest(t, store, epoch, absent); result.Outcome != CloseExists || result.Existing.State != RequestClosed {
		t.Fatalf("closing a closed ID: %+v", result)
	}
	if result := admit(t, store, epoch, absent, "late"); result.Outcome != AdmitExists || result.Existing.State != RequestClosed {
		t.Fatalf("admission after a close: %+v", result)
	}

	// Another process's unsealed epoch, and an epoch this store never saw.
	foreign := startEpoch(t, store, fenceStart)
	for name, id := range map[string]RequestID{"foreign unsealed": fenceID(foreign, 1), "unknown epoch": fenceID(RequestEpoch{9}, 1)} {
		for _, own := range []RequestEpoch{epoch, {}} {
			if result := closeRequest(t, store, own, id); result.Outcome != CloseUnverifiable || result.EpochLost {
				t.Fatalf("%s closed by %s: %+v", name, own, result)
			}
		}
		if _, found := storedRequest(t, store, id); found {
			t.Fatalf("%s was stored", name)
		}
	}

	rows, _ := countRequests(t, store)
	store.LimitRequests(rows)
	if result := closeRequest(t, store, epoch, fenceID(epoch, 3)); result.Outcome != CloseFull {
		t.Fatalf("closing insert at the limit: %+v", result)
	}
	if result := closeRequest(t, store, epoch, admitted); result.Outcome != CloseExists {
		t.Fatalf("a known ID at the limit: %+v", result)
	}

	// A sealed epoch proves absence to its owner and to every other process,
	// at the limit too, and nothing is written.
	if _, err := store.SealEpoch(ctx, epoch, fenceStart); err != nil {
		t.Fatal(err)
	}
	other := openFence(t, path)
	before, _ := countRequests(t, store)
	for name, closer := range map[string]func() CloseResult{
		"owner":           func() CloseResult { return closeRequest(t, store, epoch, fenceID(epoch, 3)) },
		"another process": func() CloseResult { return closeRequest(t, other, RequestEpoch{}, fenceID(epoch, 4)) },
	} {
		if result := closer(); result.Outcome != CloseSealed {
			t.Fatalf("%s closing an absent ID of a sealed epoch: %+v", name, result)
		}
	}
	if after, _ := countRequests(t, store); after != before {
		t.Fatalf("closing under a sealed epoch wrote %d rows", after-before)
	}
	if result := closeRequest(t, other, RequestEpoch{}, admitted); result.Outcome != CloseExists || result.Existing.State != RequestAdmitted {
		t.Fatalf("a row admitted before the seal: %+v", result)
	}

	if _, err := store.database.Exec("DELETE FROM request_epochs WHERE epoch=?", epoch[:]); err != nil {
		t.Fatal(err)
	}
	if result := closeRequest(t, store, epoch, fenceID(epoch, 5)); result.Outcome != CloseUnverifiable || !result.EpochLost {
		t.Fatalf("closing under a removed own epoch: %+v", result)
	}
}

func TestConcurrentAdmissionsOfOneIDGrantOne(t *testing.T) {
	// One handle has one connection, so its callers queue in this process and
	// none can be refused by a busy store: every one of them gets an answer.
	// Handles contending for the file are the next test's subject.
	store := openFence(t, fencePath(t))
	epoch := startEpoch(t, store, fenceStart)
	id := fenceID(epoch, 1)
	const callers = 100
	outcomes := make(chan AdmitResult, callers)
	failures := make(chan error, callers)
	var group sync.WaitGroup
	for n := range callers {
		group.Go(func() {
			result, err := store.Admit(context.Background(), Admission{Epoch: epoch, ID: id, JobID: "job-" + string(rune('a'+n%26)), Now: fenceStart})
			if err != nil {
				failures <- err
				return
			}
			outcomes <- result
		})
	}
	group.Wait()
	close(outcomes)
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}
	granted, saw := 0, 0
	stored, _ := storedRequest(t, store, id)
	for result := range outcomes {
		switch result.Outcome {
		case AdmitGranted:
			granted++
		case AdmitExists:
			if result.Existing != stored {
				t.Fatalf("a loser saw %+v, stored is %+v", result.Existing, stored)
			}
			saw++
		default:
			t.Fatalf("unexpected outcome %+v", result)
		}
	}
	if rows, counted := countRequests(t, store); granted != 1 || saw != callers-1 || rows != 1 || counted != 1 {
		t.Fatalf("%d admissions granted, %d saw the row, %d rows, %d counted", granted, saw, rows, counted)
	}
}

func TestACloseRacingItsAdmissionNeverLetsBothWin(t *testing.T) {
	for name, path := range map[string]string{"in memory": "", "two connections": fencePath(t)} {
		t.Run(name, func(t *testing.T) {
			admitter := openFence(t, path)
			closer, rounds := admitter, 1000
			if path != "" {
				closer, rounds = openFence(t, path), 100
			}
			epoch := startEpoch(t, admitter, fenceStart)
			for n := range rounds {
				id := fenceID(epoch, n)
				var admitted AdmitResult
				var closed CloseResult
				var admitErr, closeErr error
				var group sync.WaitGroup
				group.Go(func() {
					admitted, admitErr = admitter.Admit(context.Background(), Admission{Epoch: epoch, ID: id, JobID: "job", Now: fenceStart})
				})
				group.Go(func() { closed, closeErr = closer.CloseRequest(context.Background(), epoch, id, fenceStart) })
				group.Wait()
				if admitErr != nil || closeErr != nil {
					t.Fatal(admitErr, closeErr)
				}
				switch {
				case admitted.Outcome == AdmitGranted && closed.Outcome == CloseExists && closed.Existing.State == RequestAdmitted:
				case admitted.Outcome == AdmitExists && admitted.Existing.State == RequestClosed && closed.Outcome == CloseInserted:
				default:
					t.Fatalf("round %d: admission %+v, close %+v", n, admitted, closed)
				}
			}
			if rows, counted := countRequests(t, admitter); rows != rounds || counted != rounds {
				t.Fatalf("%d rows, %d counted after %d rounds", rows, counted, rounds)
			}
		})
	}
}

func TestSealOnlyChangesAnExistingUnsealedEpoch(t *testing.T) {
	ctx := context.Background()
	store := openFence(t, fencePath(t))
	epoch := startEpoch(t, store, fenceStart)
	if sealed, err := store.SealEpoch(ctx, epoch, fenceStart.Add(time.Hour)); err != nil || !sealed {
		t.Fatalf("first seal: %v %v", sealed, err)
	}
	if sealed, err := store.SealEpoch(ctx, epoch, fenceStart.Add(2*time.Hour)); err != nil || sealed {
		t.Fatalf("second seal: %v %v", sealed, err)
	}
	if row, _ := storedEpoch(t, store, epoch); row.sealed.Int64 != fenceStart.Add(time.Hour).Unix() {
		t.Fatalf("the second seal moved the seal time: %+v", row)
	}
	pruned := RequestEpoch{1, 2, 3}
	if sealed, err := store.SealEpoch(ctx, pruned, fenceStart); err != nil || sealed {
		t.Fatalf("sealing an epoch that is not stored: %v %v", sealed, err)
	}
	if _, found := storedEpoch(t, store, pruned); found {
		t.Fatal("sealing created an epoch row")
	}
}

func TestAdmissionFaultsNeitherRetryNorReadAgain(t *testing.T) {
	ctx := context.Background()
	store := openFence(t, fencePath(t))
	epoch := startEpoch(t, store, fenceStart)
	injected := errors.New("injected")
	var points []RequestFault
	failAt := func(phase FaultPhase) {
		points = nil
		store.InjectRequestFault(func(point RequestFault) error {
			points = append(points, point)
			if point == (RequestFault{Step: StepAdmit, Phase: phase}) {
				return injected
			}
			return nil
		})
	}

	failAt(FaultBeforeCommit)
	rolledBack := fenceID(epoch, 1)
	result, err := store.Admit(ctx, Admission{Epoch: epoch, ID: rolledBack, JobID: "job", Now: fenceStart})
	if !errors.Is(err, injected) || result != (AdmitResult{}) {
		t.Fatalf("admission failed before its commit: %+v %v", result, err)
	}
	if len(points) != 2 || points[0].Phase != FaultRead || points[1].Phase != FaultBeforeCommit {
		t.Fatalf("a failed admission ran %v", points)
	}
	store.InjectRequestFault(nil)
	if _, found := storedRequest(t, store, rolledBack); found {
		t.Fatal("a rolled-back admission left a row")
	}
	if rows, counted := countRequests(t, store); rows != 0 || counted != 0 {
		t.Fatalf("a rolled-back admission left %d rows, %d counted", rows, counted)
	}
	if closed := closeRequest(t, store, epoch, rolledBack); closed.Outcome != CloseInserted {
		t.Fatalf("absence after a rolled-back admission was not provable: %+v", closed)
	}

	failAt(FaultAfterCommit)
	committed := fenceID(epoch, 2)
	result, err = store.Admit(ctx, Admission{Epoch: epoch, ID: committed, JobID: "job-kept", Now: fenceStart})
	if !errors.Is(err, injected) || result != (AdmitResult{}) {
		t.Fatalf("admission reported failed after its commit: %+v %v", result, err)
	}
	if len(points) != 3 || points[2].Phase != FaultAfterCommit {
		t.Fatalf("an admission reported failed ran %v", points)
	}
	store.InjectRequestFault(nil)
	if request, found := storedRequest(t, store, committed); !found || request.State != RequestAdmitted || request.JobID != "job-kept" {
		t.Fatalf("the committed row: %+v %v", request, found)
	}
	if again := admit(t, store, epoch, committed, "job-new"); again.Outcome != AdmitExists || again.Existing.JobID != "job-kept" {
		t.Fatalf("a second admission of a committed ID: %+v", again)
	}
	if closed := closeRequest(t, store, epoch, committed); closed.Outcome != CloseExists || closed.Existing.State != RequestAdmitted {
		t.Fatalf("closing a committed ID: %+v", closed)
	}
}

func TestABusyStoreFailsAnAdmissionAfterOneWait(t *testing.T) {
	ctx := context.Background()
	path := fencePath(t)
	store := openFence(t, path)
	epoch := startEpoch(t, store, fenceStart)
	holder := openFence(t, path)
	conn, err := holder.database.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	id := fenceID(epoch, 1)
	result, err := store.Admit(ctx, Admission{Epoch: epoch, ID: id, JobID: "job", Now: fenceStart})
	waited := time.Since(began)
	if err == nil || result != (AdmitResult{}) {
		t.Fatalf("an admission against a held store: %+v %v", result, err)
	}
	if waited < 4*time.Second || waited > 9*time.Second {
		t.Fatalf("the admission waited %s, want one busy timeout of 5s", waited)
	}
	if _, err = conn.ExecContext(ctx, "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if _, found := storedRequest(t, store, id); found {
		t.Fatal("the failed admission left a row")
	}
	if again := admit(t, store, epoch, id, "job"); again.Outcome != AdmitGranted {
		t.Fatalf("the store after the wait: %+v", again)
	}
}

func TestReplaceEpochNeedsAConfirmedLoss(t *testing.T) {
	ctx := context.Background()
	path := fencePath(t)
	store := openFence(t, path)
	epoch := startEpoch(t, store, fenceStart)
	kept, replaced, err := store.ReplaceEpoch(ctx, epoch, fenceStart)
	if err != nil || replaced || kept != epoch {
		t.Fatalf("replacing a stored epoch: %s %v %v", kept, replaced, err)
	}
	if _, err = store.SealEpoch(ctx, epoch, fenceStart); err != nil {
		t.Fatal(err)
	}
	if kept, replaced, err = store.ReplaceEpoch(ctx, epoch, fenceStart); err != nil || replaced || kept != epoch {
		t.Fatalf("replacing a sealed epoch: %s %v %v", kept, replaced, err)
	}

	// Another process prunes the epoch after thirty idle days.
	other := openFence(t, path)
	later := fenceStart.Add(RequestRetention)
	startEpoch(t, other, later)
	if _, found := storedEpoch(t, store, epoch); found {
		t.Fatal("the idle epoch was not pruned")
	}
	fresh, replaced, err := store.ReplaceEpoch(ctx, epoch, later)
	if err != nil || !replaced || fresh == epoch || fresh == (RequestEpoch{}) {
		t.Fatalf("replacing a pruned epoch: %s %v %v", fresh, replaced, err)
	}
	if row, found := storedEpoch(t, store, fresh); !found || row.sealed.Valid || row.started != later.Unix() || row.rows != 0 {
		t.Fatalf("the replacement epoch: %+v %v", row, found)
	}
	if _, found := storedEpoch(t, store, epoch); found {
		t.Fatal("the lost epoch was stored again")
	}
	if result := admit(t, store, epoch, fenceID(epoch, 1), "job"); result.Outcome != AdmitEpochLost {
		t.Fatalf("an admission under the lost epoch: %+v", result)
	}
	if result := admit(t, store, fresh, fenceID(epoch, 1), "job"); result.Outcome != AdmitEpochMismatch {
		t.Fatalf("an old ID under the replacement epoch: %+v", result)
	}
	if result := admit(t, store, fresh, fenceID(fresh, 1), "job"); result.Outcome != AdmitGranted {
		t.Fatalf("an admission under the replacement epoch: %+v", result)
	}
}

func TestReplacementsRacingAdmissionsAdmitNothingUnderTheLostEpoch(t *testing.T) {
	const callers = 20
	for _, scenario := range []struct {
		name  string
		keeps bool
	}{
		{"prune an idle epoch", false},
		{"preserve an epoch that just admitted a request", true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx := t.Context()
			path := fencePath(t)
			owner, pruner := openFence(t, path), openFence(t, path)
			epoch := startEpoch(t, owner, fenceStart)
			later := fenceStart.Add(RequestRetention)
			if scenario.keeps {
				first, err := owner.Admit(ctx, Admission{Epoch: epoch, ID: fenceID(epoch, callers), JobID: "job", Now: later})
				if err != nil || first.Outcome != AdmitGranted {
					t.Fatalf("admit before the prune: %+v %v", first, err)
				}
			}

			// Let the pruner take the write lock before the callers pile up.
			// This tests calls overlapping the prune without depending on SQLite
			// granting a second connection a fair turn under filesystem load.
			atCommit, release := make(chan struct{}), make(chan struct{})
			pruned := make(chan error, 1)
			pruner.InjectRequestFault(func(point RequestFault) error {
				if point == (RequestFault{Step: StepStartEpoch, Phase: FaultBeforeCommit}) {
					close(atCommit)
					<-release
				}
				return nil
			})
			go func() {
				_, err := pruner.StartEpoch(ctx, later)
				pruned <- err
			}()
			select {
			case <-atCommit:
			case err := <-pruned:
				t.Fatalf("pruner did not reach commit: %v", err)
			}

			var group sync.WaitGroup
			results := make([]AdmitResult, callers)
			replacements := make([]RequestEpoch, callers)
			started := make(chan struct{}, 2*callers)
			failures := make(chan error, 2*callers)
			for n := range callers {
				group.Go(func() {
					started <- struct{}{}
					var err error
					if results[n], err = owner.Admit(ctx, Admission{Epoch: epoch, ID: fenceID(epoch, n), JobID: "job", Now: later}); err != nil {
						failures <- err
					}
				})
				group.Go(func() {
					started <- struct{}{}
					var err error
					if replacements[n], _, err = owner.ReplaceEpoch(ctx, epoch, later); err != nil {
						failures <- err
					}
				})
			}
			for range 2 * callers {
				<-started
			}
			close(release)
			group.Wait()
			if err := <-pruned; err != nil {
				t.Fatal(err)
			}
			close(failures)
			for err := range failures {
				t.Error(err)
			}
			if t.Failed() {
				return
			}
			_, survived := storedEpoch(t, owner, epoch)
			if survived != scenario.keeps {
				t.Fatalf("epoch survived: %t, want %t", survived, scenario.keeps)
			}
			for n, result := range results {
				request, stored := storedRequest(t, owner, fenceID(epoch, n))
				if survived {
					if result.Outcome != AdmitGranted || !stored || request.State != RequestAdmitted {
						t.Errorf("admission %d under retained epoch: %+v, stored %v, request %+v", n, result, stored, request)
					}
				} else if result.Outcome != AdmitEpochLost || stored {
					t.Errorf("admission %d under lost epoch: %+v, stored %v", n, result, stored)
				}
			}
			for n, replacement := range replacements {
				if _, found := storedEpoch(t, owner, replacement); !found || (replacement == epoch) != survived {
					t.Errorf("replacement %d = %s, stored %t, old epoch retained %t", n, replacement, found, survived)
				}
			}
		})
	}
}

func TestStartEpochPrunesWholeEpochsByAge(t *testing.T) {
	ctx := context.Background()
	store := openFence(t, fencePath(t))
	type aged struct {
		name   string
		epoch  RequestEpoch
		pruned bool
	}
	var epochs []aged
	add := func(name string, pruned bool, prepare func(RequestEpoch)) {
		epoch := startEpoch(t, store, fenceStart)
		prepare(epoch)
		epochs = append(epochs, aged{name, epoch, pruned})
	}
	admitAt := func(epoch RequestEpoch, n int, at time.Time) {
		if result, err := store.Admit(ctx, Admission{Epoch: epoch, ID: fenceID(epoch, n), JobID: "job", Now: at}); err != nil || result.Outcome != AdmitGranted {
			t.Fatalf("%+v %v", result, err)
		}
	}
	sealAt := func(epoch RequestEpoch, at time.Time) {
		if sealed, err := store.SealEpoch(ctx, epoch, at); err != nil || !sealed {
			t.Fatalf("%v %v", sealed, err)
		}
	}
	now := fenceStart.Add(40 * fenceDay)
	add("empty and idle since its start", true, func(RequestEpoch) {})
	add("unsealed, last row thirty days ago", true, func(epoch RequestEpoch) {
		admitAt(epoch, 1, fenceStart)
		admitAt(epoch, 2, now.Add(-RequestRetention))
	})
	add("unsealed, last row a second inside retention", false, func(epoch RequestEpoch) {
		admitAt(epoch, 1, now.Add(-RequestRetention+time.Second))
	})
	add("sealed thirty days ago", true, func(epoch RequestEpoch) {
		admitAt(epoch, 1, fenceStart)
		sealAt(epoch, now.Add(-RequestRetention))
	})
	add("sealed inside retention with old rows", false, func(epoch RequestEpoch) {
		admitAt(epoch, 1, fenceStart)
		sealAt(epoch, now.Add(-RequestRetention+time.Second))
	})
	add("sealed long after its last row", false, func(epoch RequestEpoch) {
		admitAt(epoch, 1, fenceStart)
		sealAt(epoch, now)
	})

	// A clock set back prunes nothing.
	early := startEpoch(t, store, fenceStart.Add(-365*fenceDay))
	for _, entry := range epochs {
		if _, found := storedEpoch(t, store, entry.epoch); !found {
			t.Fatalf("%q was pruned by a clock set back", entry.name)
		}
	}
	rowsBefore, _ := countRequests(t, store)

	started := startEpoch(t, store, now)
	if _, found := storedEpoch(t, store, started); !found {
		t.Fatal("the epoch that was just started is not stored")
	}
	// Started a year before the first clock, so idle far beyond retention now.
	if _, found := storedEpoch(t, store, early); found {
		t.Fatal("an epoch started before the retention window was kept")
	}
	prunedRows := 0
	for _, entry := range epochs {
		_, found := storedEpoch(t, store, entry.epoch)
		if found == entry.pruned {
			t.Errorf("%q: stored %v, want pruned %v", entry.name, found, entry.pruned)
		}
		for n := 1; n <= 2; n++ {
			if _, stored := storedRequest(t, store, fenceID(entry.epoch, n)); stored && entry.pruned {
				t.Errorf("%q: row %d outlived its epoch", entry.name, n)
			} else if !stored && !entry.pruned && n == 1 {
				t.Errorf("%q: row %d was removed with another epoch", entry.name, n)
			}
		}
		if entry.pruned {
			prunedRows += map[string]int{"empty and idle since its start": 0, "unsealed, last row thirty days ago": 2, "sealed thirty days ago": 1}[entry.name]
		}
	}
	rows, counted := countRequests(t, store)
	if rows != rowsBefore-prunedRows || counted != rows {
		t.Fatalf("%d rows and %d counted after pruning %d of %d", rows, counted, prunedRows, rowsBefore)
	}

	// An epoch that starts in the future of a later clock is kept as well, and
	// the epoch a start inserts is never its own victim.
	future := startEpoch(t, store, now.Add(365*fenceDay))
	if _, found := storedEpoch(t, store, future); !found {
		t.Fatal("the starting epoch pruned itself")
	}
}

func TestStoreKindsAnswerAsTheirEpochsAllow(t *testing.T) {
	ctx := context.Background()
	path := fencePath(t)
	store := openFence(t, path)
	epoch := startEpoch(t, store, fenceStart)
	admitted, absent := fenceID(epoch, 1), fenceID(epoch, 2)
	admit(t, store, epoch, admitted, "job")
	copyStore := func(name string) *Store {
		t.Helper()
		target := filepath.Join(t.TempDir(), name)
		source, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer source.Close()
		destination, err := os.Create(target)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = io.Copy(destination, source); err != nil {
			t.Fatal(err)
		}
		if err = destination.Close(); err != nil {
			t.Fatal(err)
		}
		return openFence(t, target)
	}
	whileRunning := copyStore("running.db")
	if _, err := store.SealEpoch(ctx, epoch, fenceStart); err != nil {
		t.Fatal(err)
	}
	whileStopped := copyStore("stopped.db")

	for name, kind := range map[string]struct {
		store      *Store
		absent     CloseOutcome
		knowsAdmit bool
	}{
		"a fresh file":               {openFence(t, fencePath(t)), CloseUnverifiable, false},
		"an in-memory store":         {openFence(t, ""), CloseUnverifiable, false},
		"a copy made while stopped":  {whileStopped, CloseSealed, true},
		"a copy made while it ran":   {whileRunning, CloseUnverifiable, true},
		"the store after a restart":  {openFence(t, path), CloseSealed, true},
		"a fresh file with an epoch": {func() *Store { s := openFence(t, fencePath(t)); startEpoch(t, s, fenceStart); return s }(), CloseUnverifiable, false},
	} {
		own := startEpoch(t, kind.store, fenceStart)
		if result := closeRequest(t, kind.store, own, absent); result.Outcome != kind.absent {
			t.Errorf("%s, absent ID: %+v", name, result)
		}
		result := closeRequest(t, kind.store, own, admitted)
		if kind.knowsAdmit && (result.Outcome != CloseExists || result.Existing.State != RequestAdmitted) {
			t.Errorf("%s, admitted ID: %+v", name, result)
		}
		if !kind.knowsAdmit && result.Outcome != CloseUnverifiable {
			t.Errorf("%s, an ID it never stored: %+v", name, result)
		}
		if admission := admit(t, kind.store, own, admitted, "job"); admission.Outcome != AdmitEpochMismatch {
			t.Errorf("%s admitted an ID of an earlier epoch: %+v", name, admission)
		}
	}
}

func TestFileStoresUseTheRollbackJournalWithFullSync(t *testing.T) {
	store := openFence(t, fencePath(t))
	var journal string
	var synchronous int
	if err := store.database.QueryRow("SELECT journal_mode, synchronous FROM pragma_journal_mode, pragma_synchronous").Scan(&journal, &synchronous); err != nil {
		t.Fatal(err)
	}
	if journal != "delete" || synchronous != 2 {
		t.Fatalf("journal mode %q, synchronous %d", journal, synchronous)
	}

	// The store chooses no journal mode. A file that carries another one
	// keeps it, and the request functions work on it all the same.
	path := fencePath(t)
	writeOlderStore(t, path, "PRAGMA journal_mode=wal")
	kept := openFence(t, path)
	if err := kept.database.QueryRow("SELECT journal_mode, synchronous FROM pragma_journal_mode, pragma_synchronous").Scan(&journal, &synchronous); err != nil {
		t.Fatal(err)
	}
	if journal != "wal" || synchronous != 2 {
		t.Fatalf("a file in write-ahead mode opened with journal mode %q, synchronous %d", journal, synchronous)
	}
	epoch := startEpoch(t, kept, fenceStart)
	if result := admit(t, kept, epoch, fenceID(epoch, 1), "job"); result.Outcome != AdmitGranted {
		t.Fatalf("an admission in a write-ahead store: %+v", result)
	}
}

func TestConditionalUpdatesChangeOnlyTheCallersAdmission(t *testing.T) {
	ctx := context.Background()
	store := openFence(t, fencePath(t))
	epoch := startEpoch(t, store, fenceStart)
	end := RequestEnd{State: RequestSucceeded, HistoryID: "history-1"}

	abandoned := fenceID(epoch, 1)
	admit(t, store, epoch, abandoned, "job-1")
	if changed, err := store.AbandonAdmission(ctx, abandoned, "job-other"); err != nil || changed {
		t.Fatalf("abandoning another job's admission: %v %v", changed, err)
	}
	if changed, err := store.FinishRequest(ctx, abandoned, "job-other", end); err != nil || changed {
		t.Fatalf("finishing another job's admission: %v %v", changed, err)
	}
	if changed, err := store.AbandonAdmission(ctx, abandoned, "job-1"); err != nil || !changed {
		t.Fatalf("abandoning the caller's admission: %v %v", changed, err)
	}
	if request, _ := storedRequest(t, store, abandoned); request != (Request{ID: abandoned, State: RequestClosed}) {
		t.Fatalf("abandoned row: %+v", request)
	}
	for name, update := range map[string]func() (bool, error){
		"abandoning a closed row": func() (bool, error) { return store.AbandonAdmission(ctx, abandoned, "job-1") },
		"finishing a closed row":  func() (bool, error) { return store.FinishRequest(ctx, abandoned, "job-1", end) },
		"abandoning an absent ID": func() (bool, error) { return store.AbandonAdmission(ctx, fenceID(epoch, 9), "job-1") },
		"finishing an absent ID":  func() (bool, error) { return store.FinishRequest(ctx, fenceID(epoch, 9), "job-1", end) },
	} {
		if changed, err := update(); err != nil || changed {
			t.Fatalf("%s: %v %v", name, changed, err)
		}
	}
	if _, found := storedRequest(t, store, fenceID(epoch, 9)); found {
		t.Fatal("an update created a row")
	}

	for n, finish := range []RequestEnd{
		{State: RequestSucceeded, HistoryID: "history-1"},
		{State: RequestFailed, HistoryID: "history-2", ErrorCode: "batch_failed"},
		{State: RequestCancelled, ErrorCode: "cancelled"},
	} {
		id := fenceID(epoch, 20+n)
		admit(t, store, epoch, id, "job-2")
		if changed, err := store.FinishRequest(ctx, id, "job-2", finish); err != nil || !changed {
			t.Fatalf("finish %+v: %v %v", finish, changed, err)
		}
		want := Request{ID: id, State: finish.State, JobID: "job-2", HistoryID: finish.HistoryID, ErrorCode: finish.ErrorCode}
		if request, _ := storedRequest(t, store, id); request != want {
			t.Fatalf("finished row %+v, want %+v", request, want)
		}
		if changed, err := store.FinishRequest(ctx, id, "job-2", RequestEnd{State: RequestFailed, ErrorCode: "later"}); err != nil || changed {
			t.Fatalf("finishing a finished row: %v %v", changed, err)
		}
		if changed, err := store.AbandonAdmission(ctx, id, "job-2"); err != nil || changed {
			t.Fatalf("abandoning a finished row: %v %v", changed, err)
		}
		if request, _ := storedRequest(t, store, id); request != want {
			t.Fatalf("a finished row changed to %+v", request)
		}
	}
	for _, state := range []RequestState{0, RequestAdmitted, RequestClosed, 6} {
		id := fenceID(epoch, 30)
		admit(t, store, epoch, id, "job-3")
		if changed, err := store.FinishRequest(ctx, id, "job-3", RequestEnd{State: state}); err == nil || changed {
			t.Fatalf("state %d was stored as an end", state)
		}
	}
}

func TestEveryStepFailsCleanlyBeforeItsCommitAndStandsAfterIt(t *testing.T) {
	ctx := context.Background()
	injected := errors.New("injected")
	type snapshot struct {
		epochs, sealed, rows, closed, finished int
	}
	read := func(store *Store) snapshot {
		var s snapshot
		if err := store.database.QueryRow(`SELECT (SELECT count(*) FROM request_epochs), (SELECT count(*) FROM request_epochs WHERE sealed_at IS NOT NULL),
			(SELECT count(*) FROM requests), (SELECT count(*) FROM requests WHERE state=2), (SELECT count(*) FROM requests WHERE state>2)`).Scan(&s.epochs, &s.sealed, &s.rows, &s.closed, &s.finished); err != nil {
			t.Fatal(err)
		}
		return s
	}
	steps := map[RequestStep]struct {
		run   func(*Store, RequestEpoch) error
		after func(snapshot) snapshot
	}{
		StepStartEpoch: {
			func(s *Store, _ RequestEpoch) error { _, err := s.StartEpoch(ctx, fenceStart); return err },
			func(s snapshot) snapshot { s.epochs++; return s },
		},
		StepReplaceEpoch: {
			func(s *Store, _ RequestEpoch) error {
				_, _, err := s.ReplaceEpoch(ctx, RequestEpoch{7}, fenceStart)
				return err
			},
			func(s snapshot) snapshot { s.epochs++; return s },
		},
		StepSealEpoch: {
			func(s *Store, epoch RequestEpoch) error { _, err := s.SealEpoch(ctx, epoch, fenceStart); return err },
			func(s snapshot) snapshot { s.sealed++; return s },
		},
		StepClose: {
			func(s *Store, epoch RequestEpoch) error {
				_, err := s.CloseRequest(ctx, epoch, fenceID(epoch, 2), fenceStart)
				return err
			},
			func(s snapshot) snapshot { s.rows++; s.closed++; return s },
		},
		StepAbandon: {
			func(s *Store, epoch RequestEpoch) error {
				_, err := s.AbandonAdmission(ctx, fenceID(epoch, 1), "job")
				return err
			},
			func(s snapshot) snapshot { s.closed++; return s },
		},
		StepFinish: {
			func(s *Store, epoch RequestEpoch) error {
				_, err := s.FinishRequest(ctx, fenceID(epoch, 1), "job", RequestEnd{State: RequestSucceeded})
				return err
			},
			func(s snapshot) snapshot { s.finished++; return s },
		},
	}
	for step, behaviour := range steps {
		for _, phase := range []FaultPhase{FaultBeforeCommit, FaultAfterCommit} {
			t.Run(string(step)+" "+string(phase), func(t *testing.T) {
				store := openFence(t, fencePath(t))
				epoch := startEpoch(t, store, fenceStart)
				admit(t, store, epoch, fenceID(epoch, 1), "job")
				before := read(store)
				store.InjectRequestFault(func(point RequestFault) error {
					if point == (RequestFault{Step: step, Phase: phase}) {
						return injected
					}
					return nil
				})
				err := behaviour.run(store, epoch)
				store.InjectRequestFault(nil)
				if !errors.Is(err, injected) || !strings.Contains(err.Error(), string(step)) {
					t.Fatalf("the fault was reported as %v", err)
				}
				want := before
				if phase == FaultAfterCommit {
					want = behaviour.after(before)
				}
				if got := read(store); got != want {
					t.Fatalf("store %+v, want %+v", got, want)
				}
				// The connection left its transaction: the store still works.
				if result := admit(t, store, epoch, fenceID(epoch, 3), "job"); result.Outcome != AdmitGranted && result.Outcome != AdmitEpochSealed {
					t.Fatalf("the store after the fault: %+v", result)
				}
			})
		}
	}
}

func TestAFaultWhileReadingLeavesNothingBehind(t *testing.T) {
	ctx := context.Background()
	store := openFence(t, fencePath(t))
	epoch := startEpoch(t, store, fenceStart)
	injected := errors.New("injected")
	store.InjectRequestFault(func(point RequestFault) error {
		if point.Phase == FaultRead {
			return injected
		}
		return nil
	})
	if _, err := store.Admit(ctx, Admission{Epoch: epoch, ID: fenceID(epoch, 1), JobID: "job", Now: fenceStart}); !errors.Is(err, injected) {
		t.Fatalf("admission: %v", err)
	}
	if _, err := store.CloseRequest(ctx, epoch, fenceID(epoch, 2), fenceStart); !errors.Is(err, injected) {
		t.Fatalf("close: %v", err)
	}
	store.InjectRequestFault(nil)
	if rows, counted := countRequests(t, store); rows != 0 || counted != 0 {
		t.Fatalf("%d rows, %d counted", rows, counted)
	}
}

func TestStoreFailuresAreReportedByEveryFunction(t *testing.T) {
	ctx := context.Background()
	epoch := RequestEpoch{1}
	id := fenceID(epoch, 1)
	calls := map[string]func(*Store) error{
		"start":   func(s *Store) error { _, err := s.StartEpoch(ctx, fenceStart); return err },
		"replace": func(s *Store) error { _, _, err := s.ReplaceEpoch(ctx, epoch, fenceStart); return err },
		"seal":    func(s *Store) error { _, err := s.SealEpoch(ctx, epoch, fenceStart); return err },
		"admit": func(s *Store) error {
			_, err := s.Admit(ctx, Admission{Epoch: epoch, ID: id, JobID: "job", Now: fenceStart})
			return err
		},
		"close":   func(s *Store) error { _, err := s.CloseRequest(ctx, epoch, id, fenceStart); return err },
		"abandon": func(s *Store) error { _, err := s.AbandonAdmission(ctx, id, "job"); return err },
		"finish": func(s *Store) error {
			_, err := s.FinishRequest(ctx, id, "job", RequestEnd{State: RequestFailed})
			return err
		},
		"read": func(s *Store) error { _, _, err := s.Request(ctx, id); return err },
	}
	lost, expired := epoch[:], []byte{2, 0, 0, 0, 0, 0, 0, 0}
	expiredRow := fenceID(RequestEpoch(expired), 1)
	const addEpoch = "INSERT INTO request_epochs(epoch, started_at, active_at) VALUES(?, 1, 1)"
	damage := map[string][]struct {
		statement string
		arguments []any
	}{
		"closed store":     nil,
		"no request table": {{statement: "DROP TABLE requests"}},
		"no epoch table":   {{statement: "DROP TABLE request_epochs"}},
		"unreadable epochs": {
			{statement: "DROP TABLE request_epochs; CREATE TABLE request_epochs(epoch, started_at, active_at, sealed_at, row_count)"},
			{statement: "INSERT INTO request_epochs VALUES(?, 1, 1, 'never', 'many')", arguments: []any{lost}},
		},
		"unwritable rows": {
			{statement: addEpoch, arguments: []any{lost}},
			{statement: "CREATE TRIGGER refuse_rows BEFORE INSERT ON requests BEGIN SELECT raise(ABORT, 'refused'); END; CREATE TRIGGER refuse_epochs BEFORE INSERT ON request_epochs BEGIN SELECT raise(ABORT, 'refused'); END"},
		},
		"uncounted rows": {
			{statement: addEpoch, arguments: []any{lost}},
			{statement: "CREATE TRIGGER refuse_count BEFORE UPDATE ON request_epochs BEGIN SELECT raise(ABORT, 'refused'); END"},
		},
		"unprunable epochs": {
			{statement: addEpoch, arguments: []any{expired}},
			{statement: "CREATE TRIGGER keep_epochs BEFORE DELETE ON request_epochs BEGIN SELECT raise(ABORT, 'refused'); END"},
		},
		"unprunable rows": {
			{statement: addEpoch, arguments: []any{expired}},
			{statement: "INSERT INTO requests(id, state) VALUES(?, 2)", arguments: []any{expiredRow[:]}},
			{statement: "CREATE TRIGGER keep_rows BEFORE DELETE ON requests BEGIN SELECT raise(ABORT, 'refused'); END"},
		},
	}
	// Which calls each kind of damage must fail; the others keep working.
	failing := map[string][]string{
		"closed store":      {"start", "replace", "seal", "admit", "close", "abandon", "finish", "read"},
		"no request table":  {"admit", "close", "abandon", "finish", "read"},
		"no epoch table":    {"start", "replace", "seal", "admit", "close"},
		"unreadable epochs": {"replace", "admit", "close"},
		"unwritable rows":   {"start", "admit", "close"},
		"uncounted rows":    {"seal", "admit", "close"},
		"unprunable epochs": {"start"},
		"unprunable rows":   {"start"},
	}
	for kind, statements := range damage {
		t.Run(kind, func(t *testing.T) {
			for name, call := range calls {
				store := openFence(t, "")
				if statements == nil {
					_ = store.Close()
				}
				for _, damaging := range statements {
					if _, err := store.database.Exec(damaging.statement, damaging.arguments...); err != nil {
						t.Fatal(err)
					}
				}
				err := call(store)
				mustFail := false
				for _, expected := range failing[kind] {
					mustFail = mustFail || expected == name
				}
				if mustFail && err == nil {
					t.Errorf("%s did not report the failure", name)
				}
				if !mustFail && err != nil {
					t.Errorf("%s failed without a reason: %v", name, err)
				}
			}
		})
	}
}

func TestACancelledCallLeavesTheStoreUsable(t *testing.T) {
	store := openFence(t, fencePath(t))
	epoch := startEpoch(t, store, fenceStart)
	cancelled, cancel := context.WithCancel(context.Background())
	store.InjectRequestFault(func(point RequestFault) error {
		if point.Phase == FaultBeforeCommit {
			cancel()
		}
		return nil
	})
	id := fenceID(epoch, 1)
	result, err := store.Admit(cancelled, Admission{Epoch: epoch, ID: id, JobID: "job", Now: fenceStart})
	store.InjectRequestFault(nil)
	if err == nil || result != (AdmitResult{}) {
		t.Fatalf("an admission cancelled before its commit: %+v %v", result, err)
	}
	if _, found := storedRequest(t, store, id); found {
		t.Fatal("the cancelled admission left a row")
	}
	if again := admit(t, store, epoch, id, "job"); again.Outcome != AdmitGranted {
		t.Fatalf("the store after a cancelled call: %+v", again)
	}
}
