package state

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/testprocess"
)

// These tests put two real OS processes on one state file: the test process
// and a helper that runs the request functions on its own store handle.

const fenceHelperStore = "ENGINE_STATE_FENCE_HELPER"

// fenceHelperFileLimit, when set, is the largest file in bytes the helper
// process may write, applied before it opens the store.
const fenceHelperFileLimit = "ENGINE_STATE_FENCE_FILE_LIMIT"

// TestRequestFenceProcess is the body of the helper process; it does nothing
// in an ordinary test run. It answers every command line with one line.
func TestRequestFenceProcess(t *testing.T) {
	path := os.Getenv(fenceHelperStore)
	if path == "" {
		return
	}
	var restoreLimit func() error
	if limit := os.Getenv(fenceHelperFileLimit); limit != "" {
		bytes, err := strconv.ParseInt(limit, 10, 64)
		if err == nil {
			restoreLimit, err = limitFileSize(bytes)
		}
		if err != nil {
			fmt.Println("error", err)
			os.Exit(1)
		}
	}
	store, err := Open(path)
	if err != nil {
		fmt.Println("error", err)
		os.Exit(1)
	}
	helper := &fenceHelper{store: store, input: bufio.NewScanner(os.Stdin)}
	for helper.input.Scan() {
		words := strings.Fields(helper.input.Text())
		if len(words) > 0 && words[0] == "announce" {
			// Say that the command was read before running it, so a test knows
			// that a missing reply is the command waiting and not this process
			// still starting.
			fmt.Println("attempting")
			words = words[1:]
		}
		fmt.Println(helper.run(words))
	}
	// Coverage is emitted on exit, after the disk-failure exercise ends.
	if restoreLimit != nil {
		if err := restoreLimit(); err != nil {
			fmt.Println("error", err)
			os.Exit(1)
		}
	}
	os.Exit(0) // Leave without the test binary's own summary lines.
}

type fenceHelper struct {
	store *Store
	input *bufio.Scanner
	epoch RequestEpoch
}

func (h *fenceHelper) run(words []string) string {
	ctx := context.Background()
	if len(words) == 0 {
		return "error empty command"
	}
	argument := func(n int) string {
		if n < len(words) {
			return words[n]
		}
		return ""
	}
	number := func(n int) int64 {
		value, _ := strconv.ParseInt(argument(n), 10, 64)
		return value
	}
	id, _ := ParseRequestID(argument(1))
	switch words[0] {
	case "start":
		epoch, err := h.store.StartEpoch(ctx, time.Unix(number(1), 0))
		if err != nil {
			return "error " + err.Error()
		}
		h.epoch = epoch
		return "epoch " + epoch.String()
	case "seal":
		sealed, err := h.store.SealEpoch(ctx, h.epoch, time.Unix(number(1), 0))
		if err != nil {
			return "error " + err.Error()
		}
		return fmt.Sprint("sealed ", sealed)
	case "limit":
		h.store.LimitRequests(int(number(1)))
		return "limited"
	case "admit":
		return h.admit(ctx, id, argument(2), time.Unix(number(3), 0))
	case "close":
		result, err := h.store.CloseRequest(ctx, h.epoch, id, time.Unix(number(2), 0))
		if err != nil {
			return "error " + err.Error()
		}
		return fmt.Sprint("close ", closeWord(result))
	case "hold":
		// The next call that reaches this point reports it and waits there for
		// one more line, or for the end of this process.
		point := RequestFault{Step: RequestStep(argument(1)), Phase: FaultPhase(argument(2))}
		h.store.InjectRequestFault(func(reached RequestFault) error {
			if reached != point {
				return nil
			}
			fmt.Println("held")
			if !h.input.Scan() {
				return errors.New("the test ended while this process was held")
			}
			return nil
		})
		return "holding"
	case "list":
		libraries, err := h.store.List(ctx)
		if err != nil {
			return "error " + err.Error()
		}
		names := make([]string, len(libraries))
		for i, library := range libraries {
			names[i] = library.Path
		}
		return "libraries " + strings.Join(names, ",")
	case "remember":
		if err := h.store.Remember(ctx, argument(1)); err != nil {
			return "error " + err.Error()
		}
		return "remembered"
	case "stream":
		// Admit every second ID of the epoch, then seal it, and report what
		// every admission was told: g for granted, b for a busy store.
		at := time.Unix(number(2), 0)
		var told strings.Builder
		for n := 0; n < int(number(1)); n += 2 {
			began := time.Now()
			switch reply := h.admit(ctx, fenceID(h.epoch, n), "job", at); {
			case reply == "admit granted":
				told.WriteByte('g')
			case strings.Contains(reply, "SQLITE_BUSY"):
				told.WriteByte('b')
			default:
				return fmt.Sprintf("error ID %d: %s", n, reply)
			}
			pauseAfter(began)
		}
		// A seal that waited out a busy store told nothing and changed
		// nothing, so the same seal is tried again.
		var err error
		for range 3 {
			var sealed bool
			if sealed, err = h.store.SealEpoch(ctx, h.epoch, at); err == nil && !sealed {
				return "error the epoch was already sealed or is gone"
			}
			if err == nil {
				return "told " + told.String()
			}
		}
		return "error seal " + err.Error()
	}
	return "error unknown command " + words[0]
}

