package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/exp/golden"
	"github.com/charmbracelet/x/exp/teatest"
	"github.com/muesli/termenv"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/backend/sqldb"
	"github.com/aurelius15/lode/internal/backend/sqldb/sqldbtest"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/history"
)

// fixedNow stamps default export names in tests.
func fixedNow() time.Time { return time.Date(2026, 11, 30, 18, 24, 51, 0, time.UTC) }

// fakeHome is shown as ~ in export paths; nothing is written there.
const fakeHome = "/home/lode-test"

var ctrlR = tea.KeyMsg{Type: tea.KeyCtrlR}

// paste sends text as one bracketed paste (typing it key by key waits for
// a cursor blink command per key).
func paste(s string) tea.Msg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s), Paste: true} }

// prodRW is a config with a prod connection that is not read-only, where
// writes ask for confirmation (SPEC §7.2).
func prodRW(t *testing.T) *config.Config {
	t.Helper()
	cfg := config.Parse("c.yaml", []byte(`connections:
  - name: billing-prod
    type: postgres
    url: postgres://app@localhost:5432/billing?sslmode=disable
    password: env:LODE_BILLING_PASSWORD
    env: prod
    readonly: false
`))
	for _, p := range cfg.Problems {
		if p.Severity == config.SeverityError {
			t.Fatalf("config: %s", p)
		}
	}
	return cfg
}

// --- golden tests (teatest, 120x30, dark theme) ---

func openQueryTab(t *testing.T, opts Options) *teatest.TestModel {
	t.Helper()
	opts.HomeDir, opts.Now = fakeHome, fixedNow
	if opts.OpenSQL == nil {
		opts.OpenSQL = newFakes(nil).open
	}
	tm := newTestModel(t, opts)
	waitFor(t, tm, "checked")
	tm.Send(tea.KeyMsg{Type: tea.KeyEnter})
	waitFor(t, tm, "public · 5 tables")
	tm.Send(keyMsg("2"))
	waitFor(t, tm, "ctrl+r runs")
	return tm
}

