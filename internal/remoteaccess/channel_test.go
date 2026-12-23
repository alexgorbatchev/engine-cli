package remoteaccess

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const patience = 5 * time.Second

// relay is the service's end of one laptop connection.
type relay struct {
	t    *testing.T
	conn *websocket.Conn
}

func (s *service) laptop() relay {
	s.t.Helper()
	select {
	case conn := <-s.laptops:
		conn.SetReadLimit(maxMessage)
		s.t.Cleanup(func() { _ = conn.CloseNow() })
		return relay{s.t, conn}
	case <-time.After(patience):
		s.t.Fatal("the laptop did not connect")
		return relay{}
	}
}

func (r relay) send(kind byte, number uint32, payload []byte) {
	r.t.Helper()
	frame := append(binary.BigEndian.AppendUint32([]byte{kind}, number), payload...)
	if err := r.conn.Write(context.Background(), websocket.MessageBinary, frame); err != nil {
		r.t.Fatal(err)
	}
}

func (r relay) request(number uint32, change func(*channelRequest)) {
	r.t.Helper()
	request := channelRequest{Method: http.MethodGet, Path: "/v1/tracks", Library: "abc", Session: "browser-1", Headers: map[string]string{}}
	if change != nil {
		change(&request)
	}
	payload, err := json.Marshal(request)
	if err != nil {
		r.t.Fatal(err)
	}
	r.send(frameRequest, number, payload)
}

func (r relay) credit(number, count uint32) {
	r.t.Helper()
	r.send(frameCredit, number, binary.BigEndian.AppendUint32(nil, count))
}

func (r relay) read() (kind byte, number uint32, payload []byte, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	_, frame, err := r.conn.Read(ctx)
	if err != nil {
		return 0, 0, nil, err
	}
	return frame[0], binary.BigEndian.Uint32(frame[1:]), frame[frameHeader:], nil
}

func (r relay) frame(want byte, number uint32) []byte {
	r.t.Helper()
	kind, stream, payload, err := r.read()
	if err != nil || kind != want || stream != number {
		r.t.Fatalf("got frame %d for stream %d (%.80s), %v; want %d for %d", kind, stream, payload, err, want, number)
	}
	return payload
}

func (r relay) response(number uint32) (status int, headers map[string]string) {
	r.t.Helper()
	var response struct {
		Status  int
		Headers map[string]string
	}
	if err := json.Unmarshal(r.frame(frameResponse, number), &response); err != nil {
		r.t.Fatal(err)
	}
	return response.Status, response.Headers
}

func (r relay) closed(code websocket.StatusCode) {
	r.t.Helper()
	for {
		if _, _, _, err := r.read(); err != nil {
			if websocket.CloseStatus(err) != code {
				r.t.Fatal("closed with", err)
			}
			return
		}
	}
}

// quick keeps the order of the contract's delays without their length.
var quick = timing{
	quiet: time.Minute, answer: time.Minute, asleep: time.Hour, firstRetry: time.Millisecond, lastRetry: 4 * time.Millisecond,
	steady: time.Minute, replaced: time.Hour,
}

// serving runs the connector until the test ends and checks that it stops.
func serving(t *testing.T, access *Access, handler Handler) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		access.Serve(ctx, handler)
	}()
	stop = func() {
		t.Helper()
		cancel()
		select {
		case <-done:
		case <-time.After(patience):
			t.Fatal("the connector did not stop")
		}
	}
	t.Cleanup(stop)
	return stop
}

func connected(t *testing.T, handler Handler) (*service, *Access, relay) {
	t.Helper()
	s := startService(t)
	access := enrolled(t, s, t.TempDir())
	access.timing = quick
	serving(t, access, handler)
	return s, access, s.laptop()
}