// pauseAfter leaves the store alone for as long as the call that began at
// began took. SQLite's busy wait has no queue, so two processes that each
// take the lock again at once can starve one another for a whole timeout;
// a process that stays away as long as it stayed leaves the other its turn.
func pauseAfter(began time.Time) {
	time.Sleep(max(time.Since(began), time.Millisecond))
}

func (h *fenceHelper) admit(ctx context.Context, id RequestID, job string, now time.Time) string {
	result, err := h.store.Admit(ctx, Admission{Epoch: h.epoch, ID: id, JobID: job, Now: now})
	if err != nil {
		return "error " + err.Error()
	}
	return "admit " + map[AdmitOutcome]string{
		AdmitGranted: "granted", AdmitExists: "exists", AdmitEpochMismatch: "mismatch",
		AdmitEpochLost: "lost", AdmitEpochSealed: "sealed", AdmitFull: "full",
	}[result.Outcome]
}

func closeWord(result CloseResult) string {
	word := map[CloseOutcome]string{
		CloseExists: "exists", CloseInserted: "inserted", CloseSealed: "sealed",
		CloseUnverifiable: "unverifiable", CloseFull: "full",
	}[result.Outcome]
	if result.EpochLost {
		word += " lost"
	}
	return word
}

type fenceProcess struct {
	*testprocess.Process
	t *testing.T
}

func startFenceProcess(t *testing.T, path string, environment ...string) *fenceProcess {
	t.Helper()
	command := testprocess.Command(t, "^TestRequestFenceProcess$")
	command.Env = append(append(os.Environ(), fenceHelperStore+"="+path), environment...)
	return &fenceProcess{Process: testprocess.Start(t, command), t: t}
}

// heldCall is a store call stopped at a fault point until it is released.
type heldCall struct {
	reached  chan struct{}
	returned chan struct{}
	release  func()
	point    RequestFault
	err      error
}

// holdAt runs call with store's fault hook stopping it at point. The call is
// released and joined when the test ends, however the test ends, so a failure
// never leaves a transaction open behind it.
func holdAt(t testing.TB, store *Store, point RequestFault, call func() error) *heldCall {
	t.Helper()
	gate := make(chan struct{})
	var reach, open sync.Once
	held := &heldCall{reached: make(chan struct{}), returned: make(chan struct{}), point: point}
	held.release = func() { open.Do(func() { close(gate) }) }
	store.InjectRequestFault(func(reached RequestFault) error {
		if reached == point {
			reach.Do(func() { close(held.reached) })
			<-gate
		}
		return nil
	})
	go func() {
		defer close(held.returned)
		held.err = call()
	}()
	t.Cleanup(func() {
		held.release()
		select {
		case <-held.returned:
		case <-time.After(testprocess.ReplyTimeout):
			t.Errorf("a call released at %v did not return", point)
		}
		store.InjectRequestFault(nil)
	})
	return held
}

