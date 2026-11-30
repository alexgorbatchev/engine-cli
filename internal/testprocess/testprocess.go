// Package testprocess runs a second real OS process for a test and talks to it
// in lines: one line to its standard input, one line back from its standard
// output. Tests use it where goroutines cannot stand in for processes, such as
// file locks held across processes or a process that is killed mid-write.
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

// ReplyTimeout bounds Call. It is generous because a helper may wait for a
// lock that another process holds.
const ReplyTimeout = 30 * time.Second

// ErrNoReply reports that the process sent no line within the wait.
var ErrNoReply = errors.New("the helper process sent no reply in time")

// Process is a started helper process.
type Process struct {
	command *exec.Cmd
	input   io.WriteCloser
	replies chan string
	exited  chan struct{}
	waitErr error
	closing sync.Once
}

// Start runs command with piped standard input and output, and passes its
// standard error through. The process is killed and joined when the test
// ends, whatever state it is in.
func Start(t testing.TB, command *exec.Cmd) *Process {
	t.Helper()
	input, err := command.StdinPipe()
	if err != nil {
		t.Fatalf("helper process input: %v", err)
	}
	output, err := command.StdoutPipe()
	if err != nil {
		t.Fatalf("helper process output: %v", err)
	}
	command.Stderr = os.Stderr
	if err = command.Start(); err != nil {
		t.Fatalf("starting helper process: %v", err)
	}
	p := &Process{command: command, input: input, replies: make(chan string, 64), exited: make(chan struct{})}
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

// Send writes one line to the process without waiting for a reply.
func (p *Process) Send(line string) error {
	_, err := io.WriteString(p.input, line+"\n")
	return err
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

// Call sends one line and returns the next line the process writes.
func (p *Process) Call(line string) (string, error) {
	if err := p.Send(line); err != nil {
		return "", err
	}
	return p.Receive(ReplyTimeout)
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
	p.join()
	return err
}

// join waits for the process to be gone. Lines nobody received are dropped so
// a full reply queue cannot keep the reader from reaching the exit.
func (p *Process) join() {
	for {
		select {
		case <-p.replies:
		case <-p.exited:
			return
		}
	}
}

// Stop closes the process's input, which a helper takes as its request to
// finish, and waits for it to exit. It returns the process's exit error. Lines
// that were not received are dropped.
func (p *Process) Stop() error {
	var err error
	p.closing.Do(func() { err = p.input.Close() })
	p.join()
	return errors.Join(err, p.waitErr)
}
