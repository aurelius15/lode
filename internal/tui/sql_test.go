package tui

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/exp/golden"
	"github.com/charmbracelet/x/exp/teatest"

	"github.com/aurelius15/lode/internal/backend/sqldb"
	"github.com/aurelius15/lode/internal/backend/sqldb/sqldbtest"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/tui/sqlws"
)

func init() {
	// The side panel loads without the debounce in synchronous tests.
	sqlws.DescribeDelay = 0
}

// fakes opens in-memory SQL backends and remembers them per connection.
type fakes struct {
	mu    sync.Mutex
	setup func(*sqldbtest.Fake)
	byCon map[string][]*sqldbtest.Fake
}

func newFakes(setup func(*sqldbtest.Fake)) *fakes {
	return &fakes{setup: setup, byCon: map[string][]*sqldbtest.Fake{}}
}

func (f *fakes) open(_ context.Context, c config.Connection, _ time.Duration) (sqldb.SQL, error) {
	flavor := sqldb.Postgres
	if c.Type != config.TypePostgres {
		flavor = sqldb.MySQL
	}
	fk := sqldbtest.New(flavor)
	if f.setup != nil {
		f.setup(fk)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.byCon[c.Name] = append(f.byCon[c.Name], fk)
	return fk, nil
}

func (f *fakes) all(name string) []*sqldbtest.Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*sqldbtest.Fake(nil), f.byCon[name]...)
}

// --- golden tests (teatest, 120x30, dark theme) ---

// openOrders opens orders-prod (the first connection), waits for the
// Tables tab and selects public.orders.
func openOrders(t *testing.T) *teatest.TestModel {
	t.Helper()
	tm := newTestModel(t, Options{OpenSQL: newFakes(nil).open})
	waitFor(t, tm, "checked 8")
	tm.Send(tea.KeyMsg{Type: tea.KeyEnter})
	waitFor(t, tm, "public · 5 tables")
	tm.Send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})
	tm.Send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})
	waitFor(t, tm, "REFERENCED BY")
	return tm
}

func TestTablesGolden(t *testing.T) {
	tm := openOrders(t)
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestDataViewGolden(t *testing.T) {
	tm := openOrders(t)
	tm.Send(tea.KeyMsg{Type: tea.KeyEnter})
	waitFor(t, tm, "100 rows")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

// TestDataViewOrderedGolden orders public.orders by its primary key,
// descending: an index serves it, so it runs without asking.
func TestDataViewOrderedGolden(t *testing.T) {
	tm := openOrders(t)
	tm.Send(tea.KeyMsg{Type: tea.KeyEnter})
	waitFor(t, tm, "100 rows")
	tm.Send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("O")})
	waitFor(t, tm, "ordered by id ▼")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

// TestDataViewOrderWarningGolden asks before ordering public.orders by
// created_at, which no index serves.
func TestDataViewOrderWarningGolden(t *testing.T) {
	tm := openOrders(t)
	tm.Send(tea.KeyMsg{Type: tea.KeyEnter})
	waitFor(t, tm, "100 rows")
	for range 4 {
		tm.Send(tea.KeyMsg{Type: tea.KeyRight})
	}
	tm.Send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("O")})
	waitFor(t, tm, "order anyway")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestRecordViewGolden(t *testing.T) {
	tm := openOrders(t)
	tm.Send(tea.KeyMsg{Type: tea.KeyEnter})
	waitFor(t, tm, "100 rows")
	tm.Send(tea.KeyMsg{Type: tea.KeyDown})
	tm.Send(tea.KeyMsg{Type: tea.KeyEnter})
	waitFor(t, tm, "row 2 of 100")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestDDLViewGolden(t *testing.T) {
	tm := openOrders(t)
	tm.Send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("d")})
	waitFor(t, tm, "DDL (reconstructed)")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

// --- behaviour ---

func TestSQLWorkspaceFlow(t *testing.T) {
	m := openByFilter(t, newModel(t, Options{}, 120, 30), "orders-prod")
	m = drive(t, m, keyMsg("j"), keyMsg("j"))
	if v := view(m); !strings.Contains(v, "public.orders") || !strings.Contains(v, "COLUMNS") {
		t.Fatalf("side panel:\n%s", v)
	}
	m = drive(t, m, keyMsg("enter"), keyMsg("n"))
	if v := view(m); !strings.Contains(v, "rows 101–200") {
		t.Fatalf("data view page 2:\n%s", v)
	}
	// Global keys still work inside the data view, and the view survives
	// switching tabs and going home.
	m = drive(t, m, keyMsg("2"))
	if !strings.Contains(view(m), "ctrl+r runs") {
		t.Fatal("2 did not switch to the Query tab")
	}
	// The editor has focus: plain keys are text until esc leaves it.
	m = drive(t, m, keyMsg("esc"), keyMsg("1"), keyMsg("h"), keyMsg("enter"))
	if v := view(m); !strings.Contains(v, "rows 101–200") {
		t.Fatalf("data view state lost:\n%s", v)
	}
	m = drive(t, m, keyMsg("esc"), keyMsg("esc"))
	if m.ActiveWorkspace() != "" {
		t.Fatal("esc from the list should go home")
	}
}