// await waits until the call is stopped at its point. A call that returns
// without reaching it, or does not reach it in time, is an error.
func (h *heldCall) await(wait time.Duration) error {
	select {
	case <-h.reached:
		return nil
	case <-h.returned:
		// Reaching the point and returning cannot both be ready: a call at
		// its point returns only after it is released.
		return fmt.Errorf("the call returned without stopping at %v: %w", h.point, h.err)
	case <-time.After(wait):
		return fmt.Errorf("the call did not reach %v within %s", h.point, wait)
	}
}

// finish releases the call and returns its error.
func (h *heldCall) finish(wait time.Duration) error {
	h.release()
	select {
	case <-h.returned:
		return h.err
	case <-time.After(wait):
		return fmt.Errorf("the call released at %v did not return within %s", h.point, wait)
	}
}

func TestAHeldCallThatNeverStopsIsReportedInsteadOfWaitedFor(t *testing.T) {
	point := RequestFault{Step: StepClose, Phase: FaultRead}
	path := fencePath(t)
	store := openFence(t, path)
	epoch := startEpoch(t, store, fenceStart)
	stored := fenceID(epoch, 1)
	admit(t, store, epoch, stored, "job")

	// A close that finds a row never reads the epoch, so it never stops.
	skipped := holdAt(t, store, point, func() error {
		_, err := store.CloseRequest(context.Background(), epoch, stored, fenceStart)
		return err
	})
	if err := skipped.await(testprocess.ReplyTimeout); err == nil || !strings.Contains(err.Error(), "returned without stopping") {
		t.Fatalf("a call that skipped its point: %v", err)
	}

	// A close that fails before its point.
	broken := openFence(t, path)
	if err := broken.Close(); err != nil {
		t.Fatal(err)
	}
	failed := holdAt(t, broken, point, func() error {
		_, err := broken.CloseRequest(context.Background(), epoch, fenceID(epoch, 2), fenceStart)
		return err
	})
	if err := failed.await(testprocess.ReplyTimeout); err == nil || !strings.Contains(err.Error(), "database is closed") {
		t.Fatalf("a call that failed before its point: %v", err)
	}

	// A call that neither stops nor returns, and one that is never let go.
	stuck := &heldCall{reached: make(chan struct{}), returned: make(chan struct{}), release: func() {}, point: point}
	if err := stuck.await(20 * time.Millisecond); err == nil || !strings.Contains(err.Error(), "did not reach") {
		t.Fatalf("a call that is stuck before its point: %v", err)
	}
	if err := stuck.finish(20 * time.Millisecond); err == nil || !strings.Contains(err.Error(), "did not return") {
		t.Fatalf("a call that is stuck after its release: %v", err)
	}

	// A held call is released when its test ends, with no step of the test
	// doing it: the transaction it held is over and the store is free.
	t.Run("released by the end of the test", func(t *testing.T) {
		held := holdAt(t, store, point, func() error {
			_, err := store.CloseRequest(context.Background(), epoch, fenceID(epoch, 3), fenceStart)
			return err
		})
		if err := held.await(testprocess.ReplyTimeout); err != nil {
			t.Fatal(err)
		}
	})
	if result := closeRequest(t, store, epoch, fenceID(epoch, 3)); result.Outcome != CloseExists || result.Existing.State != RequestClosed {
		t.Fatalf("the close a finished test released: %+v", result)
	}
}

func (p *fenceProcess) call(format string, arguments ...any) string {
	p.t.Helper()
	reply, err := p.Call(fmt.Sprintf(format, arguments...))
	if err != nil {
		p.t.Fatalf("helper process: %v", err)
	}
	return reply
}

