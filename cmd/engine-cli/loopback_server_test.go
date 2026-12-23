package main

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type pipeListener struct {
	connections chan net.Conn
	closed      chan struct{}
}

func (l pipeListener) Accept() (net.Conn, error) {
	select {
	case connection := <-l.connections:
		return connection, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l pipeListener) Close() error { close(l.closed); return nil }
func (l pipeListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}
}

func TestLoopbackServerWaitsForBrowserPrompt(t *testing.T) {
	for name, test := range map[string]struct {
		prompt, body time.Duration
		answered     bool
		read         error
	}{
		"slow answer":  {prompt: 4 * time.Minute, answered: true},
		"stalled body": {prompt: time.Minute, body: 20 * time.Second, answered: true, read: os.ErrDeadlineExceeded},
		"no answer":    {prompt: 6 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				defer time.Sleep(time.Second) // The server lingers briefly on closed connections.
				read := make(chan error, 1)
				server := loopbackServer(limitBodyTime(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, err := io.ReadAll(r.Body)
					read <- err
					w.WriteHeader(http.StatusNoContent)
				})))
				listener := pipeListener{make(chan net.Conn), make(chan struct{})}
				go func() { _ = server.Serve(listener) }()
				defer server.Close()
				browser, companion := net.Pipe()
				defer browser.Close()
				listener.connections <- companion
				time.Sleep(test.prompt)
				_, err := io.WriteString(browser, "POST / HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Length: 2\r\n\r\n")
				if (err == nil) != test.answered {
					t.Fatalf("request after %v returned %v", test.prompt, err)
				}
				if !test.answered {
					return
				}
				time.Sleep(test.body)
				if test.read == nil {
					if _, err := io.WriteString(browser, "{}"); err != nil {
						t.Fatal(err)
					}
				}
				response, err := http.ReadResponse(bufio.NewReader(browser), nil)
				if err != nil {
					t.Fatal(err)
				}
				defer response.Body.Close()
				if err := <-read; !errors.Is(err, test.read) || response.StatusCode != http.StatusNoContent {
					t.Fatalf("body read %v, status %d", err, response.StatusCode)
				}
			})
		})
	}
}

func TestLimitBodyTimeRefusesUnboundedBody(t *testing.T) {
	recorder := httptest.NewRecorder()
	limitBodyTime(http.NotFoundHandler()).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}")))
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", recorder.Code)
	}
}