func TestQueryGolden(t *testing.T) {
	tm := openQueryTab(t, Options{})
	tm.Type("select *\nfrom orders\nwhere status <> 'cancelled';")
	tm.Send(ctrlR)
	waitFor(t, tm, "250 rows · 38 ms")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestQueryConfirmGolden(t *testing.T) {
	ok := func(context.Context, *config.Connection) backend.Result {
		return backend.Result{OK: true, Version: "16.4", Latency: 9 * time.Millisecond}
	}
	tm := openQueryTab(t, Options{Config: prodRW(t), Checker: ok})
	tm.Type("update orders set status = 'paid' where id = 7")
	tm.Send(ctrlR)
	waitFor(t, tm, "n/esc cancel")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestQueryExportGolden(t *testing.T) {
	tm := openQueryTab(t, Options{})
	tm.Type("select * from users")
	tm.Send(ctrlR)
	waitFor(t, tm, "120 rows")
	tm.Send(tea.KeyMsg{Type: tea.KeyEsc})
	tm.Send(keyMsg("e"))
	waitFor(t, tm, "enter export")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

// --- behaviour ---

func queryModel(t *testing.T, opts Options, name string) Model {
	t.Helper()
	if opts.HomeDir == "" {
		opts.HomeDir = t.TempDir()
	}
	if opts.Now == nil {
		opts.Now = fixedNow
	}
	m := openByFilter(t, newModel(t, opts, 120, 30), name)
	return drive(t, m, keyMsg("2"))
}

func run(t *testing.T, m Model, stmt string) Model {
	t.Helper()
	return drive(t, m, paste(stmt), ctrlR)
}

func TestQueryRunAndBrowse(t *testing.T) {
	var copied []string
	m := queryModel(t, Options{Copy: func(s string) error { copied = append(copied, s); return nil }}, "orders-prod")
	// While the editor has focus, q, ?, h and 1 are text.
	m = drive(t, m, typeKeys("q?h1")...)
	if m.ActiveWorkspace() != "orders-prod" || m.HelpOpen() || m.Workspace("orders-prod").Active() != 1 {
		t.Fatal("plain keys escaped the editor")
	}
	m = drive(t, m, tea.KeyMsg{Type: tea.KeyCtrlU})
	m = run(t, m, "select * from users")
	v := view(m)
	for _, want := range []string{"result · 120 rows · 38 ms", "user1@example.com", "NULL", "120 rows · 38 ms"} {
		if !strings.Contains(v, want) {
			t.Fatalf("result lacks %q:\n%s", want, v)
		}
	}
	// esc: editor → result; enter: record view; y copies.
	m = drive(t, m, keyMsg("esc"), keyMsg("down"), keyMsg("enter"))
	if v := view(m); !strings.Contains(v, "result · row 2 of 120 · id") || !strings.Contains(v, `"plan": "free"`) {
		t.Fatalf("record view:\n%s", v)
	}
	m = drive(t, m, keyMsg("y"), keyMsg("esc"))
	if len(copied) != 1 || copied[0] != "2" {
		t.Fatalf("copied %v", copied)
	}
	// i returns to the editor, which kept the statement.
	m = drive(t, m, keyMsg("i"))
	if !m.Workspace("orders-prod").Capturing() || !strings.Contains(view(m), "select * from users") {
		t.Fatal("i did not return to the editor")
	}
	// The read-only prod connection runs writes without asking; the server
	// refuses them.
	m = drive(t, m, tea.KeyMsg{Type: tea.KeyCtrlU})
	m = run(t, m, "delete from users")
	if v := view(m); strings.Contains(v, "n/esc cancel") || !strings.Contains(v, "3 rows affected") {
		t.Fatalf("read-only connection should not ask:\n%s", v)
	}
}

func TestQueryRowLimitAndAffected(t *testing.T) {
	cfg := loadFixture(t)
	cfg.Defaults.QueryRowLimit = 50
	m := queryModel(t, Options{Config: cfg}, "billing-dev")
	m = run(t, m, "select * from orders")
	if v := view(m); !strings.Contains(v, "showing first 50 rows") || !strings.Contains(v, "result · first 50 rows") {
		t.Fatalf("limit:\n%s", v)
	}
	m = drive(t, m, tea.KeyMsg{Type: tea.KeyCtrlU})
	m = run(t, m, "update orders set status = 'x'")
	if v := view(m); !strings.Contains(v, "result · 3 rows affected") {
		t.Fatalf("affected:\n%s", v)
	}
	m = drive(t, m, keyMsg("esc"), keyMsg("e"))
	if !strings.Contains(view(m), "no rows to export") {
		t.Fatalf("export without rows:\n%s", view(m))
	}
}

func TestQueryProdConfirm(t *testing.T) {
	f := newFakes(nil)
	m := queryModel(t, Options{Config: prodRW(t), OpenSQL: f.open}, "billing-prod")
	queries := func() []string { return f.all("billing-prod")[0].Queries() }
	m = run(t, m, "select 1")
	if len(queries()) != 1 || strings.Contains(view(m), "n/esc cancel") {
		t.Fatal("a SELECT should run without asking")
	}
	m = drive(t, m, tea.KeyMsg{Type: tea.KeyCtrlU})
	m = run(t, m, "delete from orders")
	if v := view(m); !strings.Contains(v, "Run on billing-prod (PROD)?") || !strings.Contains(v, "delete from orders") {
		t.Fatalf("no confirmation:\n%s", v)
	}
	// q and enter do nothing in the dialog; n cancels.
	m = drive(t, m, keyMsg("q"), keyMsg("enter"), keyMsg("n"))
	if len(queries()) != 1 || !strings.Contains(view(m), "not run") || m.ActiveWorkspace() == "" {
		t.Fatalf("n should not run: %v", queries())
	}
	// ctrl+c closes the dialog without quitting.
	m = drive(t, m, ctrlR)
	next, cmd := m.Update(keyMsg("ctrl+c"))
	m = next.(Model)
	if cmd != nil || strings.Contains(view(m), "n/esc cancel") {
		t.Fatal("ctrl+c should close the dialog")
	}
	m = drive(t, m, ctrlR, keyMsg("y"))
	if q := queries(); len(q) != 2 || q[1] != "delete from orders" {
		t.Fatalf("y should run: %v", q)
	}
	if !strings.Contains(view(m), "3 rows affected") {
		t.Fatalf("result:\n%s", view(m))
	}
	// M7 follow-up: a SELECT calling a built-in with side effects asks
	// too.
	m = drive(t, m, keyMsg("i"), tea.KeyMsg{Type: tea.KeyCtrlU})
	m = run(t, m, "select nextval('orders_id_seq')")
	if v := view(m); !strings.Contains(v, "Run on billing-prod (PROD)?") || !strings.Contains(v, "select nextval") || len(queries()) != 2 {
		t.Fatalf("nextval ran without asking:\n%s", v)
	}
}

func TestQueryReadOnlyError(t *testing.T) {
	f := newFakes(func(fk *sqldbtest.Fake) {
		fk.SetQuery(func(string, int) (*sqldb.QueryResult, error) {
			return nil, errors.New("ERROR: cannot execute DELETE in a read-only transaction (SQLSTATE 25006)")
		})
	})
	m := queryModel(t, Options{OpenSQL: f.open}, "orders-prod")
	m = run(t, m, "delete from orders")
	v := view(m)
	for _, want := range []string{"result · error", "cannot execute DELETE in a read-only transaction", "the connection is read-only", "This connection is read-only (env: prod)"} {
		if !strings.Contains(v, want) {
			t.Fatalf("lacks %q:\n%s", want, v)
		}
	}
}

func TestQueryCancel(t *testing.T) {
	f := newFakes(func(fk *sqldbtest.Fake) { fk.SetDelay(time.Hour) })
	m := queryModel(t, Options{OpenSQL: f.open}, "billing-dev")
	m = run(t, m, "select sleep(30)")
	if v := view(m); !strings.Contains(v, "running") || !strings.Contains(v, "ctrl+c cancels") {
		t.Fatalf("not running:\n%s", v)
	}
	next, cmd := m.Update(keyMsg("ctrl+c"))
	if cmd != nil {
		t.Fatal("ctrl+c should cancel the statement, not quit")
	}
	m = next.(Model)
	if v := view(m); !strings.Contains(v, "result · cancelled") {
		t.Fatalf("not cancelled:\n%s", v)
	}
	if _, cmd := m.Update(keyMsg("ctrl+c")); cmd == nil {
		t.Fatal("ctrl+c with nothing running should quit")
	}
}

func TestQueryHistoryPersists(t *testing.T) {
	// Every run saves the history file in a command; the default
	// cmdTimeout drops one that the race detector on a busy runner slows
	// past 30 ms, so the file was read before the save and the late save
	// raced the TempDir cleanup. Wait for the saves.
	old := cmdTimeout
	cmdTimeout = 5 * time.Second
	t.Cleanup(func() { cmdTimeout = old })
	state := t.TempDir()
	m := queryModel(t, Options{StateDir: state}, "billing-dev")
	m = run(t, m, "select 1")
	m = drive(t, m, tea.KeyMsg{Type: tea.KeyCtrlU})
	m = run(t, m, "select *\nfrom users")
	m = drive(t, m, tea.KeyMsg{Type: tea.KeyCtrlU})
	m = run(t, m, "alter user app password 'hunter2'")
	path := filepath.Join(state, "history", "billing-dev.sql")
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("history file: %v %v", fi, err)
	}
	if di, _ := os.Stat(filepath.Dir(path)); di.Mode().Perm() != 0o700 {
		t.Fatalf("history dir mode %v", di.Mode())
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), "hunter2") || !strings.Contains(string(data), "select *\nfrom users") {
		t.Fatalf("history file:\n%s", data)
	}
	// ctrl+p walks back from the newest, ctrl+n forward to the draft.
	m = drive(t, m, tea.KeyMsg{Type: tea.KeyCtrlU}, keyMsg("d"), tea.KeyMsg{Type: tea.KeyCtrlP})
	if !strings.Contains(view(m), "hunter2") {
		t.Fatal("the password statement stays in memory for this session")
	}
	m = drive(t, m, tea.KeyMsg{Type: tea.KeyCtrlP}, tea.KeyMsg{Type: tea.KeyCtrlP})
	if !strings.Contains(view(m), "select 1") {
		t.Fatalf("ctrl+p ctrl+p ctrl+p:\n%s", view(m))
	}
	m = drive(t, m, tea.KeyMsg{Type: tea.KeyCtrlN}, tea.KeyMsg{Type: tea.KeyCtrlN}, tea.KeyMsg{Type: tea.KeyCtrlN})
	if v := view(m); strings.Contains(v, "hunter2") || strings.Contains(v, "select 1") {
		t.Fatalf("ctrl+n back to the draft:\n%s", v)
	}

	// Next run of lode: the history is read from the file.
	m2 := queryModel(t, Options{StateDir: state}, "billing-dev")
	m2 = drive(t, m2, tea.KeyMsg{Type: tea.KeyCtrlP})
	if !strings.Contains(view(m2), "from users") {
		t.Fatalf("history not loaded:\n%s", view(m2))
	}
	entries, _ := history.NewStore(filepath.Join(state, "history"), "sql").Load("billing-dev")
	if len(entries) != 2 {
		t.Fatalf("entries = %q", entries)
	}
}

func TestQueryExport(t *testing.T) {
	home := t.TempDir()
	m := queryModel(t, Options{HomeDir: home}, "billing-dev")
	m = run(t, m, "select * from users")
	m = drive(t, m, keyMsg("esc"), keyMsg("e"))
	if !strings.Contains(view(m), "~/Downloads/billing-dev-20261130-182451.csv") {
		t.Fatalf("default path:\n%s", view(m))
	}
	m = drive(t, m, keyMsg("enter"))
	csv := filepath.Join(home, "Downloads", "billing-dev-20261130-182451.csv")
	if !strings.Contains(view(m), "exported 120 rows to ~/Downloads/billing-dev-20261130-182451.csv") {
		t.Fatalf("status:\n%s", view(m))
	}
	fi, err := os.Stat(csv)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("csv file: %v %v", fi, err)
	}
	data, _ := os.ReadFile(csv)
	if lines := strings.Split(strings.TrimSpace(string(data)), "\n"); len(lines) != 121 || lines[0] != "id,email,name,profile,avatar" {
		t.Fatalf("csv:\n%.300s", data)
	}
	// The same name again is refused, not overwritten.
	m = drive(t, m, keyMsg("e"), keyMsg("enter"))
	if !strings.Contains(view(m), "already exists: ~/Downloads/billing-dev-20261130-182451.csv") {
		t.Fatalf("overwrite:\n%s", view(m))
	}
	// E: JSON lines to a typed path.
	m = drive(t, m, keyMsg("E"), tea.KeyMsg{Type: tea.KeyCtrlU})
	m = drive(t, m, paste("~/out/users.jsonl"))
	m = drive(t, m, keyMsg("enter"))
	data, err = os.ReadFile(filepath.Join(home, "out", "users.jsonl"))
	if err != nil || !strings.HasPrefix(string(data), `{"id":1,"email":"user1@example.com","name":"User 1","profile":{"plan":"free"`) {
		t.Fatalf("jsonl: %v\n%.300s", err, data)
	}
	// esc cancels the prompt.
	m = drive(t, m, keyMsg("e"), keyMsg("esc"))
	if !strings.Contains(view(m), "export cancelled") {
		t.Fatalf("esc:\n%s", view(m))
	}
}