func (p *fenceProcess) start(now time.Time) RequestEpoch {
	p.t.Helper()
	reply := p.call("start %d", now.Unix())
	id, ok := ParseRequestID(strings.TrimPrefix(reply, "epoch ") + strings.Repeat("0", 32))
	if !ok {
		p.t.Fatalf("helper process start: %q", reply)
	}
	return id.Epoch()
}

func TestACloseHoldsTheStoreBetweenItsTwoReads(t *testing.T) {
	path := fencePath(t)
	closer := openFence(t, path)
	owner := startFenceProcess(t, path)
	epoch := owner.start(fenceStart)
	id := fenceID(epoch, 1)

	var closed CloseResult
	held := holdAt(t, closer, RequestFault{Step: StepClose, Phase: FaultRead}, func() (err error) {
		closed, err = closer.CloseRequest(context.Background(), RequestEpoch{}, id, fenceStart)
		return err
	})
	if err := held.await(testprocess.ReplyTimeout); err != nil {
		t.Fatal(err)
	}

	// The close has read "no row" and not yet the epoch. An admission of the
	// same ID in the other process must wait for it. The other process first
	// says that it has the command, so the silence that follows is its
	// admission waiting.
	if reply := owner.call("announce admit %s job %d", id, fenceStart.Unix()); reply != "attempting" {
		t.Fatalf("the other process before its admission: %q", reply)
	}
	if reply, err := owner.Receive(700 * time.Millisecond); !errors.Is(err, testprocess.ErrNoReply) {
		t.Fatalf("the admission finished inside the close: %q %v", reply, err)
	}
	if err := held.finish(testprocess.ReplyTimeout); err != nil {
		t.Fatal(err)
	}
	if closed.Outcome != CloseUnverifiable {
		t.Fatalf("a close of another process's unsealed epoch: %+v", closed)
	}
	if reply, err := owner.Receive(testprocess.ReplyTimeout); err != nil || reply != "admit granted" {
		t.Fatalf("the admission after the close: %q %v", reply, err)
	}
	closer.InjectRequestFault(nil)
	if result := closeRequest(t, closer, RequestEpoch{}, id); result.Outcome != CloseExists || result.Existing.State != RequestAdmitted {
		t.Fatalf("the admitted ID seen from the other process: %+v", result)
	}
}

// closeBehind closes id while the other process holds the store's write lock
// at a fault point, lets that process go once the close has had time to be
// answered and was not, and returns what the close and the held call were
// told.
func closeBehind(t *testing.T, closer *Store, holder *fenceProcess, id RequestID) (CloseResult, string) {
	t.Helper()
	type answer struct {
		err    error
		result CloseResult
	}
	answered := make(chan answer, 1)
	go func() {
		result, err := closer.CloseRequest(context.Background(), RequestEpoch{}, id, fenceStart)
		answered <- answer{result: result, err: err}
	}()
	select {
	case early := <-answered:
		t.Fatalf("a close was answered inside another process's transaction: %+v %v", early.result, early.err)
	case <-time.After(300 * time.Millisecond):
	}
	reply := holder.call("go")
	select {
	case late := <-answered:
		if late.err != nil {
			t.Fatal(late.err)
		}
		return late.result, reply
	case <-time.After(testprocess.ReplyTimeout):
		t.Fatal("a close behind a finished transaction was not answered")
	}
	return CloseResult{}, ""
}

