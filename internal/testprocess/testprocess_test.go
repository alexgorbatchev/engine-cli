package testprocess

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const helperMode = "ENGINE_TESTPROCESS_HELPER"

// TestHelperProcess is the body of the helper process; it does nothing in an
// ordinary test run.
func TestHelperProcess(t *testing.T) {
	if os.Getenv(helperMode) == "" {
		return
	}
	lines := bufio.NewScanner(os.Stdin)
	for lines.Scan() {
		switch line := lines.Text(); line {
		case "silent":
		case "flood":
			for i := range 500 {
				fmt.Println("line", i)
			}
		case "fail":
			os.Exit(3)
		case "deaf":
			// Stop reading and never finish: only a kill or the time limit
			// of this process ends it.
			fmt.Println("deaf")
			select {}
		case "heir", "stderr-heir":
			// Leave a process behind that keeps this one's output open.
			heir := CommandWithin(5*time.Second, "^TestHelperProcess$")
			heir.Env = append(os.Environ(), helperMode+"=lingering")
			heir.Stdin = os.Stdin
			if line == "stderr-heir" {
				heir.Stderr = os.Stderr
			} else {
				heir.Stdout = os.Stdout
			}
			if err := heir.Start(); err != nil {
				fmt.Println("error", err)
				continue
			}
			fmt.Println("heir", heir.Process.Pid)
		default:
			fmt.Println("echo " + line)
		}
	}
	if os.Getenv(helperMode) == "lingering" {
		select {} // The end of the input does not end this helper.
	}
	os.Exit(0) // Leave without the test binary's own summary lines.
}

func startHelper(t *testing.T) *Process {
	t.Helper()
	return startHelperAs(t, "1", Command(t, "^TestHelperProcess$"))
}

func startHelperAs(t *testing.T, mode string, command *exec.Cmd) *Process {
	t.Helper()
	command.Env = append(os.Environ(), helperMode+"="+mode)
	return Start(t, command)
}

// gone reports whether the process has been reaped.
func gone(p *Process) bool {
	return errors.Is(p.command.Process.Signal(os.Interrupt), os.ErrProcessDone)
}

func TestCallExchangesOneLineEachWay(t *testing.T) {
	p := startHelper(t)
	for _, word := range []string{"first", "second"} {
		reply, err := p.Call(word)
		if err != nil || reply != "echo "+word {
			t.Fatalf("Call(%q) = %q, %v", word, reply, err)
		}
	}
	if err := p.Stop(); err != nil {
		t.Fatalf("a helper that finished normally reported %v", err)
	}
	if _, err := p.Receive(time.Second); !errors.Is(err, io.EOF) {
		t.Fatalf("receiving from an exited helper: %v", err)
	}
	if err := p.Kill(); err != nil {
		t.Fatalf("killing an exited helper: %v", err)
	}
}

func TestReceiveGivesUpWithoutEndingTheProcess(t *testing.T) {
	p := startHelper(t)
	if err := p.Send("silent"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Receive(50 * time.Millisecond); !errors.Is(err, ErrNoReply) {
		t.Fatalf("a silent helper: %v", err)
	}
	if reply, err := p.Call("still here"); err != nil || reply != "echo still here" {
		t.Fatalf("after a missed reply: %q, %v", reply, err)
	}
}

func TestKillEndsAProcessThatWouldNotExit(t *testing.T) {
	p := startHelper(t)
	if reply, err := p.Call("ready"); err != nil || reply != "echo ready" {
		t.Fatalf("%q, %v", reply, err)
	}
	if err := p.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := p.command.Process.Signal(os.Interrupt); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("the killed helper is still a process: %v", err)
	}
	if _, err := p.Call("anyone"); err == nil {
		t.Fatal("a killed helper answered")
	}
	if err := p.Stop(); err == nil {
		t.Fatal("a killed helper reported a normal exit")
	}
}

func TestStopReportsTheExitErrorAndDropsUnreadLines(t *testing.T) {
	p := startHelper(t)
	if err := p.Send("flood"); err != nil {
		t.Fatal(err)
	}
	if reply, err := p.Receive(ReplyTimeout); err != nil || reply != "line 0" {
		t.Fatalf("%q, %v", reply, err)
	}
	if err := p.Stop(); err != nil {
		t.Fatalf("stopping with unread output: %v", err)
	}
	failing := startHelper(t)
	if err := failing.Send("fail"); err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	if err := failing.Stop(); !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Fatalf("a failing helper's exit: %v", err)
	}
}

func TestStartRefusesACommandThatCannotRun(t *testing.T) {
	result := runFailing(t, func(t testing.TB) {
		Start(t, exec.Command(strings.Repeat("missing", 3)))
	})
	if !strings.Contains(result, "starting helper process") {
		t.Fatalf("a missing executable was reported as %q", result)
	}
	// A command the harness cannot pipe is refused before a pipe is made for
	// it: nothing was opened that the refusal would have to close.
	withInput := exec.Command(os.Args[0])
	withInput.Stdin = strings.NewReader("")
	withOutput := exec.Command(os.Args[0])
	withOutput.Stdout = io.Discard
	for name, command := range map[string]*exec.Cmd{"its own input": withInput, "its own output": withOutput} {
		result = runFailing(t, func(t testing.TB) { Start(t, command) })
		if !strings.Contains(result, "must leave its standard input and output unset") {
			t.Fatalf("a command with %s was reported as %q", name, result)
		}
	}
	if withOutput.Stdin != nil || withInput.Stdout != nil {
		t.Fatalf("a refused command was given a pipe: input %v, output %v", withOutput.Stdin, withInput.Stdout)
	}
	started := startHelper(t)
	result = runFailing(t, func(t testing.TB) { Start(t, started.command) })
	if !strings.Contains(result, "must not have started") {
		t.Fatalf("a started command was reported as %q", result)
	}
}

