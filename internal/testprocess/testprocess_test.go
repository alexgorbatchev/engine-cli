package testprocess

import (
	"bufio"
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
		default:
			fmt.Println("echo " + line)
		}
	}
	os.Exit(0) // Leave without the test binary's own summary lines.
}

func startHelper(t *testing.T) *Process {
	t.Helper()
	command := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
	command.Env = append(os.Environ(), helperMode+"=1")
	return Start(t, command)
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
	result = runFailing(t, func(t testing.TB) {
		command := exec.Command(os.Args[0])
		command.Stdin = strings.NewReader("")
		Start(t, command)
	})
	if !strings.Contains(result, "helper process input") {
		t.Fatalf("a command with its own input was reported as %q", result)
	}
	result = runFailing(t, func(t testing.TB) {
		command := exec.Command(os.Args[0])
		command.Stdout = io.Discard
		Start(t, command)
	})
	if !strings.Contains(result, "helper process output") {
		t.Fatalf("a command with its own output was reported as %q", result)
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