// TestQueryExportFormatChoice: tab in the export dialog cycles CSV → JSON
// lines → JSON, the default name's extension follows, and e starts at the
// format of the last export.
func TestQueryExportFormatChoice(t *testing.T) {
	home := t.TempDir()
	m := queryModel(t, Options{HomeDir: home}, "billing-dev")
	m = run(t, m, "select * from users")
	m = drive(t, m, keyMsg("esc"), keyMsg("e"))
	if v := view(m); !strings.Contains(v, "format  ◂ CSV ▸") || !strings.Contains(v, "tab format") {
		t.Fatalf("dialog:\n%s", v)
	}
	tab := tea.KeyMsg{Type: tea.KeyTab}
	m = drive(t, m, tab)
	if v := view(m); !strings.Contains(v, "◂ JSON lines ▸") || !strings.Contains(v, "billing-dev-20261130-182451.jsonl") {
		t.Fatalf("tab once:\n%s", v)
	}
	m = drive(t, m, tab)
	if v := view(m); !strings.Contains(v, "◂ JSON ▸") || !strings.Contains(v, "billing-dev-20261130-182451.json ") {
		t.Fatalf("tab twice:\n%s", v)
	}
	m = drive(t, m, keyMsg("enter"))
	if v := view(m); !strings.Contains(v, "exported 120 rows to ~/Downloads/billing-dev-20261130-182451.json") {
		t.Fatalf("status:\n%s", v)
	}
	data, err := os.ReadFile(filepath.Join(home, "Downloads", "billing-dev-20261130-182451.json"))
	if err != nil || !json.Valid(data) || !strings.HasPrefix(string(data), "[\n  {\n    \"id\": 1,\n    \"email\": \"user1@example.com\"") {
		t.Fatalf("json: %v\n%.300s", err, data)
	}
	var rows []map[string]any
	if err := json.Unmarshal(data, &rows); err != nil || len(rows) != 120 {
		t.Fatalf("rows: %v %d", err, len(rows))
	}
	// e now starts at JSON; a typed name keeps its extension when the
	// format changes.
	m = drive(t, m, keyMsg("e"))
	if v := view(m); !strings.Contains(v, "◂ JSON ▸") {
		t.Fatalf("remembered format:\n%s", v)
	}
	m = drive(t, m, tea.KeyMsg{Type: tea.KeyCtrlU}, paste("~/out/users.txt"), tea.KeyMsg{Type: tea.KeyShiftTab})
	if v := view(m); !strings.Contains(v, "◂ JSON lines ▸") || !strings.Contains(v, "~/out/users.txt") {
		t.Fatalf("typed name:\n%s", v)
	}
	m = drive(t, m, keyMsg("enter"))
	data, err = os.ReadFile(filepath.Join(home, "out", "users.txt"))
	if err != nil || !strings.HasPrefix(string(data), `{"id":1,"email":"user1@example.com"`) {
		t.Fatalf("jsonl: %v\n%.300s", err, data)
	}
	// A cancelled dialog does not change the remembered format.
	m = drive(t, m, keyMsg("e"), tab, keyMsg("esc"), keyMsg("e"))
	if v := view(m); !strings.Contains(v, "◂ JSON lines ▸") {
		t.Fatalf("after cancel:\n%s", v)
	}
}

