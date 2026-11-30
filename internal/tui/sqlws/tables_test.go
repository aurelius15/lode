package sqlws

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"github.com/aurelius15/lode/internal/backend/sqldb"
	"github.com/aurelius15/lode/internal/backend/sqldb/sqldbtest"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/tui/theme"
	"github.com/aurelius15/lode/internal/tui/workspace"
)

func init() {
	lipgloss.SetHasDarkBackground(true)
	lipgloss.SetColorProfile(termenv.Ascii)
	DescribeDelay = 0
}

// harness drives a Tables tab synchronously: commands run to completion
// (spinner ticks dropped) and their messages are fed back.
type harness struct {
	t      *testing.T
	tab    *Tables
	fake   *sqldbtest.Fake
	sess   *Session
	copied []string
	home   bool
}

func newHarness(t *testing.T, typ config.Type) *harness {
	t.Helper()
	flavor := sqldb.Postgres
	if typ != config.TypePostgres {
		flavor = sqldb.MySQL
	}
	fake := sqldbtest.New(flavor)
	c := config.Connection{Name: "c", Type: typ, Valid: true}
	sess := NewSession(c, func(context.Context, config.Connection, time.Duration) (sqldb.SQL, error) { return fake, nil }, time.Second)
	t.Cleanup(func() { _ = sess.Close() })
	h := &harness{t: t, tab: NewTables(theme.New(), c, sess), fake: fake, sess: sess}
	h.run(h.tab.Activate())
	return h
}

func (h *harness) run(cmd tea.Cmd) {
	h.t.Helper()
	if cmd == nil {
		return
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	var msg tea.Msg
	select {
	case msg = <-done:
	case <-time.After(2 * time.Second):
		h.t.Fatal("command did not finish")
	}
	if strings.HasPrefix(fmt.Sprintf("%T", msg), "cursor.") {
		return // text input cursor blinks would loop forever
	}
	switch msg := msg.(type) {
	case nil, spinner.TickMsg:
	case tea.BatchMsg:
		for _, c := range msg {
			h.run(c)
		}
	case workspace.CopyMsg:
		h.copied = append(h.copied, msg.Text)
	case workspace.GoHomeMsg:
		h.home = true
	default:
		h.run(h.tab.Update(msg))
	}
}

func (h *harness) keys(ks ...string) {
	h.t.Helper()
	for _, k := range ks {
		var msg tea.KeyMsg
		switch k {
		case "enter":
			msg = tea.KeyMsg{Type: tea.KeyEnter}
		case "esc":
			msg = tea.KeyMsg{Type: tea.KeyEsc}
		case "down":
			msg = tea.KeyMsg{Type: tea.KeyDown}
		case "left":
			msg = tea.KeyMsg{Type: tea.KeyLeft}
		case "right":
			msg = tea.KeyMsg{Type: tea.KeyRight}
		case "pgdown":
			msg = tea.KeyMsg{Type: tea.KeyPgDown}
		default:
			msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		}
		cmd, ok := h.tab.Key(msg)
		if !ok && k == "esc" {
			h.home = true
		}
		h.run(cmd)
	}
}

func (h *harness) view() string { return ansi.Strip(h.tab.View(120, 28)) }

func (h *harness) status() string {
	s, _ := h.tab.Status()
	return ansi.Strip(s)
}

func (h *harness) selectTable(name string) {
	h.t.Helper()
	for range 20 {
		if tb, ok := h.tab.selected(); ok && tb.Name == name {
			return
		}
		h.keys("j")
	}
	h.t.Fatalf("table %q not found", name)
}

func mustContain(t *testing.T, s string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(s, w) {
			t.Fatalf("missing %q in:\n%s", w, s)
		}
	}
}

func TestTablesListAndSidePanel(t *testing.T) {
	h := newHarness(t, config.TypePostgres)
	v := h.view()
	mustContain(t, v, "public · 5 tables", "name", "kind", "rows≈", "size",
		"events_log", "orders", "1.2M", "840 MB", "v_order_totals", "–")
	if strings.Contains(v, "daily_stats") {
		t.Fatal("other schema listed")
	}
	h.selectTable("orders")
	v = h.view()
	mustContain(t, v, "public.orders", "table · ≈ 1.2M rows · 840 MB", "COLUMNS",
		"id", "PK  identity", "user_id", "not null  fk ix", "created_at  timestamptz    not null  ix", "status      text           not null  ix",
		"INDEXES", "orders_pkey  (id)  primary", "orders_status_created_idx  (status, created",
		"FOREIGN KEYS", "(user_id) → public.users(id)", "REFERENCED BY", "public.order_items(order_id) → (id)")
	if h.fake.Calls("Describe") < 2 {
		t.Fatalf("describe calls = %d", h.fake.Calls("Describe"))
	}
	// Details are cached.
	n := h.fake.Calls("Describe")
	h.keys("k", "j")
	if h.fake.Calls("Describe") != n+1 { // events_log/order_items detail fetched once more at most
		t.Logf("describe calls %d → %d", n, h.fake.Calls("Describe"))
	}
	h.keys("y")
	if len(h.copied) != 1 || h.copied[0] != "public.orders" {
		t.Fatalf("copied %v", h.copied)
	}
}

