package state

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// The request fence records which write requests a daemon admitted, so a
// request can be dispatched at most once and a request that was never
// admitted can be closed for good. Nothing in this file is reachable from a
// command or an HTTP route yet.
//
// Every function that changes the fence is one BEGIN IMMEDIATE transaction:
// SQLite takes its write lock before the first read, so the reads and the
// write of one call are a single step relative to every other call in every
// process that shares the state file.

// RequestCapacity is the number of request rows a store keeps. At the limit
// new rows are refused; no row is removed to make room.
const RequestCapacity = 200_000

// RequestRetention is how long an epoch is kept after it was sealed, or after
// its last row when its owner never sealed it.
const RequestRetention = 30 * 24 * time.Hour

const requestSchema = `
CREATE TABLE IF NOT EXISTS request_epochs(
	epoch BLOB PRIMARY KEY CHECK(length(epoch)=8),
	started_at INTEGER NOT NULL,
	active_at INTEGER NOT NULL,
	sealed_at INTEGER,
	row_count INTEGER NOT NULL DEFAULT 0 CHECK(row_count>=0)
) STRICT, WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS requests(
	id BLOB PRIMARY KEY CHECK(length(id)=24),
	state INTEGER NOT NULL CHECK(state BETWEEN 1 AND 5),
	job_id TEXT,
	history_id TEXT,
	error_code TEXT
) STRICT, WITHOUT ROWID`

// RequestEpoch names one start of a daemon. The zero epoch is never issued
// and stands for "no epoch".
type RequestEpoch [8]byte

func (e RequestEpoch) String() string { return hex.EncodeToString(e[:]) }

// RequestID is an epoch followed by sixteen bytes chosen by the client.
type RequestID [24]byte

func (id RequestID) String() string { return hex.EncodeToString(id[:]) }

// Epoch returns the epoch the ID was made for.
func (id RequestID) Epoch() RequestEpoch { return RequestEpoch(id[:8]) }

// ParseRequestID accepts exactly 48 lowercase hexadecimal characters.
func ParseRequestID(text string) (RequestID, bool) {
	var id RequestID
	if len(text) != 2*len(id) {
		return id, false
	}
	for _, c := range []byte(text) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return id, false
		}
	}
	_, err := hex.Decode(id[:], []byte(text))
	return id, err == nil
}

// RequestState is the stored state of a request row.
type RequestState int

const (
	// RequestAdmitted rows were inserted for a job that has no stored end.
	RequestAdmitted RequestState = iota + 1
	// RequestClosed rows were never dispatched and never will be.
	RequestClosed
	RequestSucceeded
	RequestFailed
	RequestCancelled
)

// Request is one stored row.
type Request struct {
	JobID     string
	HistoryID string
	ErrorCode string
	State     RequestState
	ID        RequestID
}

// Admission is the input of Admit.
type Admission struct {
	Now   time.Time
	JobID string
	ID    RequestID
	// Epoch is the admitting process's own live epoch.
	Epoch RequestEpoch
}

// AdmitOutcome says what an admission transaction found. The zero value is
// not an outcome: a failed call reports none.
type AdmitOutcome int

const (
	// AdmitGranted means the row was inserted and the commit succeeded. It is
	// the only outcome that allows the caller to dispatch.
	AdmitGranted AdmitOutcome = iota + 1
	// AdmitExists means a row for the ID was already stored.
	AdmitExists
	// AdmitEpochMismatch means the ID was made for another epoch.
	AdmitEpochMismatch
	// AdmitEpochLost means the process's epoch row is gone.
	AdmitEpochLost
	// AdmitEpochSealed means the process's epoch was sealed.
	AdmitEpochSealed
	// AdmitFull means the store holds its maximum number of rows.
	AdmitFull
)

// AdmitResult is the result of Admit. Existing is set for AdmitExists.
type AdmitResult struct {
	Existing Request
	Outcome  AdmitOutcome
}

// CloseOutcome says what a close transaction found. The zero value is not an
// outcome.
type CloseOutcome int

const (
	// CloseExists means a row was stored; it was not changed.
	CloseExists CloseOutcome = iota + 1
	// CloseInserted means the ID was absent and is now stored as closed.
	CloseInserted
	// CloseSealed means the ID is absent from a sealed epoch, which can never
	// receive it. Nothing was written.
	CloseSealed
	// CloseUnverifiable means the store cannot say whether the ID was or will
	// be admitted.
	CloseUnverifiable
	// CloseFull means the closing row could not be inserted at the limit.
	CloseFull
)