func TestARequestReachesTheHandlerWithItsApproval(t *testing.T) {
	_, _, service := connected(t, func(w http.ResponseWriter, r *http.Request, session string, library Library) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/operations/track.list" || r.URL.RawQuery != "a=%2F" ||
			r.Header.Get("Content-Type") != "application/json" || string(body) != `{"q":"é"}` || session != "browser-1" || library != shared[0] {
			t.Error("request changed on its way", r.Method, r.URL, r.Header, string(body), session, library)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Pcm-Channels", "2")
		w.WriteHeader(http.StatusAccepted)
		w.WriteHeader(http.StatusTeapot)
		_, _ = io.WriteString(w, `{"id":`)
		_, _ = io.WriteString(w, `"1"}`)
	})
	service.request(1, func(q *channelRequest) {
		q.Method, q.Path, q.Body = http.MethodPost, "/v1/operations/track.list?a=%2F", `{"q":"é"}`
		q.Headers["Content-Type"] = "application/json"
	})
	if status, headers := service.response(1); status != http.StatusAccepted || headers["X-Pcm-Channels"] != "2" {
		t.Fatal(status, headers)
	}
	if got := string(service.frame(frameData, 1)) + string(service.frame(frameData, 1)); got != `{"id":"1"}` {
		t.Fatal(got)
	}
	if len(service.frame(frameEnd, 1)) != 0 {
		t.Fatal("end carries a payload")
	}
}

func TestResponsesFollowHTTPRules(t *testing.T) {
	_, _, service := connected(t, func(w http.ResponseWriter, r *http.Request, _ string, _ Library) {
		switch r.URL.Path {
		case "/v1/text":
			w.WriteHeader(http.StatusEarlyHints)
			_, _ = io.WriteString(w, "plain")
		case "/v1/file":
			http.ServeContent(w, r, "song.mp3", time.Time{}, strings.NewReader("0123456789"))
		case "/v1/live":
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Error(err)
			}
		case "/v1/short":
			w.Header().Set("Content-Length", "10")
			_, _ = io.WriteString(w, "123")
		case "/v1/abort":
			panic(http.ErrAbortHandler)
		}
	})
	number := uint32(0)
	ask := func(method, path, byteRange string) uint32 {
		number++
		service.request(number, func(q *channelRequest) {
			q.Method, q.Path = method, path
			if byteRange != "" {
				q.Headers["Range"] = byteRange
			}
		})
		return number
	}
	n := ask(http.MethodGet, "/v1/text", "")
	if status, headers := service.response(n); status != http.StatusOK || !strings.HasPrefix(headers["Content-Type"], "text/plain") {
		t.Fatal(status, headers)
	}
	service.frame(frameData, n)
	service.frame(frameEnd, n)
	n = ask(http.MethodGet, "/v1/file", "bytes=2-5")
	if status, headers := service.response(n); status != http.StatusPartialContent || headers["Content-Range"] != "bytes 2-5/10" {
		t.Fatal(status, headers)
	}
	if got := string(service.frame(frameData, n)); got != "2345" {
		t.Fatal(got)
	}
	service.frame(frameEnd, n)
	for _, path := range []string{"/v1/file", "/v1/text"} {
		n = ask(http.MethodHead, path, "")
		service.response(n)
		service.frame(frameEnd, n)
	}
	for _, path := range []string{"/v1/live", "/v1/nothing"} {
		n = ask(http.MethodGet, path, "")
		if status, _ := service.response(n); status != http.StatusOK {
			t.Fatal(path, status)
		}
		service.frame(frameEnd, n)
	}
	// A file that shrank while it was read must not look complete.
	n = ask(http.MethodGet, "/v1/short", "")
	service.response(n)
	service.frame(frameData, n)
	if code := string(service.frame(frameCancel, n)); code != "request_failed" {
		t.Fatal(code)
	}
	n = ask(http.MethodGet, "/v1/abort", "")
	if code := string(service.frame(frameCancel, n)); code != "request_failed" {
		t.Fatal(code)
	}
}

func TestAHandlerThatPanicsEndsOnlyItsRequestAndHidesTheReason(t *testing.T) {
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = write
	_, _, service := connected(t, func(_ http.ResponseWriter, r *http.Request, _ string, _ Library) {
		if r.URL.Path == "/v1/tracks" {
			panic("private " + r.URL.RawQuery)
		}
	})
	service.request(1, func(q *channelRequest) { q.Path = "/v1/tracks?secret-title" })
	code := string(service.frame(frameCancel, 1))
	os.Stderr = stderr
	_ = write.Close()
	logged, _ := io.ReadAll(read)
	if code != "request_failed" || !bytes.Contains(logged, []byte("stopped unexpectedly")) || bytes.Contains(logged, []byte("secret-title")) {
		t.Fatal(code, string(logged))
	}
	service.request(2, func(q *channelRequest) { q.Path = "/v1/libraries" })
	service.response(2)
}

