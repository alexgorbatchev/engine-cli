package state

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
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

// TestRequestFenceProcess is the body of the helper process; it does nothing
// in an ordinary test run. It answers every command line with one line.
func TestRequestFenceProcess(t *testing.T) {
	path := os.Getenv(fenceHelperStore)
	if path == "" {
		return
	}
	store, err := Open(path)
	if err != nil {
		fmt.Println("error", err)
		os.Exit(1)
	}
	helper := &fenceHelper{store: store, input: bufio.NewScanner(os.Stdin)}
	for helper.input.Scan() {
		fmt.Println(helper.run(strings.Fields(helper.input.Text())))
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
	case "stream":
		// Admit every second ID of the epoch, then seal it.
		at := time.Unix(number(2), 0)
		var granted []string
		for n := 0; n < int(number(1)); n += 2 {
			if h.admit(ctx, fenceID(h.epoch, n), "job", at) == "admit granted" {
				granted = append(granted, strconv.Itoa(n))
			}
		}
		if sealed, err := h.store.SealEpoch(ctx, h.epoch, at); err != nil || !sealed {
			return fmt.Sprint("error seal ", sealed, err)
		}
		return "granted " + strings.Join(granted, ",")
	}
	return "error unknown command " + words[0]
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

func startFenceProcess(t *testing.T, path string) *fenceProcess {
	t.Helper()
	command := exec.Command(os.Args[0], "-test.run=^TestRequestFenceProcess$")
	command.Env = append(os.Environ(), fenceHelperStore+"="+path)
	return &fenceProcess{Process: testprocess.Start(t, command), t: t}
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

	held, release := make(chan struct{}), make(chan struct{})
	closer.InjectRequestFault(func(point RequestFault) error {
		if point == (RequestFault{Step: StepClose, Phase: FaultRead}) {
			close(held)
			<-release
		}
		return nil
	})
	closed := make(chan CloseResult, 1)
	failed := make(chan error, 1)
	go func() {
		result, err := closer.CloseRequest(context.Background(), RequestEpoch{}, id, fenceStart)
		if err != nil {
			failed <- err
			return
		}
		closed <- result
	}()
	<-held

	// The close has read "no row" and not yet the epoch. An admission of the
	// same ID in the other process must wait for it.
	if err := owner.Send(fmt.Sprintf("admit %s job %d", id, fenceStart.Unix())); err != nil {
		t.Fatal(err)
	}
	if reply, err := owner.Receive(700 * time.Millisecond); !errors.Is(err, testprocess.ErrNoReply) {
		t.Fatalf("the admission finished inside the close: %q %v", reply, err)
	}
	close(release)
	select {
	case err := <-failed:
		t.Fatal(err)
	case result := <-closed:
		if result.Outcome != CloseUnverifiable {
			t.Fatalf("a close of another process's unsealed epoch: %+v", result)
		}
	}
	if reply, err := owner.Receive(testprocess.ReplyTimeout); err != nil || reply != "admit granted" {
		t.Fatalf("the admission after the close: %q %v", reply, err)
	}
	closer.InjectRequestFault(nil)
	if result := closeRequest(t, closer, RequestEpoch{}, id); result.Outcome != CloseExists || result.Existing.State != RequestAdmitted {
		t.Fatalf("the admitted ID seen from the other process: %+v", result)
	}
}

func TestNoIDIsAdmittedInOneProcessAndClosedBySealInAnother(t *testing.T) {
	path := fencePath(t)
	closer := openFence(t, path)
	owner := startFenceProcess(t, path)
	epoch := owner.start(fenceStart)
	const ids = 120
	if err := owner.Send(fmt.Sprintf("stream %d %d", ids, fenceStart.Unix())); err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	go func() {
		reply, err := owner.Receive(testprocess.ReplyTimeout)
		if err != nil {
			reply = "error " + err.Error()
		}
		done <- reply
	}()

	closedBySeal := make([]bool, ids)
	var reply string
	for reply == "" {
		for n := range ids {
			// The other process admits without a pause, so a close here can wait
			// out its whole busy timeout. That close observed nothing.
			result, err := closer.CloseRequest(context.Background(), RequestEpoch{}, fenceID(epoch, n), fenceStart)
			if err != nil && !busyStore(err) {
				t.Fatal(err)
			}
			if result.Outcome == CloseSealed {
				closedBySeal[n] = true
			}
		}
		select {
		case reply = <-done:
		default:
		}
	}
	granted, ok := strings.CutPrefix(reply, "granted ")
	if !ok {
		t.Fatalf("helper process stream: %q", reply)
	}
	admitted := map[int]bool{}
	for _, text := range strings.Split(granted, ",") {
		n, err := strconv.Atoi(text)
		if err != nil {
			t.Fatalf("helper process stream: %q", reply)
		}
		admitted[n] = true
	}
	if len(admitted) != ids/2 {
		t.Fatalf("%d of %d admissions were granted", len(admitted), ids/2)
	}
	for n := range ids {
		result := closeRequest(t, closer, RequestEpoch{}, fenceID(epoch, n))
		switch {
		case admitted[n] && closedBySeal[n]:
			t.Fatalf("ID %d was admitted and also answered closed", n)
		case admitted[n] && (result.Outcome != CloseExists || result.Existing.State != RequestAdmitted):
			t.Fatalf("admitted ID %d after the seal: %+v", n, result)
		case !admitted[n] && result.Outcome != CloseSealed:
			t.Fatalf("absent ID %d after the seal: %+v", n, result)
		}
	}
	if rows, counted := countRequests(t, closer); rows != ids/2 || counted != ids/2 {
		t.Fatalf("%d rows and %d counted: a close under the seal wrote", rows, counted)
	}
	if reply := owner.call("admit %s job %d", fenceID(epoch, 1), fenceStart.Unix()); reply != "admit sealed" {
		t.Fatalf("an admission after the seal: %q", reply)
	}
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
		"stream 2 1":   "error seal false <nil>",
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

	broken := exec.Command(os.Args[0], "-test.run=^TestRequestFenceProcess$")
	broken.Env = append(os.Environ(), fenceHelperStore+"="+t.TempDir())
	unusable := testprocess.Start(t, broken)
	if reply, err := unusable.Receive(testprocess.ReplyTimeout); err != nil || !strings.HasPrefix(reply, "error ") {
		t.Fatalf("a helper without a usable store: %q %v", reply, err)
	}
}
