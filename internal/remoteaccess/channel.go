package remoteaccess

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// The frame types and limits are defined by the service's channel contract.
const (
	frameRequest  = 1
	frameResponse = 2
	frameData     = 3
	frameEnd      = 4
	frameCancel   = 5
	frameCredit   = 6

	frameHeader   = 5
	streamCredit  = 256 << 10
	maxStreams    = 64
	maxBody       = 64 << 10
	maxMessage    = 1 << 20 // a request whose body needs the longest JSON escapes
	dataChunk     = 32 << 10
	closeRevoked  = 4403
	closeReplaced = 4409
)

const (
	errReplaced     Failure = "channel_replaced"
	errProtocol     Failure = "channel_protocol"
	notShared       Failure = "library_not_shared"
	readOnly        Failure = "library_read_only"
	requestFailed   Failure = "request_failed"
	serviceCanceled Failure = "request_cancelled"
)

// Handler answers one browser request for a library this computer shares. The
// session is an opaque label: equal for one signed-in browser, also after a reconnect.
type Handler func(w http.ResponseWriter, r *http.Request, session string, library Library)

type timing struct {
	quiet, answer         time.Duration // together about 25 seconds until a silent connection is lost
	asleep                time.Duration // a gap after which waiting requests are too old to answer
	firstRetry, lastRetry time.Duration
	steady                time.Duration // a connection this old resets the retry delay
	replaced              time.Duration
}

var contractTiming = timing{
	quiet: 12 * time.Second, answer: 12 * time.Second, asleep: time.Minute,
	firstRetry: time.Second, lastRetry: 30 * time.Second, steady: time.Minute,
	// Another process on this computer took over. Returning at once would make the two evict each other forever.
	replaced: 5 * time.Minute,
}

// Serve carries requests from the service to the handler for as long as this
// computer is enrolled. It returns when ctx ends and every handler has finished.
// It never repeats a request, and it opens no port.
func (a *Access) Serve(ctx context.Context, handler Handler) {
	var handlers sync.WaitGroup
	defer handlers.Wait()
	delay := a.timing.firstRetry
	for ctx.Err() == nil {
		state, changed := a.sharing()
		if state == nil {
			select {
			case <-changed:
			case <-ctx.Done():
			}
			delay = a.timing.firstRetry
			continue
		}
		started := time.Now()
		err := a.connect(ctx, state, handler, &handlers)
		if errors.Is(err, ErrRemoved) || errors.Is(err, ErrNotEnrolled) {
			a.endedByService(state)
			continue
		}
		if time.Since(started) >= a.timing.steady {
			delay = a.timing.firstRetry
		}
		wait := delay/2 + rand.N(delay/2+1)
		if errors.Is(err, errReplaced) {
			wait = a.timing.replaced
		}
		delay = min(2*delay, a.timing.lastRetry)
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-changed:
		case <-ctx.Done():
		}
		timer.Stop()
		if errors.Is(err, errReplaced) {
			a.reread()
		}
	}
}

