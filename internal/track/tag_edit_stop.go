package track

import (
	"context"
	"sync"
)

type tagEditStopKey struct{}

type tagEditStop struct {
	cancel    context.CancelFunc
	mu        sync.Mutex
	active    bool
	requested bool
}

// WithTagEditStop lets an HTTP Stop finish the currently active file, while
// parent cancellation (including server shutdown) can still interrupt it.
func WithTagEditStop(ctx context.Context, cancel context.CancelFunc) (context.Context, func()) {
	stop := &tagEditStop{cancel: cancel}
	return context.WithValue(ctx, tagEditStopKey{}, stop), stop.request
}

func (s *tagEditStop) request() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requested = true
	if !s.active {
		s.cancel()
	}
}

func startTagEditFile(ctx context.Context) (func(), error) {
	stop, ok := ctx.Value(tagEditStopKey{}).(*tagEditStop)
	if !ok {
		return func() {}, ctx.Err()
	}
	stop.mu.Lock()
	defer stop.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	stop.active = true
	return stop.finish, nil
}

func (s *tagEditStop) finish() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active = false
	if s.requested {
		s.cancel()
	}
}
