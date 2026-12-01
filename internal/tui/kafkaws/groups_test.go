package kafkaws

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/backend/kafka"
	"github.com/aurelius15/lode/internal/backend/kafka/kafkatest"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/tui/session"
	"github.com/aurelius15/lode/internal/tui/theme"
)

func newTestGroups(t *testing.T, every time.Duration) (*Groups, *kafkatest.Fake) {
	t.Helper()
	fk := kafkatest.New()
	c := config.Connection{Name: "k", Type: config.TypeKafka, Brokers: []string{"localhost:9092"}, Valid: true}
	sess := session.New(c, func(context.Context, config.Connection, time.Duration) (kafka.Kafka, error) { return fk, nil }, time.Second)
	t.Cleanup(func() { _ = sess.Close() })
	return NewGroups(Options{Theme: theme.New(), Conn: c, Refresh: every, Now: time.Now}, sess), fk
}

// await runs cmd (following batches) and returns the first message of
// type T, waiting up to a second; spinner ticks are skipped.
func await[T tea.Msg](t *testing.T, cmd tea.Cmd) T {
	t.Helper()
	var zero T
	if cmd == nil {
		t.Fatalf("no command, want %T", zero)
	}
	found := make(chan T, 16)
	var walk func(tea.Cmd)
	walk = func(c tea.Cmd) {
		if c == nil {
			return
		}
		go func() {
			switch msg := c().(type) {
			case tea.BatchMsg:
				for _, cc := range msg {
					walk(cc)
				}
			case T:
				found <- msg
			}
		}()
	}
	walk(cmd)
	select {
	case m := <-found:
		return m
	case <-time.After(time.Second):
		t.Fatalf("no %T within a second", zero)
	}
	return zero
}

// SPEC §8: a refresh slower than the interval doubles it (shown in the
// title); a fast one returns to the configured interval; a tick never
// starts a second refresh while one runs, nor while the tab is hidden.
func TestGroupsAutoRefreshBackOff(t *testing.T) {
	g, fk := newTestGroups(t, 20*time.Millisecond)
	fk.SetDelay(60 * time.Millisecond)
	first := await[groupsMsg](t, g.Activate())
	tick := g.Update(first)
	if g.refresh.Interval() != 40*time.Millisecond || !strings.Contains(g.listTitle(), "every 40ms (slow)") {
		t.Fatalf("after a slow refresh: interval %s, title %q", g.refresh.Interval(), g.listTitle())
	}
	if !strings.Contains(g.note, "refreshing every 40ms") {
		t.Fatalf("note %q", g.note)
	}

	// The tick starts the next refresh; a tick while it runs starts none.
	rt := await[session.RefreshTick](t, tick)
	load := g.Update(rt)
	if load == nil || !g.listSlot.Busy {
		t.Fatal("the tick did not refresh")
	}
	if g.Update(rt) != nil {
		t.Fatal("a second refresh started while one runs")
	}
	if n := fk.Calls("Groups"); n != 1 {
		t.Fatalf("Groups called %d times before the second refresh finished", n)
	}

	// A fast refresh returns to the configured interval.
	fk.SetDelay(0)
	msg := await[groupsMsg](t, load)
	msg.took = time.Millisecond
	tick = g.Update(msg)
	if g.refresh.Interval() != 20*time.Millisecond || g.refresh.BackedOff() {
		t.Fatalf("after a fast refresh: %s", g.refresh.Interval())
	}

	// Hidden: the scheduled tick is dropped.
	rt = await[session.RefreshTick](t, tick)
	g.Deactivate()
	if g.Update(rt) != nil {
		t.Fatal("refreshed while hidden")
	}
}

// M5 review: ctrl+c during a background auto-refresh is not swallowed
// (it quits) and does not stop the schedule; it cancels the first load.
func TestGroupsCancelLeavesAutoRefresh(t *testing.T) {
	g, _ := newTestGroups(t, time.Hour)
	g.Activate()
	if !g.Cancel() || g.listSlot.Busy {
		t.Fatal("ctrl+c did not cancel the first load")
	}
	g.Update(await[groupsMsg](t, g.load()))
	if !g.loaded {
		t.Fatal("not loaded")
	}
	refresh := g.load()
	if g.Cancel() || !g.listSlot.Busy {
		t.Fatal("ctrl+c cancelled a background refresh")
	}
	if g.Update(await[groupsMsg](t, refresh)) == nil {
		t.Fatal("the refresh did not schedule the next one")
	}
}

