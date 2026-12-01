package redisws

import (
	"context"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/backend/redis"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/tui/session"
	"github.com/aurelius15/lode/internal/tui/theme"
)

func TestActivityFormats(t *testing.T) {
	for d, want := range map[time.Duration]string{
		-1: "–", 0: "0s", 59 * time.Second: "59s", 125 * time.Second: "2m05s",
		2*time.Hour + 5*time.Minute: "2h05m", 50 * time.Hour: "2d2h",
	} {
		if got := secondsText(d); got != want {
			t.Errorf("secondsText(%s) = %q, want %q", d, got, want)
		}
	}
	for d, want := range map[time.Duration]string{
		850 * time.Microsecond: "850µs", 15230 * time.Microsecond: "15.2ms", 120 * time.Millisecond: "120ms",
		1034 * time.Millisecond: "1.03s", 2 * time.Second: "2s",
	} {
		if got := microText(d); got != want {
			t.Errorf("microText(%s) = %q, want %q", d, got, want)
		}
	}
	cases := []struct {
		args []string
		max  int
		want string
	}{
		{[]string{"GET", "k"}, 0, "GET k"},
		{[]string{"SET", "a b", "", `say "hi"`}, 0, `SET "a b" "" "say \"hi\""`},
		{[]string{"EVAL", "x\ny\x1b[2J", "0"}, 0, `EVAL "x\ny\x1b[2J" 0`},
		{[]string{"HGETALL", "big:hash"}, 10, "HGETALL bi…"},
	}
	for _, c := range cases {
		if got := commandLine(c.args, c.max); got != c.want {
			t.Errorf("commandLine(%q) = %q, want %q", c.args, got, c.want)
		}
	}
	if got := slotsText([]redis.SlotRange{{From: 0, To: 99}, {From: 200, To: 200}}); got != "0-99, 200 (101 slots)" {
		t.Errorf("slotsText = %q", got)
	}
	if got := hitRatio(0, 0); got != "– · no reads yet" {
		t.Errorf("hitRatio(0, 0) = %q", got)
	}
	if got := hitRatio(1, 1); got != "50% · 1 hit · 1 miss" {
		t.Errorf("hitRatio(1, 1) = %q", got)
	}
	if got := hostOf("[::1]:6379"); got != "::1" {
		t.Errorf("hostOf = %q", got)
	}
}

// clientsOnly answers Clients and counts the calls; nothing else is used.
type clientsOnly struct {
	redis.Redis
	calls *atomic.Int32
}

func (c clientsOnly) Clients(context.Context, string) ([]redis.ClientEntry, error) {
	c.calls.Add(1)
	return []redis.ClientEntry{{ID: 1, Addr: "10.0.0.1:1", DB: 0, Age: 0, Idle: 0}}, nil
}

func (c clientsOnly) Close() error { return nil }

// run executes cmd and the commands of a batch, returning the messages
// that are not spinner ticks.
func run(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if b, ok := msg.(tea.BatchMsg); ok {
		var out []tea.Msg
		for _, c := range b {
			if c == nil {
				continue
			}
			done := make(chan tea.Msg, 1)
			go func() { done <- c() }()
			select {
			case m := <-done:
				out = append(out, m)
			case <-time.After(200 * time.Millisecond): // spinner ticks
			}
		}
		return out
	}
	return []tea.Msg{msg}
}

// SPEC §8: the next refresh is scheduled when one finished; a hidden tab
// ignores its tick, and showing it refreshes at once.
func TestActivityRefreshTicks(t *testing.T) {
	var calls atomic.Int32
	conn := config.Connection{Name: "r", Type: config.TypeRedis, URL: "redis://localhost:6379/0", Valid: true}
	open := func(context.Context, config.Connection, time.Duration) (redis.Redis, error) {
		return clientsOnly{calls: &calls}, nil
	}
	sess := session.New(conn, open, time.Second)
	a := NewActivity(Options{Theme: theme.New(), Conn: conn, Refresh: 5 * time.Millisecond, Log: slog.New(slog.DiscardHandler), Now: time.Now}, sess)
	var tick tea.Cmd
	for _, m := range run(a.Activate()) {
		if am, ok := m.(activityMsg); ok {
			tick = a.Update(am)
		}
	}
	if tick == nil || calls.Load() != 1 {
		t.Fatalf("no tick scheduled after the first load (%d calls)", calls.Load())
	}
	msg := tick()
	if _, ok := msg.(session.RefreshTick); !ok {
		t.Fatalf("tick message %T", msg)
	}
	// Visible: the tick refreshes.
	if cmd := a.Update(msg); cmd == nil {
		t.Fatal("a due tick did not refresh")
	} else {
		for _, m := range run(cmd) {
			tick = a.Update(m)
		}
	}
	if calls.Load() != 2 || tick == nil {
		t.Fatalf("%d calls after a tick", calls.Load())
	}
	// Hidden: the next tick does nothing.
	msg = tick()
	a.Deactivate()
	if cmd := a.Update(msg); cmd != nil {
		t.Fatal("a hidden tab refreshed on a tick")
	}
	if calls.Load() != 2 {
		t.Fatalf("%d calls while hidden", calls.Load())
	}
	// Shown again: refreshes at once.
	for _, m := range run(a.Activate()) {
		a.Update(m)
	}
	if calls.Load() != 3 {
		t.Fatalf("%d calls after showing the tab", calls.Load())
	}
	_ = sess.Close()
}