// The seal and the admissions belong to one process and the closes to
// another. Every step that can overlap is made to: the owner is stopped with
// its transaction open, the close is started behind it, and only then is the
// owner let go.
func TestNoIDIsAdmittedInOneProcessAndClosedBySealInAnother(t *testing.T) {
	path := fencePath(t)
	closer := openFence(t, path)
	owner := startFenceProcess(t, path)
	epoch := owner.start(fenceStart)
	now := fenceStart.Unix()
	early, racing, absent, late := fenceID(epoch, 1), fenceID(epoch, 2), fenceID(epoch, 3), fenceID(epoch, 4)
	admitted := func(id RequestID) {
		t.Helper()
		if result := closeRequest(t, closer, RequestEpoch{}, id); result.Outcome != CloseExists || result.Existing.State != RequestAdmitted {
			t.Fatalf("an admitted ID seen from the other process: %+v", result)
		}
	}
	hold := func(point, command string) {
		t.Helper()
		if reply := owner.call("hold %s", point); reply != "holding" {
			t.Fatal(reply)
		}
		if reply := owner.call("%s", command); reply != "held" {
			t.Fatalf("%q stopped at %q: %q", command, point, reply)
		}
	}

	// Before the seal an absent ID proves nothing, and can still be admitted.
	if result := closeRequest(t, closer, RequestEpoch{}, early); result.Outcome != CloseUnverifiable {
		t.Fatalf("an absent ID of an unsealed epoch: %+v", result)
	}
	if reply := owner.call("admit %s job %d", early, now); reply != "admit granted" {
		t.Fatal(reply)
	}
	admitted(early)

	// A close behind an admission that has not committed sees the row.
	hold("admit before-commit", fmt.Sprintf("admit %s job %d", racing, now))
	if result, reply := closeBehind(t, closer, owner, racing); reply != "admit granted" || result.Outcome != CloseExists || result.Existing.State != RequestAdmitted {
		t.Fatalf("a close behind an admission: %+v, and the admission: %q", result, reply)
	}

	// A close behind the seal is answered by the seal, and writes nothing.
	hold("seal before-commit", fmt.Sprintf("seal %d", now))
	if result, reply := closeBehind(t, closer, owner, absent); reply != "sealed true" || result.Outcome != CloseSealed {
		t.Fatalf("a close behind the seal: %+v, and the seal: %q", result, reply)
	}

	// After the seal nothing is admitted, so "closed" stays true.
	for _, id := range []RequestID{absent, late} {
		if reply := owner.call("admit %s job %d", id, now); reply != "admit sealed" {
			t.Fatalf("an admission after the seal: %q", reply)
		}
		if result := closeRequest(t, closer, RequestEpoch{}, id); result.Outcome != CloseSealed {
			t.Fatalf("an absent ID of the sealed epoch: %+v", result)
		}
	}
	admitted(early)
	admitted(racing)
	if rows, counted := countRequests(t, closer); rows != 2 || counted != 2 {
		t.Fatalf("%d rows and %d counted: a close under the seal wrote", rows, counted)
	}
}

// streamTimeout bounds a whole stream of the helper process. Each of its
// admissions may wait out a busy store.
const streamTimeout = 5 * time.Minute

// The same rule without a script: one process admits a stream of IDs and
// seals, the other closes the same IDs all the while. What every call was
// told is kept and checked. A busy store tells a call nothing, which is
// allowed; a stream no close fell into shows nothing, and is run again.
func TestAdmissionsRacingClosesInAnotherProcessAgreeAcrossTheSeal(t *testing.T) {
	path := fencePath(t)
	closer := openFence(t, path)
	owner := startFenceProcess(t, path)
	const attempts = 5
	for attempt := 1; !streamAgainstCloses(t, closer, owner); attempt++ {
		if attempt == attempts {
			t.Fatalf("in %d streams no close was answered between an admission and the seal", attempts)
		}
	}
}