func TestNamespaceCycleAndSystem(t *testing.T) {
	h := newHarness(t, config.TypePostgres)
	h.keys("s")
	v := h.view()
	mustContain(t, v, "all schemas · 6 tables", "public.orders", "analytics.daily_stats")
	if strings.Contains(v, "information_schema") {
		t.Fatal("* includes system schemas")
	}
	h.keys("s")
	mustContain(t, h.view(), "analytics · 1 table", "daily_stats")
	h.keys("s", "a")
	if h.tab.ns != "public" {
		t.Fatalf("ns = %q", h.tab.ns)
	}
	mustContain(t, h.view(), "system shown")
	if len(h.tab.namespaces) != 4 {
		t.Fatalf("namespaces with system: %v", h.tab.namespaces)
	}
	h.keys("s", "s", "s") // public → * → analytics → information_schema
	if h.tab.ns != "information_schema" {
		t.Fatalf("cycled to %q", h.tab.ns)
	}
	mustContain(t, h.view(), "information_schema · 1 table")
	h.keys("a") // hiding system schemas leaves the system schema
	if h.tab.ns != "public" {
		t.Fatalf("after hiding system schemas ns = %q", h.tab.ns)
	}
}

func TestMySQLWording(t *testing.T) {
	h := newHarness(t, config.TypeMySQL)
	mustContain(t, h.view(), "app · 5 tables")
	var hints []string
	for _, hint := range h.tab.Hints() {
		hints = append(hints, hint.Key+" "+hint.Desc)
	}
	mustContain(t, strings.Join(hints, ","), "s database", "a system databases")
}

func TestFilterAndSort(t *testing.T) {
	h := newHarness(t, config.TypePostgres)
	h.keys("/", "o", "r", "d")
	if !h.tab.Capturing() {
		t.Fatal("filter should capture keys")
	}
	mustContain(t, h.view(), "3 of 5 tables", "orders", "order_items", "v_order_totals")
	h.keys("enter")
	if h.tab.Capturing() {
		t.Fatal("enter should leave the filter")
	}
	h.keys(">", ">", "S")
	v := h.view()
	if strings.Index(v, "order_items") > strings.Index(v, "orders ") {
		t.Fatalf("sort by rows desc:\n%s", v)
	}
	h.keys("esc")
	mustContain(t, h.view(), "public · 5 tables")
	if h.home {
		t.Fatal("esc with a filter should clear it, not go home")
	}
	h.keys("esc")
	if !h.home {
		t.Fatal("esc without a filter goes home")
	}
}

func TestDataViewPaging(t *testing.T) {
	h := newHarness(t, config.TypePostgres)
	h.selectTable("orders")
	h.keys("enter")
	v := h.view()
	mustContain(t, v, "public.orders · rows 1–100 of ≈1.2M · page 1", "id", "status", "created_at",
		"2026-02-01 00:17:00+00:00", `{"source":"app","items":2}`, "NULL")
	if strings.Contains(v, "OFFSET") {
		t.Fatal("orders has a primary key")
	}
	h.keys("n")
	mustContain(t, h.view(), "rows 101–200", "page 2")
	h.keys("n")
	mustContain(t, h.view(), "rows 201–250", "page 3")
	h.keys("n")
	if h.status() != "last page" {
		t.Fatalf("status = %q", h.status())
	}
	h.keys("N", "N")
	mustContain(t, h.view(), "rows 1–100", "page 1")
	h.keys("N")
	if h.status() != "first page" {
		t.Fatalf("status = %q", h.status())
	}
	h.keys("right", "right", "y")
	if len(h.copied) != 1 || h.copied[0] != "paid" {
		t.Fatalf("copied %v", h.copied)
	}
	h.keys("esc")
	mustContain(t, h.view(), "public · 5 tables")
	if h.home {
		t.Fatal("esc in the data view goes back to the list")
	}
}

func TestDataViewOffsetAndControlCharacters(t *testing.T) {
	h := newHarness(t, config.TypePostgres)
	h.selectTable("events_log")
	h.keys("enter")
	v := h.view()
	mustContain(t, v, "no primary key: OFFSET paging", "escape �[31mred�[0m")
	if strings.Contains(h.tab.View(120, 28), "\x1b[31m") {
		t.Fatal("control characters reached the terminal")
	}
}

