package sqlws

import (
	"context"
	"time"
)

// slot tracks the in-flight request of one view. Starting a request
// cancels the previous one; results carry the generation they were started
// with and are dropped when a newer request (or a cancel) superseded them.
type slot struct {
	gen    int
	cancel context.CancelFunc
	busy   bool
	since  time.Time
	// interrupted is set when the view was hidden while busy, so showing
	// it again resumes the request.
	interrupted bool
}

// start begins a request and returns its context and generation.
func (s *slot) start() (context.Context, int) {
	s.stop()
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel, s.busy, s.since, s.interrupted = cancel, true, time.Now(), false
	return ctx, s.gen
}

// stop cancels the in-flight request, if any, and reports whether there
// was one. Its result will be dropped.
func (s *slot) stop() bool {
	was := s.busy
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	s.gen++
	s.busy = false
	return was
}

// interrupt stops the request and remembers to resume it.
func (s *slot) interrupt() {
	if s.stop() {
		s.interrupted = true
	}
}

// finish reports whether gen is the current request and, if so, marks the
// slot idle.
func (s *slot) finish(gen int) bool {
	if gen != s.gen || !s.busy {
		return false
	}
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	s.busy = false
	return true
}

// elapsed is how long the current request has been running.
func (s *slot) elapsed() time.Duration { return time.Since(s.since) }