// streamAgainstCloses runs one stream and reports whether a close was
// answered while the stream was under way.
func streamAgainstCloses(t *testing.T, closer *Store, owner *fenceProcess) (overlapped bool) {
	t.Helper()
	const ids = 120
	epoch := owner.start(fenceStart)
	if err := owner.Send(fmt.Sprintf("stream %d %d", ids, fenceStart.Unix())); err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	go func() {
		reply, err := owner.Receive(streamTimeout)
		if err != nil {
			reply = "error " + err.Error()
		}
		done <- reply
	}()

	closedBySeal := make([]bool, ids)
	sawRow := false
	var reply string
	for n := 0; reply == ""; n = (n + 1) % ids {
		began := time.Now()
		result, err := closer.CloseRequest(context.Background(), RequestEpoch{}, fenceID(epoch, n), fenceStart)
		switch {
		case err != nil:
			// The close waited out a busy store and was told nothing.
			if !busyStore(err) {
				t.Fatal(err)
			}
		case result.Outcome == CloseSealed:
			closedBySeal[n] = true
		case result.Outcome == CloseExists && result.Existing.State == RequestAdmitted:
			sawRow = true
		case result.Outcome == CloseUnverifiable:
			// Unsealed. After a row was seen, that is between an admission
			// and the seal.
			overlapped = overlapped || sawRow
		default:
			t.Fatalf("ID %d closed from the other process: %+v", n, result)
		}
		pauseAfter(began)
		select {
		case reply = <-done:
		default:
		}
	}
	told, ok := strings.CutPrefix(reply, "told ")
	if !ok || len(told) != ids/2 {
		t.Fatalf("helper process stream: %q", reply)
	}
	if !strings.Contains(told, "g") {
		t.Fatalf("no admission of the stream was granted: %q", told)
	}
	rows := 0
	for n := range ids {
		answer := byte('-') // The stream never tried the odd IDs.
		if n%2 == 0 {
			answer = told[n/2]
		}
		result := closeRequest(t, closer, RequestEpoch{}, fenceID(epoch, n))
		stored := result.Outcome == CloseExists && result.Existing.State == RequestAdmitted
		if stored {
			rows++
		}
		switch {
		case !stored && result.Outcome != CloseSealed:
			t.Fatalf("ID %d after the seal: %+v", n, result)
		case stored && closedBySeal[n]:
			t.Fatalf("ID %d has a row and was also answered closed (its admission was told %q)", n, answer)
		case answer == 'g' && !stored:
			t.Fatalf("granted ID %d has no row after the seal: %+v", n, result)
		case answer == '-' && stored:
			t.Fatalf("ID %d was never tried and has a row: %+v", n, result)
		}
		// An admission told nothing ('b') may or may not have its row.
	}
	if row, found := storedEpoch(t, closer, epoch); !found || row.rows != int64(rows) {
		t.Fatalf("the epoch counts %+v (%v), its rows are %d: a close under the seal wrote", row, found, rows)
	}
	return overlapped
}

func TestAPruneAndACloseInAnotherProcessNeverReopenAnID(t *testing.T) {
	path := fencePath(t)
	pruner := openFence(t, path)
	owner := startFenceProcess(t, path)
	later := fenceStart.Add(RequestRetention)

	t.Run("the close commits first", func(t *testing.T) {
		epoch := owner.start(fenceStart)
		id := fenceID(epoch, 1)
		if reply := owner.call("close %s %d", id, later.Unix()); reply != "close inserted" {
			t.Fatal(reply)
		}
		startEpoch(t, pruner, later)
		if _, found := storedEpoch(t, pruner, epoch); !found {
			t.Fatal("an epoch with a new row was pruned")
		}
		if reply := owner.call("admit %s job %d", id, later.Unix()); reply != "admit exists" {
			t.Fatal(reply)
		}
	})
	t.Run("the prune commits first", func(t *testing.T) {
		epoch := owner.start(fenceStart)
		id := fenceID(epoch, 1)
		startEpoch(t, pruner, later)
		if reply := owner.call("close %s %d", id, later.Unix()); reply != "close unverifiable lost" {
			t.Fatal(reply)
		}
		if reply := owner.call("admit %s job %d", id, later.Unix()); reply != "admit lost" {
			t.Fatal(reply)
		}
		if _, found := storedRequest(t, pruner, id); found {
			t.Fatal("a row was stored under a pruned epoch")
		}
	})
	t.Run("both at once", func(t *testing.T) {
		for round := range 20 {
			epoch := owner.start(fenceStart)
			id := fenceID(epoch, round)
			var group sync.WaitGroup
			var pruneErr error
			group.Go(func() { _, pruneErr = pruner.StartEpoch(context.Background(), later) })
			closed := owner.call("close %s %d", id, later.Unix())
			group.Wait()
			if pruneErr != nil {
				t.Fatal(pruneErr)
			}
			admitted := owner.call("admit %s job %d", id, later.Unix())
			_, kept := storedEpoch(t, pruner, epoch)
			switch {
			case closed == "close inserted" && admitted == "admit exists" && kept:
			case closed == "close unverifiable lost" && admitted == "admit lost" && !kept:
			default:
				t.Fatalf("round %d: %q, then %q, epoch kept %v", round, closed, admitted, kept)
			}
		}
	})
}

