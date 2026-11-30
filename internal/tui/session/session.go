// Package session holds what every workspace kind shares about its
// backend: a lazily opened, shared backend (Session) and the request slots
// views use to cancel and drop stale results (Slot).
package session

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/aurelius15/lode/internal/config"
)

// Backend is what a session holds: anything that can be closed.
type Backend interface {
	Close() error
}

// OpenFunc opens a backend for a connection, resolving its password;
// timeout bounds connecting. It runs inside a tea.Cmd and may wait for a
// keychain prompt.
type OpenFunc[B Backend] func(ctx context.Context, c config.Connection, timeout time.Duration) (B, error)

// ErrClosed is returned by requests on a closed session.
var ErrClosed = errors.New("connection closed")

// Session holds a workspace's backend. The backend is opened on first use;
// concurrent requests share one open, and a failed open is retried by the
// next request (secret failures are not cached either). All methods are
// safe for concurrent use and never block on the network except Backend,
// Do and Run, which run inside tea.Cmds.
type Session[B Backend] struct {
	conn    config.Connection
	open    OpenFunc[B]
	timeout time.Duration

	ctx    context.Context // cancelled by Close; bounds a pending open
	cancel context.CancelFunc

	mu      sync.Mutex
	b       B
	ok      bool // b is set
	pending *attempt[B]
	closed  bool
}

type attempt[B Backend] struct {
	done chan struct{}
	b    B
	err  error
}

// New returns a session for c. Requests get timeout (the config's
// defaults.timeout). A nil open makes every request fail.
func New[B Backend](c config.Connection, open OpenFunc[B], timeout time.Duration) *Session[B] {
	if timeout <= 0 {
		timeout = config.DefaultTimeout
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Session[B]{conn: c, open: open, timeout: timeout, ctx: ctx, cancel: cancel}
}

// Timeout returns the per-request timeout.
func (s *Session[B]) Timeout() time.Duration { return s.timeout }

// Context is cancelled when the session closes.
func (s *Session[B]) Context() context.Context { return s.ctx }

// Backend returns the backend, opening it on first use. It waits for a
// pending open until ctx ends.
func (s *Session[B]) Backend(ctx context.Context) (B, error) {
	var zero B
	s.mu.Lock()
	switch {
	case s.closed:
		s.mu.Unlock()
		return zero, ErrClosed
	case s.ok:
		b := s.b
		s.mu.Unlock()
		return b, nil
	case s.open == nil:
		s.mu.Unlock()
		return zero, errors.New("no backend available")
	}
	a := s.pending
	if a == nil {
		a = &attempt[B]{done: make(chan struct{})}
		s.pending = a
		go s.run(a)
	}
	s.mu.Unlock()
	select {
	case <-a.done:
		return a.b, a.err
	case <-ctx.Done():
		return zero, ctx.Err()
	}
}

func (s *Session[B]) run(a *attempt[B]) {
	var zero B
	b, err := s.open(s.ctx, s.conn, s.timeout)
	var stale Backend
	s.mu.Lock()
	switch {
	case s.closed:
		if err == nil {
			stale = b
		}
		b, err = zero, ErrClosed
	case err == nil:
		s.b, s.ok = b, true
	}
	s.pending = nil
	a.b, a.err = b, err
	s.mu.Unlock()
	if stale != nil {
		_ = stale.Close()
	}
	close(a.done)
}

// Do runs fn with the backend. Opening waits as long as ctx allows; fn
// gets ctx bounded by the request timeout, and a timeout is reported as
// such.
func (s *Session[B]) Do(ctx context.Context, fn func(ctx context.Context, b B) error) error {
	b, err := s.Backend(ctx)
	if err != nil {
		return err
	}
	qctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	defer context.AfterFunc(s.ctx, cancel)()
	err = fn(qctx, b)
	if err != nil && ctx.Err() == nil && errors.Is(qctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("timed out after %s", s.timeout)
	}
	return err
}

// Run is Do without the request timeout, for long-running work (SQL
// statements, Kafka consumers): it runs until it finishes or ctx is
// cancelled (connecting is still bounded by the timeout). Closing the
// session cancels it.
func (s *Session[B]) Run(ctx context.Context, fn func(ctx context.Context, b B) error) error {
	b, err := s.Backend(ctx)
	if err != nil {
		return err
	}
	qctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(s.ctx, cancel)()
	return fn(qctx, b)
}

// Close cancels a pending open and every running request, and closes the
// backend. Further requests fail with ErrClosed. Closing may wait briefly
// for cancelled work to stop, so call it from a tea.Cmd.
func (s *Session[B]) Close() error {
	var zero B
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.cancel()
	b, ok := s.b, s.ok
	s.b, s.ok = zero, false
	s.mu.Unlock()
	if ok {
		return b.Close()
	}
	return nil
}
