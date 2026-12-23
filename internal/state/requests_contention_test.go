package state

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"
)

// lockHolder is a second handle on the store's file with one connection kept
// for holding locks.
type lockHolder struct {
	conn *sql.Conn
	t    *testing.T
}

func holdLocks(t *testing.T, path string) *lockHolder {
	t.Helper()
	conn, err := openFence(t, path).database.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	holder := &lockHolder{conn: conn, t: t}
	t.Cleanup(func() {
		// Leave no lock behind whatever the test did with it.
		_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		_ = conn.Close()
	})
	return holder
}

func (h *lockHolder) run(statement string) {
	h.t.Helper()
	if _, err := h.conn.ExecContext(context.Background(), statement); err != nil {
		h.t.Fatalf("%s: %v", statement, err)
	}
}

// read takes the lock of a reader and keeps it until the transaction ends.
func (h *lockHolder) read() {
	h.t.Helper()
	h.run("BEGIN")
	var rows int
	if err := h.conn.QueryRowContext(context.Background(), "SELECT count(*) FROM requests").Scan(&rows); err != nil {
		h.t.Fatal(err)
	}
}

func busyTimeoutOf(t *testing.T, store *Store) (milliseconds int64) {
	t.Helper()
	if err := store.database.QueryRow("PRAGMA busy_timeout").Scan(&milliseconds); err != nil {
		t.Fatal(err)
	}
	return milliseconds
}

// A writer keeps an admission from beginning and a reader keeps it from
// committing. The two waits together are one busy timeout, not one each.
func TestABusyStoreIsWaitedForOnceAcrossBeginAndCommit(t *testing.T) {
	ctx := context.Background()
	path := fencePath(t)
	store := openFence(t, path)
	epoch := startEpoch(t, store, fenceStart)
	writer, reader := holdLocks(t, path), holdLocks(t, path)
	writer.run("BEGIN IMMEDIATE")
	reader.read()

	const writerHolds = 3 * time.Second
	var began, begun time.Time
	var attemptedCommit bool
	store.InjectRequestFault(func(point RequestFault) error {
		if point == (RequestFault{Step: StepAdmit, Phase: FaultRead}) {
			begun = time.Now()
		}
		if point == (RequestFault{Step: StepAdmit, Phase: FaultBeforeCommit}) {
			attemptedCommit = true
		}
		return nil
	})
	released := make(chan error, 1)
	began = time.Now()
	timer := time.AfterFunc(writerHolds, func() {
		_, err := writer.conn.ExecContext(ctx, "ROLLBACK")
		released <- err
	})
	defer timer.Stop()
	id := fenceID(epoch, 1)
	result, err := store.Admit(ctx, Admission{Epoch: epoch, ID: id, JobID: "job", Now: fenceStart})
	waited := time.Since(began)
	store.InjectRequestFault(nil)
	if releaseErr := <-released; releaseErr != nil {
		t.Fatal(releaseErr)
	}

	if !busyStore(err) || result != (AdmitResult{}) {
		t.Fatalf("an admission behind a writer and a reader: %+v %v", result, err)
	}
	if begun.IsZero() || begun.Sub(began) < writerHolds-500*time.Millisecond {
		t.Fatalf("the admission began after %s, before the writer let go at %s", begun.Sub(began), writerHolds)
	}
	if !attemptedCommit {
		t.Fatal("the admission did not reach the commit blocked by the reader")
	}
	// The timeout caps SQLite's busy wait. A fresh timeout at commit would
	// put another 5s after the writer's 3s hold.
	if waited > busyWait+2*time.Second {
		t.Fatalf("the admission waited %s in all, want one busy timeout of %s", waited, busyWait)
	}
	if busyTimeoutOf(t, store) != busyWait.Milliseconds() {
		t.Fatalf("the store was left with a busy timeout of %dms", busyTimeoutOf(t, store))
	}
	reader.run("ROLLBACK")
	if _, found := storedRequest(t, store, id); found {
		t.Fatal("the failed admission left a row")
	}
	if again := admit(t, store, epoch, id, "job"); again.Outcome != AdmitGranted {
		t.Fatalf("the store after the wait: %+v", again)
	}
}

