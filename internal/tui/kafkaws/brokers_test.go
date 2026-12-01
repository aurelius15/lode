package kafkaws

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aurelius15/lode/internal/backend/kafka"
	"github.com/aurelius15/lode/internal/backend/kafka/kafkatest"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/tui/session"
	"github.com/aurelius15/lode/internal/tui/theme"
)

func newTestBrokers(t *testing.T, every time.Duration) (*Brokers, *kafkatest.Fake) {
	t.Helper()
	fk := kafkatest.New()
	c := config.Connection{Name: "k", Type: config.TypeKafka, Brokers: []string{"localhost:9092"}, Valid: true}
	sess := session.New(c, func(context.Context, config.Connection, time.Duration) (kafka.Kafka, error) { return fk, nil }, time.Second)
	t.Cleanup(func() { _ = sess.Close() })
	return NewBrokers(Options{Theme: theme.New(), Conn: c, Refresh: every}, sess), fk
}

// SPEC §8: a refresh slower than the interval doubles it (shown in the
// title); a fast one returns to the configured interval; a tick never
// starts a second refresh while one runs, nor while the tab is hidden.
func TestBrokersAutoRefreshBackOff(t *testing.T) {
	b, fk := newTestBrokers(t, 20*time.Millisecond)
	first := await[clusterMsg](t, b.Activate())
	first.took = 60 * time.Millisecond
	tick := b.Update(first)
	if b.refresh.Interval() != 40*time.Millisecond || !strings.Contains(b.listTitle(), "every 40ms (slow)") {
		t.Fatalf("after a slow refresh: interval %s, title %q", b.refresh.Interval(), b.listTitle())
	}
	if !strings.Contains(b.note, "refreshing every 40ms") {
		t.Fatalf("note %q", b.note)
	}

	// The tick starts the next refresh; a tick while it runs starts none.
	rt := await[session.RefreshTick](t, tick)
	load := b.Update(rt)
	if load == nil || !b.listSlot.Busy {
		t.Fatal("the tick did not refresh")
	}
	if b.Update(rt) != nil {
		t.Fatal("a second refresh started while one runs")
	}

	// A fast refresh returns to the configured interval.
	msg := await[clusterMsg](t, load)
	msg.took = time.Millisecond
	tick = b.Update(msg)
	if b.refresh.Interval() != 20*time.Millisecond || b.refresh.BackedOff() {
		t.Fatalf("after a fast refresh: %s", b.refresh.Interval())
	}
	if n := fk.Calls("Cluster"); n != 2 {
		t.Fatalf("Cluster called %d times", n)
	}

	// Hidden: the scheduled tick is dropped.
	rt = await[session.RefreshTick](t, tick)
	b.Deactivate()
	if b.Update(rt) != nil {
		t.Fatal("refreshed while hidden")
	}
}

// A failed first load schedules no auto-refresh (a failing password source
// is not asked every few seconds); a failed later refresh keeps the data
// and the schedule.
func TestBrokersFailedLoads(t *testing.T) {
	b, fk := newTestBrokers(t, time.Hour)
	fk.SetErr(errors.New("broker down"))
	if b.Update(await[clusterMsg](t, b.Activate())) != nil {
		t.Fatal("a failed first load scheduled a refresh")
	}
	if s, isErr := b.Status(); !isErr || s != "could not load brokers: broker down" {
		t.Fatalf("status %q", s)
	}
	fk.SetErr(nil)
	if b.Update(await[clusterMsg](t, b.load())) == nil || !b.loaded {
		t.Fatal("the first successful load did not schedule a refresh")
	}
	fk.SetErr(errors.New("broker down"))
	if b.Update(await[clusterMsg](t, b.load())) == nil {
		t.Fatal("a failed refresh stopped the schedule")
	}
	if s, _ := b.Status(); s != "refresh failed: broker down" || len(b.brokers) != 3 {
		t.Fatalf("status %q, %d brokers", s, len(b.brokers))
	}
}

// ctrl+c cancels the first load, not a background refresh.
func TestBrokersCancel(t *testing.T) {
	b, _ := newTestBrokers(t, time.Hour)
	b.Activate()
	if !b.Cancel() || b.listSlot.Busy {
		t.Fatal("ctrl+c did not cancel the first load")
	}
	b.Update(await[clusterMsg](t, b.load()))
	refresh := b.load()
	if b.Cancel() || !b.listSlot.Busy {
		t.Fatal("ctrl+c cancelled a background refresh")
	}
	if b.Update(await[clusterMsg](t, refresh)) == nil {
		t.Fatal("the refresh did not schedule the next one")
	}
}