// TestQueryExportCopy: ctrl+y in the export dialog copies the result in
// the chosen format instead of writing a file, and the format is
// remembered like an export's.
func TestQueryExportCopy(t *testing.T) {
	home := t.TempDir()
	var copied []string
	m := queryModel(t, Options{HomeDir: home, Copy: func(s string) error { copied = append(copied, s); return nil }}, "billing-dev")
	m = run(t, m, "select * from users")
	m = drive(t, m, keyMsg("esc"), keyMsg("e"))
	if v := view(m); !strings.Contains(v, "enter export · ctrl+y copy · esc cancel") {
		t.Fatalf("dialog:\n%s", v)
	}
	ctrlY := tea.KeyMsg{Type: tea.KeyCtrlY}
	m = drive(t, m, ctrlY)
	if len(copied) != 1 {
		t.Fatalf("copied %d texts", len(copied))
	}
	if lines := strings.Split(strings.TrimSuffix(copied[0], "\n"), "\n"); len(lines) != 121 || lines[0] != "id,email,name,profile,avatar" {
		t.Fatalf("csv:\n%.300s", copied[0])
	}
	if v := view(m); !strings.Contains(v, "copied 120 rows as CSV") || strings.Contains(v, "Export result") {
		t.Fatalf("status:\n%s", v)
	}
	if _, err := os.Stat(filepath.Join(home, "Downloads")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a copy wrote to Downloads: %v", err)
	}
	// The path does not matter, even empty; the chosen format does.
	m = drive(t, m, keyMsg("e"), tea.KeyMsg{Type: tea.KeyTab}, tea.KeyMsg{Type: tea.KeyTab}, tea.KeyMsg{Type: tea.KeyCtrlU}, ctrlY)
	var rows []map[string]any
	if len(copied) != 2 || json.Unmarshal([]byte(copied[1]), &rows) != nil || len(rows) != 120 {
		t.Fatalf("json: %d rows\n%.300s", len(rows), copied[len(copied)-1])
	}
	if v := view(m); !strings.Contains(v, "copied 120 rows as JSON") {
		t.Fatalf("status:\n%s", v)
	}
	if m = drive(t, m, keyMsg("e")); !strings.Contains(view(m), "◂ JSON ▸") {
		t.Fatalf("remembered format:\n%s", view(m))
	}
	// A failed copy says so.
	fail := queryModel(t, Options{HomeDir: home, Copy: func(string) error { return errors.New("no clipboard") }}, "billing-dev")
	fail = run(t, fail, "select * from users")
	fail = drive(t, fail, keyMsg("esc"), keyMsg("E"), ctrlY)
	if v := view(fail); !strings.Contains(v, "copy failed: no clipboard") {
		t.Fatalf("failed copy:\n%s", v)
	}
}

