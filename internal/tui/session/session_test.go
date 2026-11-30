package session

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurelius15/lode/internal/backend/sqldb"
	"github.com/aurelius15/lode/internal/backend/sqldb/sqldbtest"
	"github.com/aurelius15/lode/internal/config"
)

var testConn = config.Connection{Name: "pg", Type: config.TypePostgres, URL: "postgres://app@localhost/app", Valid: true}

func TestSessionOpensOnceAndShares(t *testing.T) {
	var opens atomic.Int32
	fake := sqldbtest.New(sqldb.Postgres)
	release := make(chan struct{})
	s := New(testConn, func(ctx context.Context, c config.Connection, _ time.Duration) (sqldb.SQL, error) {
		opens.Add(1)
		<-release
		return fake, nil
	}, time.Second)

	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			db, err := s.Backend(context.Background())
			if err != nil || db != fake {
				t.Errorf("DB = %v, %v", db, err)
			}
		})
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	if opens.Load() != 1 {
		t.Fatalf("opened %d times", opens.Load())
	}
	if err := s.Close(); err != nil || !fake.Closed() {
		t.Fatalf("close: %v closed=%v", err, fake.Closed())
	}
	if _, err := s.Backend(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("after close: %v", err)
	}
}

func TestSessionRetriesFailedOpen(t *testing.T) {
	var opens atomic.Int32
	s := New(testConn, func(ctx context.Context, c config.Connection, _ time.Duration) (sqldb.SQL, error) {
		if opens.Add(1) == 1 {
			return nil, errors.New("password: env:PW: environment variable PW is not set")
		}
		return sqldbtest.New(sqldb.Postgres), nil
	}, time.Second)
	if _, err := s.Backend(context.Background()); err == nil || !strings.Contains(err.Error(), "password") {
		t.Fatalf("first open: %v", err)
	}
	if _, err := s.Backend(context.Background()); err != nil {
		t.Fatalf("second open: %v", err)
	}
}

func TestSessionCloseDuringOpen(t *testing.T) {
	fake := sqldbtest.New(sqldb.Postgres)
	started := make(chan struct{})
	s := New(testConn, func(ctx context.Context, c config.Connection, _ time.Duration) (sqldb.SQL, error) {
		close(started)
		<-ctx.Done() // Close cancels a pending open
		return fake, nil
	}, time.Second)
	errc := make(chan error, 1)
	go func() {
		_, err := s.Backend(context.Background())
		errc <- err
	}()
	<-started
	_ = s.Close()
	if err := <-errc; !errors.Is(err, ErrClosed) {
		t.Fatalf("pending request: %v", err)
	}
	if !fake.Closed() {
		t.Fatal("a backend opened after Close must be closed")
	}
}

func TestSessionWaitHonoursContext(t *testing.T) {
	s := New(testConn, func(ctx context.Context, c config.Connection, _ time.Duration) (sqldb.SQL, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}, time.Second)
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := s.Backend(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
}

func TestSessionDoTimeout(t *testing.T) {
	fake := sqldbtest.New(sqldb.Postgres)
	fake.SetDelay(time.Second)
	s := New(testConn, func(context.Context, config.Connection, time.Duration) (sqldb.SQL, error) { return fake, nil }, 30*time.Millisecond)
	defer s.Close()
	err := s.Do(context.Background(), func(ctx context.Context, db sqldb.SQL) error {
		_, err := db.Tables(ctx, "public")
		return err
	})
	if err == nil || err.Error() != "timed out after 30ms" {
		t.Fatalf("err = %v", err)
	}
	// A cancelled request is not reported as a timeout.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = s.Do(ctx, func(ctx context.Context, db sqldb.SQL) error {
		_, err := db.Tables(ctx, "public")
		return err
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
}

func TestSessionWithoutOpener(t *testing.T) {
	s := New[sqldb.SQL](testConn, nil, 0)
	if s.Timeout() != config.DefaultTimeout {
		t.Errorf("default timeout = %v", s.Timeout())
	}
	if _, err := s.Backend(context.Background()); err == nil {
		t.Fatal("expected an error without an opener")
	}
}

func TestSlot(t *testing.T) {
	var s Slot
	ctx, gen := s.Start()
	if !s.Busy {
		t.Fatal("not busy after start")
	}
	_, gen2 := s.Start()
	if ctx.Err() == nil {
		t.Fatal("starting again must cancel the previous request")
	}
	if s.Finish(gen) {
		t.Fatal("stale result accepted")
	}
	if !s.Finish(gen2) || s.Busy {
		t.Fatal("current result rejected")
	}
	_, gen3 := s.Start()
	s.Interrupt()
	if !s.Interrupted || s.Busy || s.Finish(gen3) {
		t.Fatal("interrupt should stop, drop the result and remember")
	}
	s.Start()
	if s.Interrupted {
		t.Fatal("start clears interrupted")
	}
	if !s.Stop() || s.Stop() {
		t.Fatal("stop reports whether a request ran")
	}
}