// CloseResult is the result of CloseRequest. Existing is set for CloseExists.
// EpochLost reports that the caller's own epoch row is gone.
type CloseResult struct {
	Existing  Request
	Outcome   CloseOutcome
	EpochLost bool
}

// RequestEnd is the stored end of an admitted request.
type RequestEnd struct {
	HistoryID string
	ErrorCode string
	// State is RequestSucceeded, RequestFailed or RequestCancelled.
	State RequestState
}

// RequestStep names a fence transaction for fault injection.
type RequestStep string

const (
	StepStartEpoch   RequestStep = "start"
	StepReplaceEpoch RequestStep = "replace"
	StepSealEpoch    RequestStep = "seal"
	StepAdmit        RequestStep = "admit"
	StepClose        RequestStep = "close"
	StepAbandon      RequestStep = "abandon"
	StepFinish       RequestStep = "finish"
)

// FaultPhase names a point inside a fence transaction.
type FaultPhase string

const (
	// FaultRead is reached by admissions and closes after the request row was
	// read and found absent, before the epoch row is read.
	FaultRead FaultPhase = "read"
	// FaultBeforeCommit is reached after the last statement. An error rolls
	// the transaction back.
	FaultBeforeCommit FaultPhase = "before-commit"
	// FaultAfterCommit is reached after a successful commit. An error is
	// returned although the write stands.
	FaultAfterCommit FaultPhase = "after-commit"
)

// RequestFault identifies one fault point.
type RequestFault struct {
	Step  RequestStep
	Phase FaultPhase
}

type requestSeams struct {
	fault atomic.Pointer[func(RequestFault) error]
	limit atomic.Int64
}

// InjectRequestFault installs a hook called at every fault point; nil removes
// it. It exists for tests: a returned error fails the call at that point, and
// a hook that does not return stands for a process abandoned there.
func (s *Store) InjectRequestFault(hook func(RequestFault) error) {
	if hook == nil {
		s.requests.fault.Store(nil)
		return
	}
	s.requests.fault.Store(&hook)
}

// LimitRequests replaces RequestCapacity for this handle so tests can reach
// the limit; zero restores it.
func (s *Store) LimitRequests(rows int) { s.requests.limit.Store(int64(rows)) }

func (s *Store) requestLimit() int64 {
	if limit := s.requests.limit.Load(); limit > 0 {
		return limit
	}
	return RequestCapacity
}

func (s *Store) requestFault(step RequestStep, phase FaultPhase) error {
	hook := s.requests.fault.Load()
	if hook == nil {
		return nil
	}
	return (*hook)(RequestFault{Step: step, Phase: phase})
}

// requestTx runs work as one write transaction. The commit is acknowledged
// only by a nil return; after any error the caller knows nothing about
// whether its write stands and must not repeat it.
//
// BEGIN and COMMIT share the lock wait. Pruning may otherwise try to take
// the commit lock early when SQLite spills dirty pages out of its cache.
func (s *Store) requestTx(ctx context.Context, step RequestStep, work func(*sql.Conn) error) (err error) {
	conn, err := s.database.Conn(ctx)
	if err != nil {
		return fmt.Errorf("request store %s: %w", step, err)
	}
	defer func() {
		if closeErr := conn.Close(); !errors.Is(closeErr, sql.ErrConnDone) {
			err = errors.Join(err, closeErr)
		}
	}()
	committed := false
	restoreTimeout := false
	restoreSpill := false
	// Armed before BEGIN: the driver reports a cancelled context even for a
	// statement SQLite completed, so a BEGIN that returned an error may have
	// opened the transaction. The connection must leave it whatever failed.
	defer func() {
		if !committed {
			_, rollbackErr := conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK")
			if rollbackErr != nil && !noRequestTransaction(rollbackErr) {
				err = errors.Join(err, fmt.Errorf("rollback request store: %w", rollbackErr), discardRequestConnection(conn))
				return
			}
		}
		if restoreTimeout {
			if _, restoreErr := conn.ExecContext(context.WithoutCancel(ctx), busyTimeout(busyWait)); restoreErr != nil {
				err = errors.Join(err, fmt.Errorf("restore request store timeout: %w", restoreErr), discardRequestConnection(conn))
				return
			}
		}
		if restoreSpill {
			if _, restoreErr := conn.ExecContext(context.WithoutCancel(ctx), "PRAGMA cache_spill=ON"); restoreErr != nil {
				err = errors.Join(err, fmt.Errorf("restore request store cache spill: %w", restoreErr), discardRequestConnection(conn))
			}
		}
	}()
	if step == StepStartEpoch {
		// This is the one transaction that may dirty an entire request table.
		restoreSpill = true
		if _, err = conn.ExecContext(ctx, "PRAGMA cache_spill=OFF"); err != nil {
			return fmt.Errorf("request store %s: %w", step, err)
		}
	}
	began := time.Now()
	if _, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("request store %s: %w", step, err)
	}
	if !s.requestTables.Load() {
		if _, err = conn.ExecContext(ctx, requestSchema); err != nil {
			return fmt.Errorf("request store %s: create the request tables: %w", step, err)
		}
	}
	if err = work(conn); err != nil {
		return fmt.Errorf("request store %s: %w", step, err)
	}
	if err = s.requestFault(step, FaultBeforeCommit); err != nil {
		return fmt.Errorf("request store %s: %w", step, err)
	}
	restoreTimeout = true
	if _, err = conn.ExecContext(ctx, busyTimeout(max(busyWait-time.Since(began), 0))); err != nil {
		return fmt.Errorf("request store %s: %w", step, err)
	}
	if _, err = conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("request store %s: %w", step, err)
	}
	committed = true
	s.requestTables.Store(true)
	if err = s.requestFault(step, FaultAfterCommit); err != nil {
		return fmt.Errorf("request store %s: %w", step, err)
	}
	return nil
}