func TestPruningALargeEpochSharesTheBusyWait(t *testing.T) {
	ctx := context.Background()
	path := fencePath(t)
	store := openFence(t, path)
	expired := startEpoch(t, store, fenceStart)
	// Dirty more pages than the default SQLite cache can hold, so a large
	// deletion would spill while the reader is still holding the file.
	if _, err := store.database.Exec(`
		WITH RECURSIVE ids(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM ids WHERE n<24000)
		INSERT INTO requests(id, state, job_id)
		SELECT unhex(? || printf('%032x', n)), 1, hex(zeroblob(256)) FROM ids`, expired.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.database.Exec("UPDATE request_epochs SET row_count=24000 WHERE epoch=?", expired[:]); err != nil {
		t.Fatal(err)
	}
	writer, reader := holdLocks(t, path), holdLocks(t, path)
	writer.run("BEGIN IMMEDIATE")
	reader.read()
	released := make(chan error, 1)
	timer := time.AfterFunc(3*time.Second, func() {
		_, err := writer.conn.ExecContext(ctx, "ROLLBACK")
		released <- err
	})
	defer timer.Stop()

	now := fenceStart.Add(RequestRetention)
	var began, attemptedCommit time.Time
	store.InjectRequestFault(func(point RequestFault) error {
		if point == (RequestFault{Step: StepStartEpoch, Phase: FaultBeforeCommit}) {
			attemptedCommit = time.Now()
		}
		return nil
	})
	began = time.Now()
	epoch, err := store.StartEpoch(ctx, now)
	ended := time.Now()
	store.InjectRequestFault(nil)
	if releaseErr := <-released; releaseErr != nil {
		t.Fatal(releaseErr)
	}
	if !busyStore(err) || epoch != (RequestEpoch{}) {
		t.Fatalf("pruning behind a writer and reader: %v %v", epoch, err)
	}
	if attemptedCommit.IsZero() {
		t.Fatal("pruning did not reach the commit blocked by the reader")
	}
	// The commit may wait only for what the writer's hold and the deletion left
	// of the budget. The deletion's own duration depends on the machine, so it
	// is not bounded here. A fresh timeout at commit would wait 5s after the
	// writer's 3s hold.
	left := max(busyWait-attemptedCommit.Sub(began), 0)
	if waited := ended.Sub(attemptedCommit); waited > left+2*time.Second {
		t.Fatalf("the commit waited %s, want at most the %s left of one busy timeout", waited, left)
	}
	reader.run("ROLLBACK")
	if rows, counted := countRequests(t, store); rows != 24000 || counted != rows {
		t.Fatalf("a failed prune changed the old epoch: %d stored, %d counted", rows, counted)
	}
	var spill int
	if err := store.database.QueryRow("PRAGMA cache_spill").Scan(&spill); err != nil || spill == 0 {
		t.Fatalf("the connection did not restore cache spill: %d (%v)", spill, err)
	}
	startEpoch(t, store, now)
	if rows, counted := countRequests(t, store); rows != 0 || counted != 0 {
		t.Fatalf("pruning after readers released the file left %d stored, %d counted", rows, counted)
	}
}

// The driver reports a cancelled context for a statement even when SQLite
// completed it. A call cancelled while it waits to begin can therefore own a
// transaction it was told it does not have.
func TestACallCancelledWhileItBeginsLeavesNoTransactionBehind(t *testing.T) {
	ctx := context.Background()
	path := fencePath(t)
	store := openFence(t, path)
	epoch := startEpoch(t, store, fenceStart)
	witness := openFence(t, path)
	id := fenceID(epoch, 1)

	writer := holdLocks(t, path)
	for round := range 20 {
		writer.run("BEGIN IMMEDIATE")
		cancelled, cancel := context.WithCancel(ctx)
		failed := make(chan error, 1)
		go func() {
			_, err := store.Admit(cancelled, Admission{Epoch: epoch, ID: id, JobID: "job", Now: fenceStart})
			failed <- err
		}()
		// The admission is waiting for the writer. Cancel it and let the
		// writer go at once, so its BEGIN can succeed after the cancellation.
		time.Sleep(20 * time.Millisecond)
		cancel()
		writer.run("ROLLBACK")
		if err := <-failed; err == nil {
			t.Fatalf("round %d: a cancelled admission was granted", round)
		}

		// A transaction left open would swallow this change: the call would
		// succeed inside it and no other connection would ever see it.
		library := "/music/round-" + string(rune('a'+round))
		if err := store.Remember(ctx, library); err != nil {
			t.Fatalf("round %d: the store after a cancelled call: %v", round, err)
		}
		libraries, err := witness.List(ctx)
		if err != nil || len(libraries) != round+1 {
			t.Fatalf("round %d: another connection sees %d libraries: %v", round, len(libraries), err)
		}
		if _, found := storedRequest(t, witness, id); found {
			t.Fatalf("round %d: the cancelled admission left a row", round)
		}
	}
	if result := admit(t, store, epoch, id, "job"); result.Outcome != AdmitGranted {
		t.Fatalf("the store after cancelled calls: %+v", result)
	}
}

// Handles on one file contend for its lock as processes do, and a caller can
// wait out its timeout behind the others. Whatever each was told, one row is
// stored and one caller was granted it.
func TestAdmissionsOfOneIDFromSeveralHandlesGrantOne(t *testing.T) {
	path := fencePath(t)
	stores := []*Store{openFence(t, path), openFence(t, path), openFence(t, path), openFence(t, path)}
	epoch := startEpoch(t, stores[0], fenceStart)
	id := fenceID(epoch, 1)
	const callers = 40
	type answer struct {
		err    error
		result AdmitResult
	}
	answers := make([]answer, callers)
	var group sync.WaitGroup
	for n := range callers {
		group.Go(func() {
			result, err := stores[n%len(stores)].Admit(context.Background(), Admission{Epoch: epoch, ID: id, JobID: "job-" + string(rune('a'+n%26)), Now: fenceStart})
			answers[n] = answer{result: result, err: err}
		})
	}
	group.Wait()
	stored, _ := storedRequest(t, stores[0], id)
	granted, saw, busy := 0, 0, 0
	for n, told := range answers {
		switch {
		case busyStore(told.err) && told.result == (AdmitResult{}):
			busy++ // Told nothing, which is not a grant.
		case told.err != nil:
			t.Fatalf("caller %d: %v", n, told.err)
		case told.result.Outcome == AdmitGranted:
			granted++
		case told.result.Outcome == AdmitExists && told.result.Existing == stored:
			saw++
		default:
			t.Fatalf("caller %d was told %+v, stored is %+v", n, told.result, stored)
		}
	}
	if rows, counted := countRequests(t, stores[0]); granted != 1 || rows != 1 || counted != 1 || granted+saw+busy != callers {
		t.Fatalf("%d granted, %d saw the row, %d told nothing; %d rows, %d counted", granted, saw, busy, rows, counted)
	}
}