func TestStopKillsAHelperThatIgnoresTheEndOfItsInput(t *testing.T) {
	p := startHelperAs(t, "lingering", Command(t, "^TestHelperProcess$"))
	if reply, err := p.Call("ready"); err != nil || reply != "echo ready" {
		t.Fatalf("%q, %v", reply, err)
	}
	p.patient = 300 * time.Millisecond
	began := time.Now()
	if err := p.Stop(); !errors.Is(err, ErrStalled) {
		t.Fatalf("stopping a helper that ignores the end of its input: %v", err)
	}
	if waited := time.Since(began); waited > 5*time.Second {
		t.Fatalf("Stop waited %s for a helper that never finishes", waited)
	}
	if !gone(p) {
		t.Fatal("the helper outlived Stop")
	}
}

func TestSendGivesUpOnAHelperThatStoppedReading(t *testing.T) {
	p := startHelper(t)
	if reply, err := p.Call("deaf"); err != nil || reply != "deaf" {
		t.Fatalf("%q, %v", reply, err)
	}
	// More than a pipe holds, so the write cannot finish.
	line := strings.Repeat("x", 4<<20)
	if err := p.send(line, 200*time.Millisecond); !errors.Is(err, ErrStalled) {
		t.Fatalf("sending to a helper that stopped reading: %v", err)
	}
	if err := p.Kill(); err != nil {
		t.Fatal(err)
	}
	if !gone(p) {
		t.Fatal("the helper outlived Kill")
	}
}

func TestAHelperEndsByItselfWhenItsTimeIsUp(t *testing.T) {
	// The parent's watchdog would end the parent without killing this helper.
	// Nothing here stops it either: its own limit does.
	command := CommandWithin(time.Second, "^TestHelperProcess$")
	var stderr bytes.Buffer
	command.Stderr = &stderr
	p := startHelperAs(t, "lingering", command)
	if reply, err := p.Call("deaf"); err != nil || reply != "deaf" {
		t.Fatalf("%q, %v", reply, err)
	}
	// The coverage runtime can print a report on stdout before the watchdog panics.
	if !p.join(ReplyTimeout) {
		t.Fatal("the helper outlived its time limit")
	}
	var exit *exec.ExitError
	if !errors.As(p.waitErr, &exit) || !strings.Contains(stderr.String(), "test timed out after 1s") {
		t.Fatalf("a helper past its time limit: %v\n%s", p.waitErr, stderr.String())
	}

	limited := Command(t, "^TestHelperProcess$")
	deadline, ok := t.Deadline()
	want := "-test.timeout=" + defaultLifetime.String()
	if ok {
		want = "-test.timeout="
	}
	if last := limited.Args[len(limited.Args)-1]; !strings.HasPrefix(last, want) {
		t.Fatalf("a helper of a test ending at %v (%v) was started with %q", deadline, ok, limited.Args)
	}
	if got := Command(noDeadline{}, "x").Args; got[len(got)-1] != "-test.timeout="+defaultLifetime.String() {
		t.Fatalf("a helper of a test without a deadline: %q", got)
	}
	if got := Command(pastDeadline{}, "x").Args; got[len(got)-1] != "-test.timeout="+lifetimeSlack.String() {
		t.Fatalf("a helper of a test past its deadline: %q", got)
	}
}

type noDeadline struct{}

func (noDeadline) Deadline() (time.Time, bool) { return time.Time{}, false }

type pastDeadline struct{}

func (pastDeadline) Deadline() (time.Time, bool) { return time.Now().Add(-time.Hour), true }

func TestKillDoesNotWaitForWhatTheHelperLeftBehind(t *testing.T) {
	p := startHelper(t)
	reply, err := p.Call("heir")
	if err != nil || !strings.HasPrefix(reply, "heir ") {
		t.Fatalf("%q, %v", reply, err)
	}
	p.patient = 300 * time.Millisecond
	began := time.Now()
	if err = p.Kill(); err != nil {
		t.Fatal(err)
	}
	// The heir holds the output open until its own time limit, five seconds.
	if waited := time.Since(began); waited > 3*time.Second {
		t.Fatalf("Kill waited %s for a process the helper left behind", waited)
	}
	if !gone(p) {
		t.Fatal("the helper outlived Kill")
	}
}

func TestKillDoesNotWaitForInheritedCapturedStderr(t *testing.T) {
	command := Command(t, "^TestHelperProcess$")
	command.Stderr = io.Discard
	command.WaitDelay = 200 * time.Millisecond
	p := startHelperAs(t, "1", command)
	reply, err := p.Call("stderr-heir")
	if err != nil || !strings.HasPrefix(reply, "heir ") {
		t.Fatalf("%q, %v", reply, err)
	}
	p.patient = 300 * time.Millisecond
	began := time.Now()
	if err = p.Kill(); err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(began); waited > time.Second {
		t.Fatalf("Kill waited %s for captured stderr", waited)
	}
	if !gone(p) {
		t.Fatal("the helper outlived Kill")
	}
}

// fatalRecorder stands in for a test so a fatal report can be observed.
type fatalRecorder struct {
	testing.TB
	message string
}

func (r *fatalRecorder) Helper() {}

func (r *fatalRecorder) Fatalf(format string, arguments ...any) {
	r.message = fmt.Sprintf(format, arguments...)
	panic(r)
}

func runFailing(t *testing.T, body func(testing.TB)) (message string) {
	t.Helper()
	recorder := &fatalRecorder{TB: t}
	defer func() {
		if recovered := recover(); recovered != nil && recovered != any(recorder) {
			panic(recovered)
		}
		message = recorder.message
	}()
	body(recorder)
	return ""
}