func (a *Access) connect(ctx context.Context, state *saved, handler Handler, handlers *sync.WaitGroup) error {
	const path = devicePath + "connect"
	header, err := a.client.headers(ctx, state.key(), http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	c := &channel{access: a, handler: handler, handlers: handlers, streams: map[uint32]*stream{}}
	c.heard.Store(time.Now().UnixNano())
	conn, response, err := websocket.Dial(ctx, a.client.origin+path, &websocket.DialOptions{
		HTTPClient: a.client.http, HTTPHeader: header,
		OnPingReceived: func(context.Context, []byte) bool { c.hear(); return true },
		OnPongReceived: func(context.Context, []byte) { c.hear() },
	})
	if err != nil {
		if response == nil || response.StatusCode == http.StatusSwitchingProtocols {
			return ErrUnreachable
		}
		data, _ := io.ReadAll(response.Body) // The dialer already read it into memory.
		return refusal(response.StatusCode, data)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(maxMessage)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c.conn, c.ctx = conn, ctx
	go c.followApproval(state, cancel)
	go c.followConnection(cancel)
	return c.read()
}

type channel struct {
	access   *Access
	conn     *websocket.Conn
	ctx      context.Context
	handler  Handler
	handlers *sync.WaitGroup

	heard atomic.Int64 // when the service last sent anything, in wall clock time, which goes on during sleep
	sent  atomic.Int64 // how many frames went out
	stale atomic.Bool

	mu      sync.Mutex
	streams map[uint32]*stream
	last    uint32
}

type stream struct {
	number  uint32
	library Library
	cancel  context.CancelCauseFunc

	mu     sync.Mutex
	credit uint64
	more   chan struct{}
}

// hear records a sign of the service. After a long silence this computer was
// asleep, and whatever the service sent meanwhile it has long given up on. An
// edit among it must not be made hours after its browser reported a failure.
func (c *channel) hear() {
	now := time.Now().UnixNano()
	if time.Duration(now-c.heard.Swap(now)) > c.access.timing.asleep {
		c.stale.Store(true)
	}
}

func (c *channel) read() error {
	for {
		kind, message, err := c.conn.Read(c.ctx)
		if err != nil {
			switch websocket.CloseStatus(err) {
			case closeRevoked:
				return ErrRemoved
			case closeReplaced:
				return errReplaced
			}
			return ErrUnreachable
		}
		if c.hear(); c.stale.Load() {
			return ErrUnreachable
		}
		if kind != websocket.MessageBinary || len(message) < frameHeader ||
			!c.receive(message[0], binary.BigEndian.Uint32(message[1:]), message[frameHeader:]) {
			_ = c.conn.Close(websocket.StatusProtocolError, "protocol_error")
			return errProtocol
		}
	}
}

// receive reports whether the frame follows the contract.
func (c *channel) receive(kind byte, number uint32, payload []byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if kind == frameRequest {
		return c.start(number, payload)
	}
	if number == 0 || number > c.last {
		return false
	}
	s := c.streams[number] // Absent when the stream ended while the frame was on its way.
	switch kind {
	case frameCancel:
		if len(payload) != 0 {
			return false
		}
		if s != nil {
			delete(c.streams, number)
			s.cancel(serviceCanceled)
		}
	case frameCredit:
		if len(payload) != 4 {
			return false
		}
		if s != nil {
			s.grant(binary.BigEndian.Uint32(payload))
		}
	default:
		return false
	}
	return true
}

type channelRequest struct {
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Library string            `json:"library"`
	Session string            `json:"session"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

// start runs under c.mu, so an approval that changes meanwhile is either read
// here or finds this stream.
func (c *channel) start(number uint32, payload []byte) bool {
	var request channelRequest
	if number <= c.last || len(c.streams) >= maxStreams || json.Unmarshal(payload, &request) != nil {
		return false
	}
	ctx, cancel := context.WithCancelCause(c.ctx)
	r, ok := request.http(ctx)
	if !ok {
		cancel(errProtocol)
		return false
	}
	c.last = number
	s := &stream{number: number, cancel: cancel, credit: streamCredit, more: make(chan struct{}, 1)}
	c.streams[number] = s
	library, shared := c.access.approved(request.Library)
	s.library = library
	c.handlers.Go(func() {
		defer cancel(nil)
		if !shared {
			cancel(notShared)
		}
		c.serve(s, r, request.Session)
	})
	return true
}

func (q *channelRequest) http(ctx context.Context) (*http.Request, bool) {
	switch q.Method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodDelete:
	default:
		return nil, false
	}
	target, err := url.ParseRequestURI(q.Path)
	if err != nil || target.Host != "" || !strings.HasPrefix(target.Path, "/v1/") || q.Session == "" || q.Library == "" || len(q.Body) > maxBody {
		return nil, false
	}
	r, err := http.NewRequestWithContext(ctx, q.Method, q.Path, strings.NewReader(q.Body))
	if err != nil {
		return nil, false
	}
	for name, value := range q.Headers {
		switch name {
		case "Content-Type", "Range", "Last-Event-ID":
			r.Header.Set(name, value)
		default:
			return nil, false
		}
	}
	r.RequestURI = q.Path
	return r, true
}

func (c *channel) serve(s *stream, r *http.Request, session string) {
	w := &responseWriter{channel: c, stream: s, ctx: r.Context(), header: http.Header{}, headOnly: r.Method == http.MethodHead}
	complete := r.Context().Err() == nil && c.answer(w, r, session, s.library)
	c.mu.Lock()
	_, open := c.streams[s.number]
	delete(c.streams, s.number)
	c.mu.Unlock()
	if !open {
		return
	}
	if complete && r.Context().Err() == nil {
		_ = c.send(frameEnd, s.number, nil) // A failed send ends the connection, which the reader reports.
		return
	}
	code := requestFailed
	_ = errors.As(context.Cause(r.Context()), &code)
	_ = c.send(frameCancel, s.number, []byte(code))
}

// answer reports whether the whole response was sent. As in net/http, a handler
// that stops itself ends only its own request.
func (c *channel) answer(w *responseWriter, r *http.Request, session string, library Library) (complete bool) {
	defer func() {
		if reason := recover(); reason != nil {
			complete = false
			if reason != http.ErrAbortHandler {
				// The reason may quote the request, so only the place is written.
				fmt.Fprintf(os.Stderr, "remote request stopped unexpectedly\n%s", debug.Stack())
			}
		}
	}()
	c.handler(w, r, session, library)
	return w.finish()
}

func (c *channel) send(kind byte, number uint32, payload []byte) error {
	frame := make([]byte, frameHeader, frameHeader+len(payload))
	frame[0] = kind
	binary.BigEndian.PutUint32(frame[1:], number)
	// The connection's context, because cancelling a write closes the whole connection.
	if err := c.conn.Write(c.ctx, websocket.MessageBinary, append(frame, payload...)); err != nil {
		return err
	}
	c.sent.Add(1)
	return nil
}

// followApproval ends open requests as soon as the owner stops sharing what they read.
func (c *channel) followApproval(connected *saved, disconnect func()) {
	for {
		state, changed := c.access.sharing()
		if state == nil || string(state.Seed) != string(connected.Seed) {
			disconnect()
			return
		}
		c.mu.Lock()
		for _, s := range c.streams {
			if library, shared := state.approved(s.library.Key); !shared {
				s.cancel(notShared)
			} else if s.library.AllowEdits && !library.AllowEdits {
				s.cancel(readOnly)
			}
		}
		c.mu.Unlock()
		select {
		case <-changed:
		case <-c.ctx.Done():
			return
		}
	}
}

// followConnection notices a peer that went away without closing, as after sleep
// or a network change. Frames that still go out count as an answer, so a
// slow upload that delays a ping isn't taken for a lost connection.
func (c *channel) followConnection(disconnect func()) {
	for c.ctx.Err() == nil {
		quiet := c.access.timing.quiet
		if rest := min(quiet, quiet-time.Duration(time.Now().UnixNano()-c.heard.Load())); rest > 0 {
			timer := time.NewTimer(rest)
			select {
			case <-timer.C:
			case <-c.ctx.Done():
				timer.Stop()
			}
			continue
		}
		sent := c.sent.Load()
		ctx, cancel := context.WithTimeout(c.ctx, c.access.timing.answer)
		err := c.conn.Ping(ctx)
		cancel()
		if err != nil && c.sent.Load() == sent {
			disconnect()
		}
	}
}

func (s *stream) grant(bytes uint32) {
	s.mu.Lock()
	s.credit += uint64(bytes)
	s.mu.Unlock()
	select {
	case s.more <- struct{}{}:
	default:
	}
}

// take waits until the browser has room, then reserves up to want bytes.
func (s *stream) take(ctx context.Context, want int) (int, error) {
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		s.mu.Lock()
		size := int(min(uint64(want), s.credit))
		s.credit -= uint64(size)
		s.mu.Unlock()
		if size > 0 {
			return size, nil
		}
		select {
		case <-s.more:
		case <-ctx.Done():
		}
	}
}

// responseWriter sends a handler's response as frames. It holds nothing back, so
// flushing only has to send the header.
type responseWriter struct {
	channel  *channel
	stream   *stream
	ctx      context.Context
	header   http.Header
	started  bool
	headOnly bool
	declared string
	written  int64
	err      error
}

func (w *responseWriter) Header() http.Header { return w.header }

func (w *responseWriter) WriteHeader(status int) {
	if w.started || status < http.StatusOK {
		return
	}
	w.started = true
	w.declared = w.header.Get("Content-Length")
	headers := make(map[string]string, len(w.header))
	for name, values := range w.header {
		headers[name] = strings.Join(values, ", ")
	}
	payload, err := json.Marshal(map[string]any{"status": status, "headers": headers})
	if err == nil {
		err = w.ctx.Err()
	}
	if err == nil {
		err = w.channel.send(frameResponse, w.stream.number, payload)
	}
	w.err = err
}

func (w *responseWriter) Write(data []byte) (int, error) {
	if !w.started && w.header.Get("Content-Type") == "" && len(data) > 0 {
		w.header.Set("Content-Type", http.DetectContentType(data))
	}
	w.WriteHeader(http.StatusOK)
	if w.headOnly {
		return len(data), w.err
	}
	sent := 0
	for sent < len(data) && w.err == nil {
		var size int
		if size, w.err = w.stream.take(w.ctx, min(len(data)-sent, dataChunk)); w.err != nil {
			break
		}
		if w.err = w.channel.send(frameData, w.stream.number, data[sent:sent+size]); w.err == nil {
			sent += size
		}
	}
	w.written += int64(sent)
	return sent, w.err
}

func (w *responseWriter) FlushError() error {
	w.WriteHeader(http.StatusOK)
	return w.err
}

func (w *responseWriter) finish() bool {
	w.WriteHeader(http.StatusOK)
	short := !w.headOnly && w.declared != "" && w.declared != fmt.Sprint(w.written)
	return w.err == nil && !short
}
