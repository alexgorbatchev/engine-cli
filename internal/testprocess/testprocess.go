// Package testprocess runs a second real OS process for a test and talks to it
// in lines: one line to its standard input, one line back from its standard
// output. Tests use it where goroutines cannot stand in for processes, such as
// file locks held across processes or a process that is killed mid-write.
//
// Every wait is bounded. A helper that stops reading, stops answering or
// ignores the end of its input fails the call that waited for it and is
// killed, instead of holding the test until the package's watchdog.
package testprocess

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"
)

// ReplyTimeout bounds Send and Call, the write included. It is generous
// because a helper may wait for a lock that another process holds.
const ReplyTimeout = 30 * time.Second

// StopTimeout is how long Stop waits for a helper to finish by itself, and
// how long Kill waits for a killed helper's output to end.
const StopTimeout = 10 * time.Second

// Lifetimes of a helper started with Command. A test without a deadline
// gives its helper defaultLifetime; one with a deadline gives it that long
// and lifetimeSlack more.
const (
	defaultLifetime = 15 * time.Minute
	lifetimeSlack   = 30 * time.Second
)

// ErrNoReply reports that the process sent no line within the wait.
var ErrNoReply = errors.New("the helper process sent no reply in time")

// ErrStalled reports that the process did not take a line, or did not finish,
// within the wait.
var ErrStalled = errors.New("the helper process stalled")

// Process is a started helper process.
type Process struct {
	command *exec.Cmd
	input   io.WriteCloser
	output  io.Closer
	replies chan string
	exited  chan struct{}
	waitErr error
	closing sync.Once
	patient time.Duration
}

// Command returns a command that runs one test function of the running test
// binary as a helper process, selected by the -test.run pattern run.
//
// The helper gets its own time limit, because Go's test watchdog ends a test
// binary without running its cleanups: a helper that outlived such a parent
// would otherwise run for ever. The limit is what is left of the test's
// deadline and a little more.
func Command(t interface{ Deadline() (time.Time, bool) }, run string) *exec.Cmd {
	lifetime := defaultLifetime
	if deadline, ok := t.Deadline(); ok {
		lifetime = max(time.Until(deadline), 0) + lifetimeSlack
	}
	return CommandWithin(lifetime, run)
}

// CommandWithin is Command with the helper's time limit given.
func CommandWithin(lifetime time.Duration, run string) *exec.Cmd {
	return exec.Command(os.Args[0], "-test.run="+run, "-test.timeout="+lifetime.String())
}

// Start runs command with piped standard input and output. Its standard error
// passes through unless the command sets one. The process is killed and
// joined when the test ends, whatever state it is in.
func Start(t testing.TB, command *exec.Cmd) *Process {
	t.Helper()
	// Refused before anything is allocated, so a refusal leaves no pipe open.
	if command.Stdin != nil || command.Stdout != nil || command.Process != nil {
		t.Fatalf("helper process: the command must not have started and must leave its standard input and output unset")
		return nil
	}
	input, err := command.StdinPipe()
	if err != nil {
		t.Fatalf("helper process input: %v", err)
		return nil
	}
	output, err := command.StdoutPipe()
	if err != nil {
		_ = input.Close()
		t.Fatalf("helper process output: %v", err)
		return nil
	}
	if command.Stderr == nil {
		command.Stderr = os.Stderr
	}
	// A descendant may inherit a captured stderr even after stdout closed.
	if command.WaitDelay <= 0 || command.WaitDelay > StopTimeout {
		command.WaitDelay = StopTimeout
	}
	// A failed start closes both pipes itself.
	if err = command.Start(); err != nil {
		t.Fatalf("starting helper process: %v", err)
		return nil
	}
	p := &Process{command: command, input: input, output: output, replies: make(chan string, 64), exited: make(chan struct{}), patient: StopTimeout}
	go func() {
		defer close(p.exited)
		lines := bufio.NewScanner(output)
		for lines.Scan() {
			p.replies <- lines.Text()
		}
		// Wait is called only after the output is drained, as os/exec requires.
		p.waitErr = command.Wait()
		close(p.replies)
	}()
	t.Cleanup(func() { _ = p.Kill() })
	return p
}

// Send writes one line to the process without waiting for a reply. A process
// that does not take the line within ReplyTimeout is reported as stalled.
func (p *Process) Send(line string) error { return p.send(line, ReplyTimeout) }

func (p *Process) send(line string, wait time.Duration) error {
	written := make(chan error, 1)
	// The write blocks while the process is not reading and the pipe is full.
	// Kill ends it: a killed process's pipe refuses the write.
	go func() {
		_, err := io.WriteString(p.input, line+"\n")
		written <- err
	}()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case err := <-written:
		return err
	case <-timer.C:
		return fmt.Errorf("%w: it did not read %q", ErrStalled, line)
	}
}

// Receive waits for the next line the process writes. A process that exits
// first is reported with its exit error.
func (p *Process) Receive(wait time.Duration) (string, error) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case line, open := <-p.replies:
		if !open {
			return "", fmt.Errorf("the helper process exited: %w", errors.Join(io.EOF, p.waitErr))
		}
		return line, nil
	case <-timer.C:
		return "", ErrNoReply
	}
}

// Call sends one line and returns the next line the process writes. The
// write and the reply share one ReplyTimeout.
func (p *Process) Call(line string) (string, error) {
	began := time.Now()
	if err := p.send(line, ReplyTimeout); err != nil {
		return "", err
	}
	return p.Receive(ReplyTimeout - time.Since(began))
}

// Kill ends the process at once, as a crash would (SIGKILL where the platform
// has signals), and waits until it is gone. Killing a process that already
// exited does nothing.
func (p *Process) Kill() error {
	var err error
	select {
	case <-p.exited:
	default:
		if killErr := p.command.Process.Kill(); killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
			err = killErr
		}
	}
	p.closing.Do(func() { _ = p.input.Close() }) // The process is gone or going; its input has no reader.
	if !p.join(p.patient) {
		// Something the process started still holds its output open. Stop
		// reading it; the process itself is dead and can be reaped.
		_ = p.output.Close()
		if !p.join(p.patient) {
			return errors.Join(err, fmt.Errorf("%w: it did not exit after being killed", ErrStalled))
		}
	}
	return err
}

// join waits up to wait for the process to be gone and reports whether it is.
// Lines nobody received are dropped so a full reply queue cannot keep the
// reader from reaching the exit.
func (p *Process) join(wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		select {
		case <-p.replies:
		case <-p.exited:
			return true
		case <-timer.C:
			return false
		}
	}
}

// Stop closes the process's input, which a helper takes as its request to
// finish, and waits for it to exit. It returns the process's exit error. A
// helper still running after StopTimeout is killed and reported as stalled.
// Lines that were not received are dropped.
func (p *Process) Stop() error {
	var err error
	p.closing.Do(func() { err = p.input.Close() })
	if !p.join(p.patient) {
		return errors.Join(fmt.Errorf("%w: it did not finish when its input ended", ErrStalled), err, p.Kill())
	}
	return errors.Join(err, p.waitErr)
}