// TestQueryViewFitsTerminal extends TestViewFitsTerminal to the Query tab:
// every state renders exactly the terminal size, with colours on. States
// are checked as they are reached because workspaces are shared between
// copies of the model.
func TestQueryViewFitsTerminal(t *testing.T) {
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(termenv.Ascii) })
	for _, sz := range [][2]int{{80, 24}, {99, 30}, {120, 30}, {200, 50}, {60, 10}} {
		w, h := sz[0], sz[1]
		check := func(name string, m Model) Model {
			t.Helper()
			checkFits(t, fmt.Sprintf("%dx%d %s", w, h, name), m, w, h)
			return m
		}
		opts := Options{HomeDir: t.TempDir(), Now: fixedNow}
		m := openByFilter(t, newModel(t, opts, w, h), "orders-prod")
		m = check("query", drive(t, m, keyMsg("2")))
		m = check("query+text", drive(t, m, paste(strings.Repeat("select * from orders where status = 'paid'\n", 20))))
		m = check("query+result", drive(t, m, ctrlR))
		m = check("query+grid", drive(t, m, keyMsg("esc"), tea.KeyMsg{Type: tea.KeyRight}, tea.KeyMsg{Type: tea.KeyRight}))
		m = check("query+help", drive(t, m, keyMsg("?")))
		m = check("query+record", drive(t, m, keyMsg("esc"), keyMsg("enter")))
		m = check("query+export", drive(t, m, keyMsg("esc"), keyMsg("E")))
		m = check("query+affected", drive(t, m, keyMsg("esc"), keyMsg("i"), tea.KeyMsg{Type: tea.KeyCtrlU}, keyMsg("delete from t"), ctrlR))
		check("query+editor again", drive(t, m, keyMsg("esc"), keyMsg("i")))

		p := queryModel(t, Options{Config: prodRW(t), HomeDir: t.TempDir()}, "billing-prod")
		p = drive(t, p, tea.WindowSizeMsg{Width: w, Height: h})
		check("query+confirm", drive(t, p, paste("drop table orders"), ctrlR))

		e := queryModel(t, Options{OpenSQL: newFakes(func(fk *sqldbtest.Fake) {
			fk.SetQuery(func(string, int) (*sqldb.QueryResult, error) {
				return nil, errors.New(strings.Repeat("ERROR: cannot execute DELETE in a read-only transaction (SQLSTATE 25006)\n", 3))
			})
		}).open}, "orders-prod")
		e = drive(t, e, tea.WindowSizeMsg{Width: w, Height: h})
		check("query+error", run(t, e, "delete from orders"))
	}
}