func TestTheLastSlotGoesToOneOfTwoProcesses(t *testing.T) {
	path := fencePath(t)
	admitter := openFence(t, path)
	own := startEpoch(t, admitter, fenceStart)
	other := startFenceProcess(t, path)
	theirs := other.start(fenceStart)
	first := fenceID(own, 0)
	if result := admit(t, admitter, own, first, "job-first"); result.Outcome != AdmitGranted {
		t.Fatalf("%+v", result)
	}
	for round := 1; round <= 20; round++ {
		rows, _ := countRequests(t, admitter)
		admitter.LimitRequests(rows + 1)
		if reply := other.call("limit %d", rows+1); reply != "limited" {
			t.Fatal(reply)
		}
		var group sync.WaitGroup
		var admitted AdmitResult
		var admitErr error
		group.Go(func() {
			admitted, admitErr = admitter.Admit(context.Background(), Admission{Epoch: own, ID: fenceID(own, round), JobID: "job", Now: fenceStart})
		})
		closed := other.call("close %s %d", fenceID(theirs, round), fenceStart.Unix())
		group.Wait()
		if admitErr != nil {
			t.Fatal(admitErr)
		}
		switch {
		case admitted.Outcome == AdmitGranted && closed == "close full":
		case admitted.Outcome == AdmitFull && closed == "close inserted":
		default:
			t.Fatalf("round %d: admission %+v, close %q", round, admitted, closed)
		}
		if after, counted := countRequests(t, admitter); after != rows+1 || counted != rows+1 {
			t.Fatalf("round %d: %d rows, %d counted, limit %d", round, after, counted, rows+1)
		}
		// A full store still answers for the IDs it holds.
		if result := admit(t, admitter, own, first, "job-again"); result.Outcome != AdmitExists || result.Existing.JobID != "job-first" {
			t.Fatalf("round %d: a known ID at the limit: %+v", round, result)
		}
		if reply := other.call("close %s %d", first, fenceStart.Unix()); reply != "close exists" {
			t.Fatalf("round %d: a known ID closed at the limit: %q", round, reply)
		}
	}
}

