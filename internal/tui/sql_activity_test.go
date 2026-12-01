package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/exp/golden"
	"github.com/charmbracelet/x/exp/teatest"
	"github.com/muesli/termenv"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/backend/sqldb"
	"github.com/aurelius15/lode/internal/backend/sqldb/sqldbtest"
	"github.com/aurelius15/lode/internal/config"
)

// openExact opens fakes of the connection's own flavour (MariaDB too, where
// fakes.open uses MySQL), so Info shows the engine the header names.
func (f *fakes) openExact(_ context.Context, c config.Connection, _ time.Duration) (sqldb.SQL, error) {
	flavor, err := sqldb.FlavorOf(c.Type)
	if err != nil {
		return nil, err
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

// checkOK answers every check with a reachable server of the connection's
// type, so no "check failed" note reaches the status bar.
func checkOK(_ context.Context, c *config.Connection) backend.Result {
	if r, ok := fakeResults[c.Name]; ok && r.OK {
		return r
	}
	v := map[config.Type]string{config.TypePostgres: "16.4", config.TypeMySQL: "8.4.3", config.TypeMariaDB: "11.4.4"}[c.Type]
	return backend.Result{OK: true, Version: v, Latency: 9 * time.Millisecond}
}

// openSQLTabGolden opens connection name (filtered on the home screen) on
// tab ("3" Activity, "4" Info) with an auto-refresh that never fires.
func openSQLTabGolden(t *testing.T, opts Options, name, tab string, ready ...string) *teatest.TestModel {
	t.Helper()
	opts.Config = slowRefresh(t, opts.Config)
	if opts.OpenSQL == nil {
		opts.OpenSQL = newFakes(nil).openExact
	}
	if opts.Checker == nil {
		opts.Checker = checkOK
	}
	tm := newTestModel(t, opts)
	waitFor(t, tm, "checked")
	tm.Send(keyMsg("/"))
	for _, m := range typeKeys(name) {
		tm.Send(m)
	}
	tm.Send(keyMsg("enter"))
	tm.Send(keyMsg("enter"))
	waitFor(t, tm, "5 tables")
	tm.Send(keyMsg(tab))
	waitForAll(t, tm, ready...)
	return tm
}

func TestSQLActivityGolden(t *testing.T) {
	tm := openSQLTabGolden(t, Options{}, "legacy-db", "3", "sessions · 4 · 3 idle hidden", "QUERY")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestSQLActivityConfirmGolden(t *testing.T) {
	tm := openSQLTabGolden(t, Options{}, "billing-dev", "3", "sessions · 4 · 3 idle hidden")
	sendKeys(tm, "j", "x")
	waitFor(t, tm, "n/esc cancel")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestSQLActivityTypedConfirmGolden(t *testing.T) {
	tm := openSQLTabGolden(t, Options{Config: prodRW(t)}, "billing-prod", "3", "sessions · 4 · 3 idle hidden")
	sendKeys(tm, "X")
	waitFor(t, tm, "type 4250 to terminate")
	tm.Send(paste("42"))
	waitFor(t, tm, "> 42")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestSQLActivityReadOnlyGolden(t *testing.T) {
	tm := openSQLTabGolden(t, Options{}, "orders-prod", "3", "sessions · 4 · 3 idle hidden")
	sendKeys(tm, "X")
	waitFor(t, tm, "terminating sessions is disabled")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestSQLInfoGolden(t *testing.T) {
	tm := openSQLTabGolden(t, Options{}, "orders-prod", "4", "SETTINGS", "statement_timeout")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestMySQLInfoGolden(t *testing.T) {
	tm := openSQLTabGolden(t, Options{}, "local-mysql", "4", "SETTINGS", "sql_mode")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

// --- behaviour (synchronous) ---

// sqlTabModel opens connection name on tab with an hour-long refresh and
// returns the model and its fake backend.
func sqlTabModel(t *testing.T, opts Options, name, tab string, w, h int) (Model, *sqldbtest.Fake) {
	t.Helper()
	opts.Config = slowRefresh(t, opts.Config)
	f := newFakes(nil)
	opts.OpenSQL = f.openExact
	if opts.Checker == nil {
		opts.Checker = checkOK
	}
	m := drive(t, openByFilter(t, newModel(t, opts, w, h), name), keyMsg(tab))
	fks := f.all(name)
	if len(fks) != 1 {
		t.Fatalf("%d backends for %s", len(fks), name)
	}
	return m, fks[0]
}

func TestSQLActivityTab(t *testing.T) {
	var copied string
	m, _ := sqlTabModel(t, Options{Copy: func(s string) error { copied = s; return nil }}, "legacy-db", "3", 120, 30)
	// Busy sessions only, the longest first.
	mustContain(t, m, "list", "sessions · 4 · 3 idle hidden", "duration ▼", "2h05m", "4m12s", "38s", "3.2s",
		"idle in tx", "10.0.4.30", "x cancel query", "X terminate", "a show idle", "y copy query")
	if got := fmt.Sprint(rowOrder(m, "4250", "4242", "4311", "4320")); got != "[4250 4242 4311 4320]" {
		t.Fatalf("order %s", got)
	}
	mustNotContain(t, m, "idle hidden", " 4400 ", " 4401 ", "autovacuum")
	// Side panel: state, wait, transaction, client, the whole query.
	mustContain(t, m, "side panel", "pid 4250 · report", "state active", "tx start 2026-11-30 16:19:39 · 2h05m ago",
		"app metabase", "client 10.0.4.30:41210", "QUERY", "WITH daily AS (", "FROM daily")
	m = drive(t, m, keyMsg("j"))
	mustContain(t, m, "4242", "wait IO: DataFileRead")
	m = drive(t, m, keyMsg("y"))
	if !strings.HasPrefix(copied, "SELECT o.id, o.total") {
		t.Fatalf("copied %q", copied)
	}
	// a shows idle sessions and background processes (unknown duration
	// last), made safe for the terminal.
	m = drive(t, m, keyMsg("a"))
	mustContain(t, m, "a", "sessions · 7 · idle shown", "3d4h", "12m30s", "autovacuum", "a hide idle")
	if got := fmt.Sprint(rowOrder(m, "4401", "4250", "4400", "61")); got != "[4401 4250 4400 61]" {
		t.Fatalf("order with idle %s", got)
	}
	if v := m.View(); strings.Contains(v, "\x1b[2J") {
		t.Fatal("a query's escape sequence reached the screen")
	}
	m = drive(t, m, keyMsg("a"))
	mustNotContain(t, m, "a again", "autovacuum")
	// Sorting by another column.
	m = drive(t, m, keyMsg("<"))
	mustContain(t, m, "sort", "state ▲")
}

// SPEC §6.4: x / X ask first; only a confirmed dialog reaches the backend,
// with the session's id and the right flag, and the tab refreshes.
func TestSQLActivityCancelTerminate(t *testing.T) {
	m, fk := sqlTabModel(t, Options{}, "legacy-db", "3", 120, 30)
	m = drive(t, m, keyMsg("x"))
	mustContain(t, m, "dialog", "Cancel the query of pid 4250?", "user report · db orders · client 10.0.4.30:41210",
		"WITH daily AS (", "… 7 more lines", "y cancel the query", "n/esc cancel")
	m = drive(t, m, keyMsg("enter"), keyMsg("q"), keyMsg("n"))
	mustContain(t, m, "n", "nothing was sent")
	m = drive(t, m, keyMsg("x"), keyMsg("esc"))
	if n := len(fk.CancelCalls()); n != 0 || fk.Calls("Cancel") != 0 {
		t.Fatalf("cancel sent without confirmation: %d", n)
	}
	before := fk.Calls("Activity")
	m = drive(t, m, keyMsg("x"), keyMsg("y"))
	mustContain(t, m, "cancelled", "cancelled the query of 4250")
	if got := fmt.Sprint(fk.CancelCalls()); got != "[{4250 false}]" {
		t.Fatalf("calls %s", got)
	}
	if fk.Calls("Activity") != before+1 {
		t.Fatal("no refresh after cancelling")
	}
	// The cancelled session went idle: hidden now.
	mustContain(t, m, "after cancel", "sessions · 3 · 4 idle hidden")
	// X terminates the selected session.
	m = drive(t, m, keyMsg("X"))
	mustContain(t, m, "terminate dialog", "Terminate session pid 4242?", "rolled back", "y terminate")
	m = drive(t, m, keyMsg("y"))
	mustContain(t, m, "terminated", "terminated session 4242", "sessions · 2 · 4 idle hidden")
	if got := fmt.Sprint(fk.CancelCalls()); got != "[{4250 false} {4242 true}]" {
		t.Fatalf("calls %s", got)
	}
	// A failure says so.
	fk.SetCancelErr(errors.New("must be a superuser to terminate superuser process"))
	m = drive(t, m, keyMsg("X"), keyMsg("y"))
	mustContain(t, m, "failure", "could not terminate session 4311: must be a superuser")
	// ctrl+c closes a dialog without quitting.
	m = drive(t, m, keyMsg("x"), keyMsg("ctrl+c"))
	mustNotContain(t, m, "ctrl+c", "Cancel the query of")
	if len(fk.CancelCalls()) != 3 {
		t.Fatalf("calls %v", fk.CancelCalls())
	}
}

// SPEC §7.2: on a prod connection that is not read-only the session id
// must be typed.
func TestSQLActivityTypedConfirm(t *testing.T) {
	m, fk := sqlTabModel(t, Options{Config: prodRW(t)}, "billing-prod", "3", 120, 30)
	m = drive(t, m, keyMsg("x"))
	mustContain(t, m, "typed", "Cancel the query of pid 4250?", "type 4250 to cancel the query")
	m = drive(t, m, keyMsg("y"), keyMsg("enter"))
	mustContain(t, m, "y is text", "type 4250 exactly")
	m = drive(t, m, keyMsg("esc"))
	if fk.Calls("Cancel") != 0 {
		t.Fatal("sent without the typed id")
	}
	m = drive(t, m, keyMsg("X"), paste("4250"), keyMsg("enter"))
	mustContain(t, m, "terminated", "terminated session 4250")
	if got := fmt.Sprint(fk.CancelCalls()); got != "[{4250 true}]" {
		t.Fatalf("calls %s", got)
	}
}

// SPEC §7.1: no cancel / terminate on read-only connections: not in the
// hints or the help, refused with a note, never sent.
func TestSQLActivityReadOnly(t *testing.T) {
	m, fk := sqlTabModel(t, Options{}, "orders-prod", "3", 120, 30)
	mustContain(t, m, "list", "READ-ONLY", "a show idle")
	mustNotContain(t, m, "hints", "cancel query", "X terminate")
	m = drive(t, m, keyMsg("x"))
	mustContain(t, m, "x", "read-only connection: cancelling queries is disabled (set readonly: false to allow it)")
	m = drive(t, m, keyMsg("X"))
	mustContain(t, m, "X", "read-only connection: terminating sessions is disabled")
	mustNotContain(t, m, "no dialog", "Terminate session")
	m = drive(t, m, keyMsg("?"))
	mustNotContain(t, m, "help", "cancel the running query", "terminate the session")
	mustContain(t, m, "help", "show / hide idle sessions")
	if fk.Calls("Cancel") != 0 {
		t.Fatal("a cancel reached the backend")
	}
}

// A failed refresh keeps the last sessions and says why.
func TestSQLActivityRefreshFailure(t *testing.T) {
	m, fk := sqlTabModel(t, Options{}, "legacy-db", "3", 120, 30)
	fk.SetErr(errors.New("server closed the connection"))
	m = drive(t, m, keyMsg("r"))
	mustContain(t, m, "failed", "refresh failed: server closed the connection", "2h05m", "sessions · 4")
	fk.SetErr(nil)
	m = drive(t, m, keyMsg("r"))
	mustNotContain(t, m, "recovered", "refresh failed")
}

// Leaving the tab stops the auto-refresh; coming back refreshes at once,
// and the idle toggle and selection survive.
func TestSQLActivityRefreshOnShow(t *testing.T) {
	m, fk := sqlTabModel(t, Options{}, "legacy-db", "3", 120, 30)
	m = drive(t, m, keyMsg("a"), keyMsg("j")) // 4250 → 4400
	n := fk.Calls("Activity")
	m = drive(t, m, keyMsg("1"))
	if fk.Calls("Activity") != n {
		t.Fatal("refreshed while hidden")
	}
	m = drive(t, m, keyMsg("3"))
	if fk.Calls("Activity") != n+1 {
		t.Fatalf("Activity calls %d, want %d", fk.Calls("Activity"), n+1)
	}
	mustContain(t, m, "state kept", "idle shown", "pid 4400 · app")
}

func TestSQLInfoTab(t *testing.T) {
	m, fk := sqlTabModel(t, Options{}, "orders-prod", "4", 120, 30)
	mustContain(t, m, "info", "server info · postgres 16.4", "SERVER", "version PostgreSQL 16.4 (Debian",
		"uptime 3d4h", "role primary · 1 replica", "CONNECTIONS", "current 42 of 100", "42%",
		"DATABASES · 4", "orders 12 GB", "SETTINGS", "shared_buffers 4GB", "statement_timeout 30s")
	// A failing section shows its error; the others still render.
	fk.SetInfo(func(in *sqldb.ServerInfo) {
		in.Databases, in.DatabaseCount = nil, 0
		in.DatabasesErr = errors.New("permission denied for database orders")
	})
	m = drive(t, m, keyMsg("r"))
	mustContain(t, m, "failed section", "could not read: permission denied for database orders", "SETTINGS", "42 of 100")
	mustNotContain(t, m, "failed section", "12 GB")
	// A failed reload keeps the page and says so.
	fk.SetErr(errors.New("server closed the connection"))
	m = drive(t, m, keyMsg("r"))
	mustContain(t, m, "reload failed", "refresh failed: server closed the connection", "SETTINGS")
	// Showing the tab again reloads it.
	fk.SetErr(nil)
	n := fk.Calls("Info")
	m = drive(t, m, keyMsg("1"), keyMsg("4"))
	if fk.Calls("Info") != n+1 {
		t.Fatal("showing Info did not reload it")
	}
	mustNotContain(t, m, "reloaded", "refresh failed")
}

func TestSQLInfoFailureAndScroll(t *testing.T) {
	f := newFakes(func(fk *sqldbtest.Fake) { fk.SetErr(errors.New("connection refused")) })
	opts := Options{Config: slowRefresh(t, nil), OpenSQL: f.openExact, Checker: checkOK}
	m := drive(t, openByFilter(t, newModel(t, opts, 80, 24), "orders-prod"), keyMsg("4"))
	mustContain(t, m, "failed", "could not load server info: connection refused")

	m, _ = sqlTabModel(t, Options{}, "local-mysql", "4", 80, 20)
	mustContain(t, m, "scrollable", "lines 1–16 of 20", "SERVER")
	m = drive(t, m, keyMsg("G"))
	mustContain(t, m, "bottom", "sql_mode", "NO_ENGINE_SUBSTITUTION")
	mustNotContain(t, m, "bottom", "SERVER")
	m = drive(t, m, keyMsg("g"))
	mustContain(t, m, "top", "SERVER", "lines 1–16")
}

// TestSQLActivityViewFitsTerminal renders the Activity and Info screens
// with colours at several sizes and checks every line is exactly the
// terminal width.
func TestSQLActivityViewFitsTerminal(t *testing.T) {
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(termenv.Ascii) })

	for _, sz := range [][2]int{{80, 24}, {99, 30}, {120, 30}, {200, 50}} {
		w, h := sz[0], sz[1]
		act, _ := sqlTabModel(t, Options{}, "legacy-db", "3", w, h)
		prod, _ := sqlTabModel(t, Options{Config: prodRW(t)}, "billing-prod", "3", w, h)
		info, _ := sqlTabModel(t, Options{}, "orders-prod", "4", w, h)
		mysqlInfo, _ := sqlTabModel(t, Options{}, "local-mysql", "4", w, h)
		screens := map[string]Model{
			"activity":         act,
			"activity+idle":    drive(t, act, keyMsg("a")),
			"activity+nopanel": drive(t, act, keyMsg("v")),
			"activity+help":    drive(t, act, keyMsg("?")),
			"activity+filter":  drive(t, act, keyMsg("/"), keyMsg("o")),
			"activity+confirm": drive(t, act, keyMsg("x")),
			"activity+typed":   drive(t, prod, keyMsg("X"), paste("42")),
			"info":             info,
			"info+help":        drive(t, info, keyMsg("?")),
			"info+bottom":      drive(t, info, keyMsg("G")),
			"mysql info":       mysqlInfo,
		}
		for name, s := range screens {
			checkFits(t, fmt.Sprintf("%dx%d %s", w, h, name), s, w, h)
		}
	}
}