// Review finding: enter on a result with columns but no rows crashed.
func TestQueryEmptyResultRecord(t *testing.T) {
	f := newFakes(func(fk *sqldbtest.Fake) {
		fk.SetQuery(func(string, int) (*sqldb.QueryResult, error) {
			return &sqldb.QueryResult{ResultSet: sqldb.ResultSet{Fields: []sqldb.Field{{Name: "id", Type: "INT8"}}}, RowsAffected: -1}, nil
		})
	})
	m := queryModel(t, Options{OpenSQL: f.open}, "orders-prod")
	m = run(t, m, "select id from orders where false")
	m = drive(t, m, keyMsg("esc"), keyMsg("enter"), keyMsg("y"))
	if v := view(m); !strings.Contains(v, "result · 0 rows") || !strings.Contains(v, "(no rows)") {
		t.Fatalf("view:\n%s", v)
	}
}

// Review finding: after ctrl+c the previous run's rows stayed usable
// (export wrote them as if they were the cancelled query's).
func TestQueryCancelDropsPreviousResult(t *testing.T) {
	f := newFakes(nil)
	m := queryModel(t, Options{OpenSQL: f.open}, "billing-dev")
	m = run(t, m, "select * from users")
	f.all("billing-dev")[0].SetDelay(time.Hour)
	m = drive(t, m, tea.KeyMsg{Type: tea.KeyCtrlU})
	m = run(t, m, "select * from orders")
	next, _ := m.Update(keyMsg("ctrl+c"))
	m = drive(t, next.(Model), keyMsg("esc"), keyMsg("e"))
	if v := view(m); !strings.Contains(v, "no rows to export") || strings.Contains(v, "Export result") {
		t.Fatalf("export after cancel:\n%s", v)
	}
}