func TestSQLCopy(t *testing.T) {
	var copied []string
	m := newModel(t, Options{Copy: func(s string) error { copied = append(copied, s); return nil }}, 120, 30)
	m = openByFilter(t, m, "orders-prod")
	m = drive(t, m, keyMsg("j"), keyMsg("j"), keyMsg("y"))
	if len(copied) != 1 || copied[0] != "public.orders" {
		t.Fatalf("copied %v", copied)
	}
	if !strings.Contains(view(m), `copied "public.orders"`) {
		t.Fatalf("no confirmation:\n%s", view(m))
	}
	m = drive(t, m, keyMsg("d"), keyMsg("y"))
	if len(copied) != 2 || !strings.Contains(view(m), "copied ") || !strings.Contains(view(m), " characters") {
		t.Fatalf("DDL copy: %v\n%s", len(copied), view(m))
	}
}

func TestQuitClosesBackends(t *testing.T) {
	f := newFakes(nil)
	m := newModel(t, Options{OpenSQL: f.open}, 120, 30)
	m = openByFilter(t, m, "orders-prod")
	m = drive(t, m, keyMsg("h"))
	m = openByFilter(t, m, "billing-dev")
	_, cmd := m.Update(keyMsg("q"))
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("q did not quit")
	}
	for _, name := range []string{"orders-prod", "billing-dev"} {
		fs := f.all(name)
		if len(fs) != 1 || !fs[0].Closed() {
			t.Fatalf("%s backend not closed (%d opened)", name, len(fs))
		}
	}
}

func TestCtrlCCancelsLoadBeforeQuitting(t *testing.T) {
	f := newFakes(func(fk *sqldbtest.Fake) { fk.SetDelay(time.Hour) })
	m := openByFilter(t, newModel(t, Options{OpenSQL: f.open}, 120, 30), "orders-prod")
	if !strings.Contains(view(m), "connecting") {
		t.Fatalf("expected a pending load:\n%s", view(m))
	}
	next, cmd := m.Update(keyMsg("ctrl+c"))
	if cmd != nil {
		t.Fatal("ctrl+c should cancel the load, not quit")
	}
	m = next.(Model)
	if !strings.Contains(view(m), "cancelled") {
		t.Fatalf("no cancel message:\n%s", view(m))
	}
	_, cmd = m.Update(keyMsg("ctrl+c"))
	if cmd == nil {
		t.Fatal("second ctrl+c should quit")
	}
}

func TestReloadResetsOrClosesSQLWorkspaces(t *testing.T) {
	f := newFakes(nil)
	m := newModel(t, Options{OpenSQL: f.open}, 120, 30)
	m = openByFilter(t, m, "orders-prod")
	m = drive(t, m, keyMsg("h"))
	m = openByFilter(t, m, "legacy-db")
	m = drive(t, m, keyMsg("h"))

	// Same file: nothing is reconnected.
	m.opts.Reload = func(string) *config.Config { return loadFixture(t) }
	m = drive(t, m, keyMsg("r"))
	if len(f.all("orders-prod")) != 1 || f.all("orders-prod")[0].Closed() {
		t.Fatal("an unchanged connection was reconnected")
	}
	// Only mcp: changes: the TUI does not use it, nothing is reconnected.
	mcpOnly := loadFixture(t)
	for i := range mcpOnly.Connections {
		mcpOnly.Connections[i].MCP = !mcpOnly.Connections[i].MCP
	}
	m.opts.Reload = func(string) *config.Config { return mcpOnly }
	m = drive(t, m, keyMsg("r"))
	if len(f.all("orders-prod")) != 1 || f.all("orders-prod")[0].Closed() {
		t.Fatal("a change of mcp: alone reconnected a connection")
	}

	// orders-prod changes its URL, legacy-db disappears.
	changed := loadFixture(t)
	c, _ := changed.Lookup("orders-prod")
	c.URL = "postgres://app@localhost:5432/other?sslmode=disable"
	for i, cc := range changed.Connections {
		if cc.Name == "legacy-db" {
			changed.Connections = append(changed.Connections[:i], changed.Connections[i+1:]...)
			break
		}
	}
	m.opts.Reload = func(string) *config.Config { return changed }
	m = drive(t, m, keyMsg("r"))
	if fs := f.all("orders-prod"); !fs[0].Closed() {
		t.Fatal("changed connection's backend not closed")
	}
	if m.Workspace("orders-prod") == nil || m.Workspace("orders-prod").Conn().URL != c.URL {
		t.Fatal("changed connection's workspace should stay with the new config")
	}
	if m.Workspace("legacy-db") != nil || !f.all("legacy-db")[0].Closed() {
		t.Fatal("removed connection's workspace not closed")
	}
	// Opening again reconnects with the new settings.
	m = openByFilter(t, m, "orders-prod")
	if fs := f.all("orders-prod"); len(fs) != 2 || fs[1].Closed() {
		t.Fatalf("expected a fresh backend, have %d", len(fs))
	}
	if !strings.Contains(view(m), "public · 5 tables") {
		t.Fatalf("reset workspace did not load:\n%s", view(m))
	}
}