func TestALaptopSendsNoMoreThanTheBrowserHasRoomFor(t *testing.T) {
	const total = streamCredit + 100_000
	content := bytes.Repeat([]byte("engine"), total/6+1)[:total]
	_, _, service := connected(t, func(w http.ResponseWriter, r *http.Request, _ string, _ Library) {
		if r.URL.Path == "/v1/small" {
			_, _ = io.WriteString(w, "small")
			return
		}
		if n, err := w.Write(content); n != total || err != nil {
			t.Error(n, err)
		}
	})
	service.request(1, nil)
	service.response(1)
	var got []byte
	for len(got) < streamCredit {
		data := service.frame(frameData, 1)
		if len(data) > 64<<10 {
			t.Fatal("oversized frame", len(data))
		}
		got = append(got, data...)
	}
	if len(got) != streamCredit {
		t.Fatal("sent beyond the credit", len(got))
	}
	// The next frames belong to another request, so the first one is waiting and blocks nothing.
	service.request(2, func(q *channelRequest) { q.Path = "/v1/small" })
	service.response(2)
	service.frame(frameData, 2)
	service.frame(frameEnd, 2)
	service.credit(2, 10) // Late credit for a finished stream is not an error.
	service.credit(1, 10)
	if data := service.frame(frameData, 1); len(data) != 10 {
		t.Fatal("sent beyond the new credit", len(data))
	} else {
		got = append(got, data...)
	}
	service.credit(1, total)
	for len(got) < total {
		got = append(got, service.frame(frameData, 1)...)
	}
	service.frame(frameEnd, 1)
	if !bytes.Equal(got, content) {
		t.Fatal("content changed on its way")
	}
}

// waiting is a handler that starts a response and then waits for its context.
func waiting(ended chan<- error) Handler {
	return func(w http.ResponseWriter, r *http.Request, _ string, _ Library) {
		_, _ = io.WriteString(w, "started")
		<-r.Context().Done()
		_, err := io.WriteString(w, "late")
		ended <- err
	}
}

func ends(t *testing.T, ended <-chan error) {
	t.Helper()
	select {
	case err := <-ended:
		if err == nil {
			t.Fatal("a handler could still write after its request ended")
		}
	case <-time.After(patience):
		t.Fatal("a handler was left running")
	}
}

func TestACancelledRequestStopsWithoutAnswering(t *testing.T) {
	ended := make(chan error, 1)
	_, _, service := connected(t, waiting(ended))
	service.request(1, nil)
	service.response(1)
	service.frame(frameData, 1)
	service.send(frameCancel, 1, nil)
	ends(t, ended)
	service.send(frameCancel, 1, nil)
	service.request(2, nil)
	service.response(2)
}

func TestWithdrawingAnApprovalEndsOnlyWhatItCovered(t *testing.T) {
	ctx := context.Background()
	ended := make(chan error, 2)
	_, access, service := connected(t, waiting(ended))
	both := []Library{shared[0], {Key: "def", Name: "Second", AllowEdits: false}}
	if _, err := access.SetLibraries(ctx, both); err != nil {
		t.Fatal(err)
	}
	for number, key := range []string{"abc", "def"} {
		service.request(uint32(number+1), func(q *channelRequest) { q.Library = key })
		service.response(uint32(number + 1))
		service.frame(frameData, uint32(number+1))
	}
	if _, err := access.SetLibraries(ctx, []Library{{Key: "abc", Name: "Engine Library"}, both[1]}); err != nil {
		t.Fatal(err)
	}
	if code := string(service.frame(frameCancel, 1)); code != "library_read_only" {
		t.Fatal(code)
	}
	ends(t, ended)
	if _, err := access.SetLibraries(ctx, []Library{{Key: "abc", Name: "Engine Library"}}); err != nil {
		t.Fatal(err)
	}
	if code := string(service.frame(frameCancel, 2)); code != "library_not_shared" {
		t.Fatal(code)
	}
	ends(t, ended)
	// The service's own copy of the approval is never enough.
	service.request(3, func(q *channelRequest) { q.Library = "def" })
	if code := string(service.frame(frameCancel, 3)); code != "library_not_shared" {
		t.Fatal(code)
	}
}