// SQLite uses SQLITE_ERROR for ROLLBACK in autocommit mode.
func noRequestTransaction(err error) bool {
	var sqliteErr *sqlite.Error
	return errors.As(err, &sqliteErr) && sqliteErr.Code() == sqlite3.SQLITE_ERROR &&
		strings.Contains(sqliteErr.Error(), "cannot rollback - no transaction is active")
}

func discardRequestConnection(conn *sql.Conn) error {
	err := conn.Raw(func(any) error { return driver.ErrBadConn })
	if errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone) {
		return nil
	}
	return err
}

func busyTimeout(wait time.Duration) string {
	return fmt.Sprintf("PRAGMA busy_timeout=%d", wait.Milliseconds())
}

// StartEpoch stores a new epoch for a daemon that is starting and removes the
// epochs whose retention has passed. Only a daemon calls it.
func (s *Store) StartEpoch(ctx context.Context, now time.Time) (RequestEpoch, error) {
	epoch := newRequestEpoch()
	err := s.requestTx(ctx, StepStartEpoch, func(conn *sql.Conn) error {
		if err := insertRequestEpoch(ctx, conn, epoch, now); err != nil {
			return err
		}
		return pruneRequestEpochs(ctx, conn, now)
	})
	if err != nil {
		return RequestEpoch{}, err
	}
	return epoch, nil
}

// ReplaceEpoch gives a running daemon a new epoch after another process
// pruned its own. While the lost epoch's row still exists nothing is replaced
// and that epoch is returned.
func (s *Store) ReplaceEpoch(ctx context.Context, lost RequestEpoch, now time.Time) (epoch RequestEpoch, replaced bool, err error) {
	fresh := newRequestEpoch()
	err = s.requestTx(ctx, StepReplaceEpoch, func(conn *sql.Conn) error {
		_, exists, err := readRequestEpoch(ctx, conn, lost)
		if err != nil {
			return err
		}
		if exists {
			epoch, replaced = lost, false
			return nil
		}
		epoch, replaced = fresh, true
		return insertRequestEpoch(ctx, conn, fresh, now)
	})
	if err != nil {
		return RequestEpoch{}, false, err
	}
	return epoch, replaced, nil
}

// SealEpoch marks an epoch complete: no row can be inserted into it again. It
// only ever changes an existing unsealed row, and reports whether it did.
func (s *Store) SealEpoch(ctx context.Context, epoch RequestEpoch, now time.Time) (sealed bool, err error) {
	err = s.requestTx(ctx, StepSealEpoch, func(conn *sql.Conn) error {
		result, err := conn.ExecContext(ctx, "UPDATE request_epochs SET sealed_at=? WHERE epoch=? AND sealed_at IS NULL", now.Unix(), epoch[:])
		if err != nil {
			return err
		}
		sealed, err = changedOne(result)
		return err
	})
	if err != nil {
		return false, err
	}
	return sealed, nil
}

