package session

import (
	"context"
	"time"
)

// Slot tracks the in-flight request of one view. Starting a request
// cancels the previous one; results carry the generation they were started
// with and are dropped when a newer request (or a cancel) superseded them.
// A Slot is used from Update only.
type Slot struct {
	gen    int
	cancel context.CancelFunc
	since  time.Time
	// Busy is set while a request runs.
	Busy bool
	// Interrupted is set when the view was hidden while busy, so showing
	// it again resumes the request.
	Interrupted bool
}

// Start begins a request and returns its context and generation.
func (s *Slot) Start() (context.Context, int) {
	s.Stop()
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel, s.Busy, s.since, s.Interrupted = cancel, true, time.Now(), false
	return ctx, s.gen
}

// Stop cancels the in-flight request, if any, and reports whether there
// was one. Its result will be dropped.
func (s *Slot) Stop() bool {
	was := s.Busy
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	s.gen++
	s.Busy = false
	return was
}

// Interrupt stops the request and remembers to resume it.
func (s *Slot) Interrupt() {
	if s.Stop() {
		s.Interrupted = true
	}
}

// Finish reports whether gen is the current request and, if so, marks the
// slot idle.
func (s *Slot) Finish(gen int) bool {
	if gen != s.gen || !s.Busy {
		return false
	}
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	s.Busy = false
	return true
}

// Current reports whether gen is the running request, without finishing
// it (for requests that deliver several results, like a consumer).
func (s *Slot) Current(gen int) bool { return gen == s.gen && s.Busy }

// Elapsed is how long the current request has been running.
func (s *Slot) Elapsed() time.Duration { return time.Since(s.since) }