// slowDetail is a backend whose GroupDetail takes d.
type slowDetail struct {
	*kafkatest.Fake
	d time.Duration
}

func (s slowDetail) GroupDetail(ctx context.Context, id string) (*kafka.GroupDetail, error) {
	select {
	case <-time.After(s.d):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return s.Fake.GroupDetail(ctx, id)
}

// M7 follow-up: the back-off times the list refresh only; a slow detail
// of the shown group does not slow the auto-refresh down.
func TestGroupsBackOffTimesListOnly(t *testing.T) {
	fk := kafkatest.New()
	c := config.Connection{Name: "k", Type: config.TypeKafka, Brokers: []string{"localhost:9092"}, Valid: true}
	sess := session.New(c, func(context.Context, config.Connection, time.Duration) (kafka.Kafka, error) {
		return slowDetail{Fake: fk, d: 80 * time.Millisecond}, nil
	}, time.Second)
	t.Cleanup(func() { _ = sess.Close() })
	g := NewGroups(Options{Theme: theme.New(), Conn: c, Refresh: 20 * time.Millisecond, Now: time.Now}, sess)
	g.Update(await[groupsMsg](t, g.Activate()))
	if g.current() == "" {
		t.Fatal("no group selected after the first load")
	}
	msg := await[groupsMsg](t, g.load())
	if msg.det == nil || msg.took >= 20*time.Millisecond {
		t.Fatalf("detail %v, took %s (the list alone is instant)", msg.det, msg.took)
	}
	g.Update(msg)
	if g.refresh.BackedOff() || g.refresh.Interval() != 20*time.Millisecond {
		t.Fatalf("backed off to %s for a slow detail", g.refresh.Interval())
	}
}

// M7 follow-up: groups beyond the backend's lag limit are listed with
// their state and – for members, topics and lag; the title says how many
// have a lag; the reset refusal does not invent a member count.
func TestGroupsNotDescribed(t *testing.T) {
	g, _ := newTestGroups(t, time.Hour)
	g.Activate()
	msg := await[groupsMsg](t, g.load())
	listed := func(id, state string) kafka.GroupSummary {
		return kafka.GroupSummary{ID: id, State: state, Kind: kafka.KindClassic, Members: kafka.Unknown, Lag: kafka.Unknown, NotDescribed: true}
	}
	msg.groups = append(msg.groups,
		listed("zz-listed-stable", kafka.StateStable), listed("zz-listed-old", ""), listed("zz-listed-empty", kafka.StateEmpty))
	g.Update(msg)
	g.list.SetSize(160, 20)
	// The listed Empty group is not idle: its lag was never read (review).
	if title := g.listTitle(); !strings.Contains(title, "lag of 4 of 7") || !strings.Contains(title, "1 idle hidden") {
		t.Fatalf("title %q", title)
	}
	g.list.Select("zz-listed-empty")
	if g.list.SelectedKey() != "zz-listed-empty" {
		t.Fatal("a listed Empty group is hidden as idle")
	}
	// The wizard needs its topics, which come with the detail (review).
	if cmd := g.openWizard(); g.wiz != nil || cmd == nil || !strings.Contains(g.note, "loading zz-listed-empty's details") {
		t.Fatalf("wizard opened without topics (note %q)", g.note)
	}
	g.list.Select("zz-listed-stable")
	row, ok := g.list.Selected()
	if !ok {
		t.Fatal("listed group not shown")
	}
	var cells []string
	for _, c := range row.Cells {
		cells = append(cells, strings.TrimSpace(c.Text))
	}
	if strings.Join(cells, "|") != "zz-listed-stable|Stable|–|–|–" {
		t.Fatalf("cells %q", cells)
	}
	g.list.Select("zz-listed-old")
	if row, _ := g.list.Selected(); row.Cells[1].Text != "–" {
		t.Fatalf("unknown state shown as %q", row.Cells[1].Text)
	}
	g.list.Select("zz-listed-stable")
	g.openWizard()
	if g.wiz != nil || g.note != "zz-listed-stable is Stable: Kafka resets only Empty groups — stop its consumers first" {
		t.Fatalf("refusal %q", g.note)
	}
}