func TestAKilledProcessLeavesWhatItCommitted(t *testing.T) {
	path := fencePath(t)
	survivor := openFence(t, path)

	t.Run("killed after its admission committed", func(t *testing.T) {
		victim := startFenceProcess(t, path)
		epoch := victim.start(fenceStart)
		id := fenceID(epoch, 1)
		if reply := victim.call("hold admit after-commit"); reply != "holding" {
			t.Fatal(reply)
		}
		if reply := victim.call("admit %s job-lost %d", id, fenceStart.Unix()); reply != "held" {
			t.Fatal(reply)
		}
		if err := victim.Kill(); err != nil {
			t.Fatal(err)
		}
		if request, found := storedRequest(t, survivor, id); !found || request.State != RequestAdmitted || request.JobID != "job-lost" {
			t.Fatalf("the committed admission of a killed process: %+v %v", request, found)
		}
		if row, found := storedEpoch(t, survivor, epoch); !found || row.sealed.Valid || row.rows != 1 {
			t.Fatalf("the epoch of a killed process: %+v %v", row, found)
		}
		if result := closeRequest(t, survivor, RequestEpoch{}, fenceID(epoch, 2)); result.Outcome != CloseUnverifiable {
			t.Fatalf("an absent ID of a killed process: %+v", result)
		}
	})
	t.Run("killed before its admission committed", func(t *testing.T) {
		victim := startFenceProcess(t, path)
		epoch := victim.start(fenceStart)
		id := fenceID(epoch, 1)
		if reply := victim.call("hold admit before-commit"); reply != "holding" {
			t.Fatal(reply)
		}
		if reply := victim.call("admit %s job-lost %d", id, fenceStart.Unix()); reply != "held" {
			t.Fatal(reply)
		}
		// The victim holds the store's write lock with its insert unfinished.
		if err := victim.Kill(); err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		own := startEpoch(t, survivor, fenceStart)
		if waited := time.Since(began); waited > 3*time.Second {
			t.Fatalf("the next transaction waited %s for a dead process", waited)
		}
		if _, found := storedRequest(t, survivor, id); found {
			t.Fatal("an uncommitted admission survived its process")
		}
		if row, found := storedEpoch(t, survivor, epoch); !found || row.sealed.Valid || row.rows != 0 {
			t.Fatalf("the epoch of a killed process: %+v %v", row, found)
		}
		if result := closeRequest(t, survivor, own, id); result.Outcome != CloseUnverifiable {
			t.Fatalf("an absent ID of a killed process: %+v", result)
		}
	})
}

func TestTheHelperProcessReportsWhatItCannotDo(t *testing.T) {
	path := fencePath(t)
	helper := startFenceProcess(t, path)
	for command, want := range map[string]string{
		"":             "error empty command",
		"dance":        "error unknown command dance",
		"seal 1":       "sealed false",
		"admit x j 1":  "admit mismatch",
		"close zz 1":   "close unverifiable",
		"stream 2 1":   "error ID 0: admit mismatch",
		"list":         "libraries ",
		"remember x":   "error library state requires an absolute path",
		"hold close x": "holding",
	} {
		if reply := helper.call("%s", command); reply != want {
			t.Errorf("%q answered %q, want %q", command, reply, want)
		}
	}
	if err := helper.Stop(); err != nil {
		t.Fatalf("the helper process did not finish cleanly: %v", err)
	}

	// A held helper whose test goes away fails its call instead of hanging.
	held := startFenceProcess(t, path)
	epoch := held.start(fenceStart)
	if reply := held.call("hold close read"); reply != "holding" {
		t.Fatal(reply)
	}
	if reply := held.call("close %s %d", fenceID(epoch, 1), fenceStart.Unix()); reply != "held" {
		t.Fatal(reply)
	}
	if err := held.Stop(); err != nil {
		t.Fatalf("a held helper process did not finish cleanly: %v", err)
	}

	unusable := startFenceProcess(t, t.TempDir())
	if reply, err := unusable.Receive(testprocess.ReplyTimeout); err != nil || !strings.HasPrefix(reply, "error ") {
		t.Fatalf("a helper without a usable store: %q %v", reply, err)
	}

	// A stream reports an admission that failed for another reason than a
	// busy store, and a seal that changed nothing.
	sealed := startFenceProcess(t, path)
	sealed.start(fenceStart)
	if reply := sealed.call("seal %d", fenceStart.Unix()); reply != "sealed true" {
		t.Fatal(reply)
	}
	if reply := sealed.call("stream 0 1"); reply != "error the epoch was already sealed or is gone" {
		t.Fatalf("a stream under a sealed epoch: %q", reply)
	}
	if reply := sealed.call("stream 2 1"); reply != "error ID 0: admit sealed" {
		t.Fatalf("a stream under a sealed epoch: %q", reply)
	}
}