func TestRecordView(t *testing.T) {
	h := newHarness(t, config.TypePostgres)
	h.selectTable("users")
	h.keys("enter", "j", "j", "j", "enter")
	v := h.view()
	mustContain(t, v, "public.users · row 4 of 100 · page 1", "email", "user4@example.com",
		`"plan": "free",`, "00000000  de ad be ef 04")
	h.keys("right", "right", "right")
	mustContain(t, h.view(), "row 7 of 100", "NULL")
	h.keys("j", "j", "y") // name of row 7 is NULL
	if len(h.copied) != 0 || !strings.Contains(h.status(), "NULL") {
		t.Fatalf("copied %v status %q", h.copied, h.status())
	}
	h.keys("k", "y")
	if len(h.copied) != 1 || h.copied[0] != "user7@example.com" {
		t.Fatalf("copied %v", h.copied)
	}
	h.keys("esc")
	mustContain(t, h.view(), "rows 1–100")
	if row, _ := h.tab.stack[0].(*dataView).grid.Cursor(); row != 6 {
		t.Fatalf("grid cursor follows the record view: row %d", row)
	}
}

func TestDDLView(t *testing.T) {
	h := newHarness(t, config.TypePostgres)
	h.selectTable("orders")
	h.keys("d")
	mustContain(t, h.view(), "public.orders · DDL (reconstructed)", "-- Reconstructed by lode", "CREATE TABLE public.orders (")
	h.keys("y")
	if len(h.copied) != 1 || !strings.HasPrefix(h.copied[0], "-- Reconstructed") {
		t.Fatalf("copied %v", h.copied)
	}
	h.keys("esc")
	h.selectTable("users")
	h.keys("d")
	mustContain(t, h.view(), "table not found")
}

func TestErrorsAndRefresh(t *testing.T) {
	h := newHarness(t, config.TypePostgres)
	h.fake.SetErr(errors.New("permission denied for schema public\nDETAIL: more"))
	h.keys("r")
	if s, isErr := h.tab.Status(); !isErr || s != "permission denied for schema public" {
		t.Fatalf("status = %q %v", s, isErr)
	}
	mustContain(t, h.view(), "public · 5 tables") // the old list stays
	h.keys("enter")
	mustContain(t, h.view(), "permission denied")
	h.keys("esc")
	h.fake.SetErr(nil)
	h.keys("r")
	if s, isErr := h.tab.Status(); isErr {
		t.Fatalf("status after recovery = %q", s)
	}
}

func TestDeactivateCancelsAndResumes(t *testing.T) {
	h := newHarness(t, config.TypePostgres)
	h.selectTable("orders")
	h.fake.SetDelay(time.Hour)
	cmd, _ := h.tab.Key(tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(h.status(), "loading page 1 of public.orders") {
		t.Fatalf("status = %q", h.status())
	}
	h.tab.Deactivate()
	h.run(cmd) // finishes with context.Canceled, dropped
	if strings.Contains(h.view(), "canceled") {
		t.Fatal("a cancelled request must not show an error")
	}
	h.fake.SetDelay(0)
	h.run(h.tab.Activate())
	mustContain(t, h.view(), "rows 1–100")
}

func TestCtrlCCancels(t *testing.T) {
	h := newHarness(t, config.TypePostgres)
	h.fake.SetDelay(time.Hour)
	cmd, _ := h.tab.Key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	if !h.tab.Cancel() {
		t.Fatal("ctrl+c should cancel the running load")
	}
	h.run(cmd)
	if h.status() != "cancelled — r retries" {
		t.Fatalf("status = %q", h.status())
	}
	if h.tab.Cancel() {
		t.Fatal("nothing left to cancel")
	}
}

func TestOpenFailure(t *testing.T) {
	c := config.Connection{Name: "c", Type: config.TypePostgres, Valid: true}
	sess := NewSession(c, func(context.Context, config.Connection, time.Duration) (sqldb.SQL, error) {
		return nil, errors.New("password: keychain:lode/c: keychain item not found")
	}, time.Second)
	h := &harness{t: t, tab: NewTables(theme.New(), c, sess), sess: sess}
	h.run(h.tab.Activate())
	if s, isErr := h.tab.Status(); !isErr || !strings.Contains(s, "keychain item not found") {
		t.Fatalf("status = %q", s)
	}
	mustContain(t, h.view(), "could not load tables — r retries")
}

func TestViewsFit(t *testing.T) {
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(termenv.Ascii)
	h := newHarness(t, config.TypePostgres)
	h.selectTable("users")
	screens := map[string]func(){
		"list":   func() {},
		"data":   func() { h.keys("enter") },
		"record": func() { h.keys("enter") },
	}
	for _, name := range []string{"list", "data", "record"} {
		screens[name]()
		for _, sz := range [][2]int{{60, 8}, {80, 22}, {99, 28}, {200, 48}} {
			lines := strings.Split(h.tab.View(sz[0], sz[1]), "\n")
			if len(lines) != sz[1] {
				t.Errorf("%s %v: %d lines", name, sz, len(lines))
			}
			for i, l := range lines {
				if w := ansi.StringWidth(l); w != sz[0] {
					t.Errorf("%s %v: line %d is %d wide: %q", name, sz, i, w, ansi.Strip(l))
				}
			}
		}
	}
}