func TestReloadWithNewTimeoutResets(t *testing.T) {
	f := newFakes(nil)
	m := newModel(t, Options{OpenSQL: f.open}, 120, 30)
	m = drive(t, openByFilter(t, m, "orders-prod"), keyMsg("h"))
	changed := loadFixture(t)
	changed.Defaults.Timeout = 42 * time.Second
	m.opts.Reload = func(string) *config.Config { return changed }
	m = drive(t, m, keyMsg("r"))
	if !f.all("orders-prod")[0].Closed() || m.Workspace("orders-prod") == nil {
		t.Fatal("a new request timeout should reset the open workspace")
	}
}

// M5 review: a default only one kind uses resets only that kind's
// workspaces (kafka_buffer: Kafka; query_row_limit: SQL). Since M7 every
// kind has an auto-refreshing tab, so refresh resets them all.
func TestReloadResetsOnlyAffectedKinds(t *testing.T) {
	f := newFakes(nil)
	kf := newKafkaFakes()
	m := newModel(t, Options{OpenSQL: f.open, OpenKafka: kf.open}, 120, 30)
	m = drive(t, openByFilter(t, m, "orders-prod"), keyMsg("h"))
	m = drive(t, openByFilter(t, m, "events-stage"), keyMsg("h"))

	changed := loadFixture(t)
	changed.Defaults.KafkaBuffer = 42
	m.opts.Reload = func(string) *config.Config { return changed }
	m = drive(t, m, keyMsg("r"))
	if f.all("orders-prod")[0].Closed() {
		t.Fatal("a Kafka-only default reset the SQL workspace")
	}
	if !kf.last(t, "events-stage").Closed() {
		t.Fatal("a new buffer size should reset the Kafka workspace")
	}

	m = drive(t, openByFilter(t, m, "events-stage"), keyMsg("h"))
	rowLimit := loadFixture(t)
	rowLimit.Defaults.KafkaBuffer = changed.Defaults.KafkaBuffer
	rowLimit.Defaults.QueryRowLimit = 7
	m.opts.Reload = func(string) *config.Config { return rowLimit }
	_ = drive(t, m, keyMsg("r"))
	if kf.last(t, "events-stage").Closed() {
		t.Fatal("query_row_limit reset the Kafka workspace")
	}
	if !f.all("orders-prod")[0].Closed() {
		t.Fatal("query_row_limit should reset the SQL workspace")
	}

	m = drive(t, openByFilter(t, m, "orders-prod"), keyMsg("h"))
	m = drive(t, openByFilter(t, m, "events-stage"), keyMsg("h"))
	refresh := loadFixture(t)
	refresh.Defaults.KafkaBuffer, refresh.Defaults.QueryRowLimit = rowLimit.Defaults.KafkaBuffer, rowLimit.Defaults.QueryRowLimit
	refresh.Defaults.Refresh = 7 * time.Second
	m.opts.Reload = func(string) *config.Config { return refresh }
	_ = drive(t, m, keyMsg("r"))
	if !kf.last(t, "events-stage").Closed() || !f.all("orders-prod")[1].Closed() {
		t.Fatal("a new refresh interval should reset SQL and Kafka workspaces")
	}
}

func TestSQLWithoutOpener(t *testing.T) {
	m := newModel(t, Options{OpenSQL: func(context.Context, config.Connection, time.Duration) (sqldb.SQL, error) {
		return nil, context.DeadlineExceeded
	}}, 120, 30)
	m = openByFilter(t, m, "orders-prod")
	if v := view(m); !strings.Contains(v, "could not load tables") || !strings.Contains(v, "deadline exceeded") {
		t.Fatalf("view:\n%s", v)
	}
}