func TestBreakingTheContractClosesTheChannel(t *testing.T) {
	request := func(change func(*channelRequest)) func(relay) {
		return func(r relay) { r.request(1, change) }
	}
	for name, violate := range map[string]func(relay){
		"text":            func(r relay) { _ = r.conn.Write(context.Background(), websocket.MessageText, []byte("hello there")) },
		"short frame":     func(r relay) { _ = r.conn.Write(context.Background(), websocket.MessageBinary, []byte{1, 0}) },
		"unknown type":    func(r relay) { r.request(1, nil); r.send(9, 1, nil) },
		"stream zero":     func(r relay) { r.send(frameCancel, 0, nil) },
		"unopened stream": func(r relay) { r.credit(1, 1) },
		"reused stream":   func(r relay) { r.request(1, nil); r.request(1, nil) },
		"cancel payload":  func(r relay) { r.request(1, nil); r.send(frameCancel, 1, []byte("x")) },
		"credit payload":  func(r relay) { r.request(1, nil); r.send(frameCredit, 1, []byte("x")) },
		"not JSON":        func(r relay) { r.send(frameRequest, 1, []byte("{")) },
		"method":          request(func(q *channelRequest) { q.Method = http.MethodPut }),
		"path":            request(func(q *channelRequest) { q.Path = "/v2/tracks" }),
		"absolute path":   request(func(q *channelRequest) { q.Path = "http://example.com/v1/tracks" }),
		"no session":      request(func(q *channelRequest) { q.Session = "" }),
		"no library":      request(func(q *channelRequest) { q.Library = "" }),
		"header":          request(func(q *channelRequest) { q.Headers["Cookie"] = "a=b" }),
		"body":            request(func(q *channelRequest) { q.Body = strings.Repeat("a", maxBody+1) }),
		"too many streams": func(r relay) {
			for number := range uint32(maxStreams + 1) {
				r.request(number+1, nil)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, _, service := connected(t, func(_ http.ResponseWriter, r *http.Request, _ string, _ Library) { <-r.Context().Done() })
			violate(service)
			service.closed(websocket.StatusProtocolError)
			// The laptop starts again with a fresh channel.
			s.laptop().request(1, nil)
		})
	}
}

func TestALostChannelReconnectsAndRepeatsNothing(t *testing.T) {
	var asked atomic.Int32
	ended := make(chan error, 1)
	wait := waiting(ended)
	s, _, service := connected(t, func(w http.ResponseWriter, r *http.Request, session string, library Library) {
		if asked.Add(1) == 1 {
			wait(w, r, session, library)
		}
	})
	service.request(1, nil)
	service.response(1)
	_ = service.conn.CloseNow()
	ends(t, ended)
	next := s.laptop()
	next.request(1, func(q *channelRequest) { q.Path = "/v1/jobs/1" })
	next.response(1)
	next.frame(frameEnd, 1)
	if asked.Load() != 2 {
		t.Fatal("the laptop repeated a request")
	}
}

func TestASilentServiceIsLostAndAQuietOneIsNot(t *testing.T) {
	s := startService(t)
	access := enrolled(t, s, t.TempDir())
	access.timing = quick
	access.timing.quiet, access.timing.answer = 20*time.Millisecond, 500*time.Millisecond
	serving(t, access, func(http.ResponseWriter, *http.Request, string, Library) {})
	quiet := s.laptop()
	// Reading answers pings, as any service that is awake does.
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	if _, _, err := quiet.conn.Read(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("a quiet connection was dropped", err)
	}
	_ = quiet.conn.CloseNow()
	s.laptop() // Nothing reads this one, so its pings stay unanswered.
	s.laptop()
}

func TestAWokenLaptopDropsWhatWaitedWhileItSlept(t *testing.T) {
	answered := make(chan string, 4)
	s := startService(t)
	access := enrolled(t, s, t.TempDir())
	access.timing = quick
	access.timing.asleep = 200 * time.Millisecond
	serving(t, access, func(_ http.ResponseWriter, r *http.Request, _ string, _ Library) { answered <- r.URL.Path })
	before := s.laptop()
	time.Sleep(2 * access.timing.asleep)
	before.request(1, func(q *channelRequest) { q.Path = "/v1/late" })
	s.laptop().request(1, func(q *channelRequest) { q.Path = "/v1/new" })
	select {
	case path := <-answered:
		if path != "/v1/new" {
			t.Fatal("answered a request from before the sleep")
		}
	case <-time.After(patience):
		t.Fatal("the new channel answers nothing")
	}
}