// Admit inserts the row that allows one dispatch of a request. Only
// AdmitGranted with a nil error permits the dispatch; after an error the
// caller must neither dispatch nor ask again.
func (s *Store) Admit(ctx context.Context, admission Admission) (AdmitResult, error) {
	if admission.JobID == "" {
		return AdmitResult{}, fmt.Errorf("request store %s: a job ID is required", StepAdmit)
	}
	if admission.Epoch == (RequestEpoch{}) || admission.ID.Epoch() != admission.Epoch {
		return AdmitResult{Outcome: AdmitEpochMismatch}, nil
	}
	var result AdmitResult
	err := s.requestTx(ctx, StepAdmit, func(conn *sql.Conn) error {
		existing, found, err := readRequest(ctx, conn, admission.ID)
		if err != nil {
			return err
		}
		if found {
			result = AdmitResult{Outcome: AdmitExists, Existing: existing}
			return nil
		}
		if err = s.requestFault(StepAdmit, FaultRead); err != nil {
			return err
		}
		sealed, exists, err := readRequestEpoch(ctx, conn, admission.Epoch)
		if err != nil {
			return err
		}
		if !exists {
			result.Outcome = AdmitEpochLost
			return nil
		}
		if sealed {
			result.Outcome = AdmitEpochSealed
			return nil
		}
		full, err := s.requestsFull(ctx, conn)
		if err != nil {
			return err
		}
		if full {
			result.Outcome = AdmitFull
			return nil
		}
		result.Outcome = AdmitGranted
		return insertRequest(ctx, conn, Request{ID: admission.ID, State: RequestAdmitted, JobID: admission.JobID}, admission.Now)
	})
	if err != nil {
		return AdmitResult{}, err
	}
	return result, nil
}

// CloseRequest reports the stored row of an ID or, when the ID is provably
// absent, makes sure it can never be admitted. epoch is the caller's own live
// epoch, or the zero epoch for a caller without one. An existing row is never
// changed.
func (s *Store) CloseRequest(ctx context.Context, epoch RequestEpoch, id RequestID, now time.Time) (CloseResult, error) {
	var result CloseResult
	err := s.requestTx(ctx, StepClose, func(conn *sql.Conn) error {
		existing, found, err := readRequest(ctx, conn, id)
		if err != nil {
			return err
		}
		if found {
			result = CloseResult{Outcome: CloseExists, Existing: existing}
			return nil
		}
		if err = s.requestFault(StepClose, FaultRead); err != nil {
			return err
		}
		own := epoch != (RequestEpoch{}) && id.Epoch() == epoch
		sealed, exists, err := readRequestEpoch(ctx, conn, id.Epoch())
		if err != nil {
			return err
		}
		switch {
		case !exists:
			result = CloseResult{Outcome: CloseUnverifiable, EpochLost: own}
			return nil
		case sealed:
			result.Outcome = CloseSealed
			return nil
		case !own:
			result.Outcome = CloseUnverifiable
			return nil
		}
		full, err := s.requestsFull(ctx, conn)
		if err != nil {
			return err
		}
		if full {
			result.Outcome = CloseFull
			return nil
		}
		result.Outcome = CloseInserted
		return insertRequest(ctx, conn, Request{ID: id, State: RequestClosed}, now)
	})
	if err != nil {
		return CloseResult{}, err
	}
	return result, nil
}

// AbandonAdmission closes the caller's own admission when its job could not
// be started. It changes only a row that is still admitted under jobID, and
// reports whether it did.
func (s *Store) AbandonAdmission(ctx context.Context, id RequestID, jobID string) (bool, error) {
	return s.updateAdmitted(ctx, StepAbandon, "UPDATE requests SET state=?, job_id=NULL WHERE id=? AND state=? AND job_id=?", RequestClosed, id[:], RequestAdmitted, jobID)
}

// FinishRequest stores the end of the caller's own admitted request. It
// changes only a row that is still admitted under jobID, and reports whether
// it did.
func (s *Store) FinishRequest(ctx context.Context, id RequestID, jobID string, end RequestEnd) (bool, error) {
	if end.State != RequestSucceeded && end.State != RequestFailed && end.State != RequestCancelled {
		return false, fmt.Errorf("request store %s: state %d does not end a request", StepFinish, end.State)
	}
	return s.updateAdmitted(ctx, StepFinish, "UPDATE requests SET state=?, history_id=?, error_code=? WHERE id=? AND state=? AND job_id=?", end.State, nullable(end.HistoryID), nullable(end.ErrorCode), id[:], RequestAdmitted, jobID)
}

