package session

import (
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// MaxRefresh caps how far auto-refresh backs off (SPEC §8), unless the
// configured interval is longer.
const MaxRefresh = 30 * time.Second

// RefreshTick is the message of a scheduled auto-refresh.
type RefreshTick struct{ seq int }

// Refresh schedules a view's auto-refresh (SPEC §8) with tea.Tick. The
// next tick is scheduled only when a refresh finished (Done), so two
// refreshes never run at once. A refresh that took longer than the
// interval doubles it, up to MaxRefresh; one that took no longer than the
// configured interval returns to it. A Refresh is used from Update only.
type Refresh struct {
	base     time.Duration
	interval time.Duration
	seq      int
}

// NewRefresh returns a schedule with the configured interval
// (defaults.refresh).
func NewRefresh(every time.Duration) Refresh {
	if every <= 0 {
		every = 3 * time.Second
	}
	return Refresh{base: every, interval: every}
}

// Interval is the current interval.
func (r *Refresh) Interval() time.Duration { return r.interval }

// BackedOff reports whether the interval is longer than configured.
func (r *Refresh) BackedOff() bool { return r.interval > r.base }

// Done records how long a refresh took, adjusts the interval and returns
// the tick that schedules the next refresh.
func (r *Refresh) Done(took time.Duration) tea.Cmd {
	switch {
	case took > r.interval:
		r.interval = min(2*r.interval, max(MaxRefresh, r.base))
	case took <= r.base:
		r.interval = r.base
	}
	r.seq++
	seq := r.seq
	return tea.Tick(r.interval, func(time.Time) tea.Msg { return RefreshTick{seq: seq} })
}

// Due reports whether t is the scheduled tick; ticks of a stopped or
// rescheduled schedule are stale.
func (r *Refresh) Due(t RefreshTick) bool { return t.seq == r.seq }

// Stop drops the scheduled tick (the view was hidden or refreshes now).
func (r *Refresh) Stop() { r.seq++ }