func TestRemovalElsewhereEndsAccessAndDeletesTheCredential(t *testing.T) {
	for name, remove := range map[string]func(*service, relay){
		"while connected": func(s *service, r relay) { s.removeAll(); _ = r.conn.Close(closeRevoked, "device_revoked") },
		"while asleep":    func(s *service, r relay) { s.removeAll(); _ = r.conn.CloseNow() },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			s := startService(t)
			access := enrolled(t, s, dir)
			access.timing = quick
			ended := make(chan error, 1)
			serving(t, access, waiting(ended))
			service := s.laptop()
			service.request(1, nil)
			service.response(1)
			remove(s, service)
			ends(t, ended)
			for deadline := time.Now().Add(patience); credential(t, dir) != ""; time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the credential outlived its removal")
				}
			}
			ctx := context.Background()
			if status, err := access.Status(ctx); err != nil || status.State != Removed {
				t.Fatal("the owner was not told", status, err)
			}
			if status, err := access.Status(ctx); err != nil || status.State != Off {
				t.Fatal(status, err)
			}
			// Enrolling again connects without a restart.
			s.account = nil
			if _, err := access.Enroll(ctx, "Studio"); err != nil {
				t.Fatal(err)
			}
			s.account = owner
			if _, err := access.Poll(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := access.Approve(ctx, owner.ID, shared); err != nil {
				t.Fatal(err)
			}
			s.laptop()
		})
	}
}

func TestTurningAccessOffHereDisconnectsAtOnce(t *testing.T) {
	ended := make(chan error, 1)
	s, access, service := connected(t, waiting(ended))
	service.request(1, nil)
	service.response(1)
	// The service hangs, so its answer cannot be what ends the request.
	s.mu.Lock()
	answer := sync.OnceFunc(s.mu.Unlock)
	defer answer()
	removed := make(chan error, 1)
	go func() {
		_, err := access.Remove(context.Background())
		removed <- err
	}()
	ends(t, ended)
	answer()
	if err := <-removed; err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.laptops:
		t.Fatal("a removed laptop connected again")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestAReplacedChannelLeavesTheOtherProcessAlone(t *testing.T) {
	dir := t.TempDir()
	s := startService(t)
	access := enrolled(t, s, dir)
	access.timing = quick
	access.timing.replaced = 300 * time.Millisecond
	serving(t, access, func(http.ResponseWriter, *http.Request, string, Library) {})
	service := s.laptop()
	other := open(t, s, dir)
	if _, err := other.SetLibraries(context.Background(), []Library{{Key: "def", Name: "Second"}}); err != nil {
		t.Fatal(err)
	}
	replaced := time.Now()
	_ = service.conn.Close(closeReplaced, "replaced")
	next := s.laptop()
	if time.Since(replaced) < access.timing.replaced {
		t.Fatal("two processes would evict each other")
	}
	// What the other process approved applies here too.
	next.request(1, nil)
	if code := string(next.frame(frameCancel, 1)); code != "library_not_shared" {
		t.Fatal(code)
	}
}

func TestAnUnreachableServiceIsTriedAgain(t *testing.T) {
	s := startService(t)
	access := enrolled(t, s, t.TempDir())
	access.timing = quick
	s.mu.Lock()
	s.refuse, s.refuseAs, s.status = "connect", "operation_failed", http.StatusBadGateway
	s.mu.Unlock()
	stop := serving(t, access, func(http.ResponseWriter, *http.Request, string, Library) {})
	attempts := func() (count int) {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, call := range s.calls {
			if call == "connect" {
				count++
			}
		}
		return count
	}
	for deadline := time.Now().Add(patience); attempts() < 3; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("gave up")
		}
	}
	s.mu.Lock()
	s.refuse = ""
	s.mu.Unlock()
	s.laptop()
	stop()
	s.server.Close()
	offline := open(t, s, t.TempDir())
	if _, changed := offline.sharing(); changed == nil {
		t.Fatal("no way to notice an enrollment")
	}
	serving(t, offline, nil) // An unenrolled laptop waits without contacting anyone, and stops when asked.
}