func (s *Store) updateAdmitted(ctx context.Context, step RequestStep, statement string, arguments ...any) (changed bool, err error) {
	err = s.requestTx(ctx, step, func(conn *sql.Conn) error {
		result, err := conn.ExecContext(ctx, statement, arguments...)
		if err != nil {
			return err
		}
		changed, err = changedOne(result)
		return err
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

// Request reads one row without changing anything.
func (s *Store) Request(ctx context.Context, id RequestID) (Request, bool, error) {
	return readRequest(ctx, s.database, id)
}

type requestQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func readRequest(ctx context.Context, source requestQuerier, id RequestID) (Request, bool, error) {
	var job, history, code sql.NullString
	request := Request{ID: id}
	err := source.QueryRowContext(ctx, "SELECT state, job_id, history_id, error_code FROM requests WHERE id=?", id[:]).Scan(&request.State, &job, &history, &code)
	if errors.Is(err, sql.ErrNoRows) {
		return Request{}, false, nil
	}
	if err != nil {
		return Request{}, false, err
	}
	request.JobID, request.HistoryID, request.ErrorCode = job.String, history.String, code.String
	return request, true, nil
}

func readRequestEpoch(ctx context.Context, conn *sql.Conn, epoch RequestEpoch) (sealed, exists bool, err error) {
	var sealedAt sql.NullInt64
	err = conn.QueryRowContext(ctx, "SELECT sealed_at FROM request_epochs WHERE epoch=?", epoch[:]).Scan(&sealedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return sealedAt.Valid, true, nil
}

func (s *Store) requestsFull(ctx context.Context, conn *sql.Conn) (bool, error) {
	var rows int64
	if err := conn.QueryRowContext(ctx, "SELECT COALESCE(SUM(row_count),0) FROM request_epochs").Scan(&rows); err != nil {
		return false, err
	}
	return rows >= s.requestLimit(), nil
}

// insertRequest stores a row under its epoch and counts it there. Rows are
// only inserted under the inserting process's own unsealed epoch, which the
// callers have just read in the same transaction.
func insertRequest(ctx context.Context, conn *sql.Conn, request Request, now time.Time) error {
	if _, err := conn.ExecContext(ctx, "INSERT INTO requests(id, state, job_id) VALUES(?,?,?)", request.ID[:], request.State, nullable(request.JobID)); err != nil {
		return err
	}
	epoch := request.ID.Epoch()
	_, err := conn.ExecContext(ctx, "UPDATE request_epochs SET row_count=row_count+1, active_at=max(active_at,?) WHERE epoch=?", now.Unix(), epoch[:])
	return err
}

func insertRequestEpoch(ctx context.Context, conn *sql.Conn, epoch RequestEpoch, now time.Time) error {
	_, err := conn.ExecContext(ctx, "INSERT INTO request_epochs(epoch, started_at, active_at) VALUES(?,?,?)", epoch[:], now.Unix(), now.Unix())
	return err
}

// pruneRequestEpochs removes every epoch whose retention has passed, with all
// of its rows. An epoch started at now is inside its retention, so the epoch
// the same transaction inserted is never among them.
func pruneRequestEpochs(ctx context.Context, conn *sql.Conn, now time.Time) error {
	cutoff := now.Add(-RequestRetention).Unix()
	rows, err := conn.QueryContext(ctx, "SELECT epoch FROM request_epochs WHERE COALESCE(sealed_at, active_at)<=?", cutoff)
	if err != nil {
		return err
	}
	var expired []RequestEpoch
	for rows.Next() {
		var value []byte
		if err = rows.Scan(&value); err != nil {
			return errors.Join(err, rows.Close())
		}
		expired = append(expired, RequestEpoch(value))
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, epoch := range expired {
		first, last := epochRange(epoch)
		if _, err = conn.ExecContext(ctx, "DELETE FROM requests WHERE id>=? AND id<=?", first[:], last[:]); err != nil {
			return err
		}
		if _, err = conn.ExecContext(ctx, "DELETE FROM request_epochs WHERE epoch=?", epoch[:]); err != nil {
			return err
		}
	}
	return nil
}

// epochRange returns the smallest and largest ID an epoch can hold.
func epochRange(epoch RequestEpoch) (first, last RequestID) {
	copy(first[:], epoch[:])
	copy(last[:], epoch[:])
	copy(last[len(epoch):], bytes.Repeat([]byte{0xff}, len(last)-len(epoch)))
	return first, last
}

func newRequestEpoch() RequestEpoch {
	var epoch RequestEpoch
	for epoch == (RequestEpoch{}) {
		rand.Read(epoch[:]) // crypto/rand.Read never fails.
	}
	return epoch
}

func changedOne(result sql.Result) (bool, error) {
	rows, err := result.RowsAffected()
	return rows == 1, err
}

func nullable(text string) any {
	if text == "" {
		return nil
	}
	return text
}
