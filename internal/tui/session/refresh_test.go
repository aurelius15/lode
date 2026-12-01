package session

import (
	"testing"
	"time"
)

// SPEC §8: a refresh slower than the interval doubles it, up to 30 s; a
// fast one returns to the configured interval.
func TestRefreshBackOff(t *testing.T) {
	s := time.Second
	r := NewRefresh(3 * s)
	steps := []struct {
		took, want time.Duration
	}{
		{1 * s, 3 * s},  // fast: unchanged
		{4 * s, 6 * s},  // slower than 3 s: doubled
		{5 * s, 6 * s},  // slower than configured but within 6 s: kept
		{7 * s, 12 * s}, // doubled again
		{13 * s, 24 * s},
		{25 * s, 30 * s}, // capped
		{40 * s, 30 * s},
		{3 * s, 3 * s}, // back to the configured interval
	}
	for i, st := range steps {
		if cmd := r.Done(st.took); cmd == nil {
			t.Fatal("Done returned no tick")
		}
		if got := r.Interval(); got != st.want {
			t.Fatalf("step %d (took %s): interval %s, want %s", i, st.took, got, st.want)
		}
		if r.BackedOff() != (st.want > 3*s) {
			t.Fatalf("step %d: BackedOff %v", i, r.BackedOff())
		}
	}

	// A configured interval above the cap is never shortened.
	slow := NewRefresh(time.Minute)
	slow.Done(2 * time.Minute)
	if slow.Interval() != time.Minute {
		t.Fatalf("interval %s", slow.Interval())
	}
}

// Only the latest scheduled tick is due; Stop drops it.
func TestRefreshTicks(t *testing.T) {
	r := NewRefresh(time.Millisecond)
	first := r.Done(0)().(RefreshTick)
	if !r.Due(first) {
		t.Fatal("scheduled tick not due")
	}
	second := r.Done(0)().(RefreshTick)
	if r.Due(first) || !r.Due(second) {
		t.Fatal("a rescheduled tick is still due")
	}
	r.Stop()
	if r.Due(second) {
		t.Fatal("a stopped tick is still due")
	}
}