// Review finding: a history file that could not be read was overwritten
// with this session's statements.
func TestQueryHistoryUnreadableNotOverwritten(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads files regardless of mode")
	}
	state := t.TempDir()
	dir := filepath.Join(state, "history")
	path := filepath.Join(dir, "billing-dev.sql")
	if err := history.NewStore(dir, "sql").Save("billing-dev", 1, []string{"select 'kept'"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	m := queryModel(t, Options{StateDir: state}, "billing-dev")
	if !strings.Contains(view(m), "history not loaded") {
		t.Fatalf("no note:\n%s", view(m))
	}
	_ = run(t, m, "select 1")
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := history.NewStore(dir, "sql").Load("billing-dev")
	if err != nil || len(entries) != 1 || entries[0] != "select 'kept'" {
		t.Fatalf("history file changed: %q %v", entries, err)
	}
}

func TestQueryOpenerFailure(t *testing.T) {
	m := queryModel(t, Options{OpenSQL: func(context.Context, config.Connection, time.Duration) (sqldb.SQL, error) {
		return nil, errors.New("password: env:LODE_ORDERS_PASSWORD is not set")
	}}, "orders-prod")
	m = run(t, m, "select 1")
	if v := view(m); !strings.Contains(v, "env:LODE_ORDERS_PASSWORD is not set") {
		t.Fatalf("view:\n%s", v)
	}
}
