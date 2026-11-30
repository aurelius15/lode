package sqlws

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/aurelius15/lode/internal/backend/sqldb"
	"github.com/aurelius15/lode/internal/config"
)

// OpenFunc opens a SQL backend for a connection, resolving its password;
// timeout bounds connecting. It runs inside a tea.Cmd and may wait for a
// keychain prompt.
type OpenFunc func(ctx context.Context, c config.Connection, timeout time.Duration) (sqldb.SQL, error)

// ErrClosed is returned by requests on a closed session.
var ErrClosed = errors.New("connection closed")

// Session holds a workspace's backend. The backend is opened on first use;
// concurrent requests share one open, and a failed open is retried by the
// next request (secret failures are not cached either). All methods are
// safe for concurrent use and never block on the network except DB and Do,
// which run inside tea.Cmds.
type Session struct {
	conn    config.Connection
	open    OpenFunc
	timeout time.Duration

	ctx    context.Context // cancelled by Close; bounds a pending open
	cancel context.CancelFunc

	mu      sync.Mutex
	db      sqldb.SQL
	pending *attempt
	closed  bool
}

type attempt struct {
	done chan struct{}
	db   sqldb.SQL
	err  error
}

// NewSession returns a session for c. Requests get timeout (the config's
// defaults.timeout).
func NewSession(c config.Connection, open OpenFunc, timeout time.Duration) *Session {
	if timeout <= 0 {
		timeout = config.DefaultTimeout
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Session{conn: c, open: open, timeout: timeout, ctx: ctx, cancel: cancel}
}

// Timeout returns the per-request timeout.
func (s *Session) Timeout() time.Duration { return s.timeout }

// DB returns the backend, opening it on first use. It waits for a pending
// open until ctx ends.
func (s *Session) DB(ctx context.Context) (sqldb.SQL, error) {
	s.mu.Lock()
	switch {
	case s.closed:
		s.mu.Unlock()
		return nil, ErrClosed
	case s.db != nil:
		db := s.db
		s.mu.Unlock()
		return db, nil
	case s.open == nil:
		s.mu.Unlock()
		return nil, errors.New("no SQL backend available")
	}
	a := s.pending
	if a == nil {
		a = &attempt{done: make(chan struct{})}
		s.pending = a
		go s.run(a)
	}
	s.mu.Unlock()
	select {
	case <-a.done:
		return a.db, a.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *Session) run(a *attempt) {
	db, err := s.open(s.ctx, s.conn, s.timeout)
	var stale sqldb.SQL
	s.mu.Lock()
	switch {
	case s.closed:
		if err == nil {
			stale = db
		}
		db, err = nil, ErrClosed
	case err == nil:
		s.db = db
	}
	s.pending = nil
	a.db, a.err = db, err
	s.mu.Unlock()
	if stale != nil {
		_ = stale.Close()
	}
	close(a.done)
}

// Do runs fn with the backend. Opening waits as long as ctx allows; fn
// gets ctx bounded by the request timeout, and a timeout is reported as
// such.
func (s *Session) Do(ctx context.Context, fn func(ctx context.Context, db sqldb.SQL) error) error {
	db, err := s.DB(ctx)
	if err != nil {
		return err
	}
	qctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	defer context.AfterFunc(s.ctx, cancel)()
	err = fn(qctx, db)
	if err != nil && ctx.Err() == nil && errors.Is(qctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("timed out after %s", s.timeout)
	}
	return err
}

// Run is Do without the request timeout, for the Query tab's statements:
// they run until they finish or ctx is cancelled (connecting is still
// bounded by the timeout). Closing the session cancels them.
func (s *Session) Run(ctx context.Context, fn func(ctx context.Context, db sqldb.SQL) error) error {
	db, err := s.DB(ctx)
	if err != nil {
		return err
	}
	qctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(s.ctx, cancel)()
	return fn(qctx, db)
}

// Close cancels a pending open and every running request, and closes the
// backend. Further requests fail with ErrClosed. Closing may wait briefly
// for cancelled statements to stop, so call it from a tea.Cmd.
func (s *Session) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.cancel()
	db := s.db
	s.db = nil
	s.mu.Unlock()
	if db != nil {
		return db.Close()
	}
	return nil
}
