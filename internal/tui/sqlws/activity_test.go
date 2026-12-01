package sqlws

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/aurelius15/lode/internal/backend/sqldb"
	"github.com/aurelius15/lode/internal/backend/sqldb/sqldbtest"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/tui/session"
	"github.com/aurelius15/lode/internal/tui/theme"
)

func TestHumanDuration(t *testing.T) {
	cases := map[time.Duration]string{
		-1:                                    "–",
		0:                                     "0s",
		40 * time.Millisecond:                 "0s",
		3250 * time.Millisecond:               "3.2s",
		3 * time.Second:                       "3s",
		9990 * time.Millisecond:               "9.9s",
		42*time.Second + 900*time.Millisecond: "42s",
		4*time.Minute + 12*time.Second:        "4m12s",
		4*time.Minute + 5*time.Second:         "4m05s",
		2*time.Hour + 5*time.Minute + 59*time.Second:  "2h05m",
		3*24*time.Hour + 4*time.Hour + 59*time.Minute: "3d4h",
	}
	for d, want := range cases {
		if got := humanDuration(d); got != want {
			t.Errorf("humanDuration(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestActivityCells(t *testing.T) {
	for in, want := range map[string]string{
		"10.0.4.17:53422": "10.0.4.17", "[::1]:5432": "::1", "local": "local", "localhost": "localhost",
		"db.internal:x": "db.internal:x",
	} {
		if got := clientHost(in); got != want {
			t.Errorf("clientHost(%q) = %q", in, got)
		}
	}
	for in, want := range map[string]string{
		"idle in transaction": "idle in tx", "idle in transaction (aborted)": "idle in tx (aborted)",
		"Query · executing": "executing", "Sleep · in transaction": "Sleep in tx", "Sleep": "Sleep",
		"walsender · active": "walsender · active",
	} {
		if got := shortState(in); got != want {
			t.Errorf("shortState(%q) = %q", in, got)
		}
	}
	if got := oneLine("SELECT\n\t1,\r\n  2 \x1b[2J"); got != "SELECT 1, 2 �[2J" {
		t.Errorf("oneLine = %q", got)
	}
	if got := oneLine(strings.Repeat("x ", 400)); len([]rune(got)) != queryPreview+1 || !strings.HasSuffix(got, "…") {
		t.Errorf("long query cell: %d runes", len([]rune(got)))
	}
	if compareIDs("61", "4242") >= 0 || compareIDs("4242", "4250") >= 0 {
		t.Error("ids sort numerically")
	}
}

// activityHarness drives an Activity tab directly, so the scheduled ticks
// can be delivered by hand.
func activityHarness(t *testing.T, every time.Duration) (*Activity, *sqldbtest.Fake) {
	t.Helper()
	fake := sqldbtest.New(sqldb.Postgres)
	c := config.Connection{Name: "c", Type: config.TypePostgres, Env: config.EnvDev, Valid: true}
	sess := NewSession(c, func(context.Context, config.Connection, time.Duration) (sqldb.SQL, error) { return fake, nil }, time.Second)
	t.Cleanup(func() { _ = sess.Close() })
	return NewActivity(Options{Theme: theme.New(), Conn: c, Refresh: every}, sess), fake
}

// result runs a load command and returns its message, skipping the
// spinner.
func result(t *testing.T, cmd tea.Cmd) tea.Msg {
	t.Helper()
	if cmd == nil {
		t.Fatal("no command")
	}
	msg := cmd()
	if b, ok := msg.(tea.BatchMsg); ok {
		for _, c := range b {
			if c == nil {
				continue
			}
			if m := c(); m != nil {
				if _, spin := m.(spinner.TickMsg); !spin {
					return m
				}
			}
		}
	}
	return msg
}

// A hidden tab gets no refreshes: a tick arriving after Deactivate is
// dropped; showing the tab refreshes at once.
func TestActivityTicks(t *testing.T) {
	a, fake := activityHarness(t, 5*time.Millisecond)
	next := a.Update(result(t, a.Activate()))
	if next == nil || fake.Calls("Activity") != 1 {
		t.Fatalf("no tick scheduled after the first load (calls %d)", fake.Calls("Activity"))
	}
	tick, ok := next().(session.RefreshTick)
	if !ok {
		t.Fatalf("scheduled %T", tick)
	}
	load := a.Update(tick)
	if load == nil {
		t.Fatal("a due tick did not refresh")
	}
	next = a.Update(load())
	tick = next().(session.RefreshTick)
	a.Deactivate()
	if cmd := a.Update(tick); cmd != nil {
		t.Fatal("a hidden tab refreshed on a tick")
	}
	if fake.Calls("Activity") != 2 {
		t.Fatalf("calls %d", fake.Calls("Activity"))
	}
	if cmd := a.Activate(); cmd == nil {
		t.Fatal("showing the tab did not refresh")
	}
}

// A refresh slower than the interval backs off (title and one note); a
// fast one returns to the interval.
func TestActivityBackOff(t *testing.T) {
	a, _ := activityHarness(t, time.Second)
	a.Update(result(t, a.Activate()))
	_, gen := a.listSlot.Start()
	a.Update(activityMsg{gen: gen, took: 1500 * time.Millisecond, sessions: []sqldb.Session{{ID: "1", Duration: time.Second}}})
	a.list.SetSize(120, 20)
	if title := a.listTitle(); !strings.Contains(title, "every 2s (slow)") {
		t.Fatalf("title %q", title)
	}
	if s, _ := a.Status(); !strings.Contains(s, "refreshing every 2s") {
		t.Fatalf("status %q", s)
	}
	_, gen = a.listSlot.Start()
	a.Update(activityMsg{gen: gen, took: 10 * time.Millisecond, sessions: []sqldb.Session{{ID: "1", Duration: time.Second}}})
	if a.refresh.BackedOff() {
		t.Fatal("a fast refresh did not return to the interval")
	}
	if v := ansi.Strip(a.View(120, 20)); !strings.Contains(v, "sessions · 1") {
		t.Fatalf("view:\n%s", v)
	}
}

// A first load that fails schedules no auto-refresh (a failing password
// source would be asked every few seconds); r retries.
func TestActivityFirstLoadFailure(t *testing.T) {
	a, fake := activityHarness(t, 5*time.Millisecond)
	fake.SetErr(errors.New("password authentication failed"))
	if next := a.Update(result(t, a.Activate())); next != nil {
		t.Fatal("scheduled a refresh after a failed first load")
	}
	if s, isErr := a.Status(); !isErr || s != "could not load sessions: password authentication failed" {
		t.Fatalf("status %q", s)
	}
	fake.SetErr(nil)
	cmd, _ := a.Key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	if next := a.Update(result(t, cmd)); next == nil || !a.loaded {
		t.Fatal("r did not load and start the auto-refresh")
	}
}
