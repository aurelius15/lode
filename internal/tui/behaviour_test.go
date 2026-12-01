package tui

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/config"
)

// drive applies msgs to m and runs the resulting commands synchronously,
// following batches. Commands that do not return quickly (spinner ticks,
// cursor blinks) are dropped.
func drive(t *testing.T, m Model, msgs ...tea.Msg) Model {
	t.Helper()
	for _, msg := range msgs {
		m = apply(t, m, msg, 0)
	}
	return m
}

func apply(t *testing.T, m Model, msg tea.Msg, depth int) Model {
	t.Helper()
	if depth > 10 {
		t.Fatal("command recursion too deep")
	}
	nm, cmd := m.Update(msg)
	m = nm.(Model)
	for _, next := range runCmd(cmd) {
		if _, ok := next.(tea.QuitMsg); ok {
			continue
		}
		m = apply(t, m, next, depth+1)
	}
	return m
}

// cmdTimeout is how long runCmd waits for a command. Commands that take
// longer (spinner ticks, cursor blinks) are dropped; integration tests
// raise it for real network round trips.
var cmdTimeout = 30 * time.Millisecond

func runCmd(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	ch := make(chan tea.Msg, 1)
	go func() { ch <- cmd() }()
	select {
	case msg := <-ch:
		if batch, ok := msg.(tea.BatchMsg); ok {
			var out []tea.Msg
			for _, c := range batch {
				out = append(out, runCmd(c)...)
			}
			return out
		}
		// Cursor blinks (possibly wrapped for a workspace) re-arm forever
		// while an input has focus.
		if msg == nil || strings.Contains(fmt.Sprintf("%#v", msg), "cursor.") {
			return nil
		}
		return []tea.Msg{msg}
	case <-time.After(cmdTimeout):
		return nil
	}
}

func keyMsg(s string) tea.Msg {
	switch s {
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	case "tab":
		return tea.KeyMsg{Type: tea.KeyTab}
	case "ctrl+c":
		return tea.KeyMsg{Type: tea.KeyCtrlC}
	case "down":
		return tea.KeyMsg{Type: tea.KeyDown}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
}

func typeKeys(s string) []tea.Msg {
	var out []tea.Msg
	for _, r := range s {
		out = append(out, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	return out
}

func newModel(t *testing.T, opts Options, w, h int) Model {
	t.Helper()
	if opts.Config == nil {
		opts.Config = loadFixture(t)
	}
	if opts.Checker == nil {
		opts.Checker = fakeCheck
	}
	if opts.OpenSQL == nil {
		opts.OpenSQL = newFakes(nil).open
	}
	if opts.OpenKafka == nil {
		opts.OpenKafka = newKafkaFakes().open
	}
	if opts.OpenRedis == nil {
		opts.OpenRedis = miniOpener(newMiniRedis(t))
	}
	m := New(opts)
	// Run the initial checks.
	for _, msg := range runCmd(m.Init()) {
		m = drive(t, m, msg)
	}
	return drive(t, m, tea.WindowSizeMsg{Width: w, Height: h})
}

func view(m Model) string { return ansi.Strip(m.View()) }

// openByFilter clears any filter, filters for name and opens it.
func openByFilter(t *testing.T, m Model, name string) Model {
	t.Helper()
	msgs := append([]tea.Msg{keyMsg("esc"), keyMsg("/")}, typeKeys(name)...)
	msgs = append(msgs, keyMsg("enter"), keyMsg("enter"))
	return drive(t, m, msgs...)
}

func TestOpenWorkspaceTabsPerKind(t *testing.T) {
	cases := map[string]struct {
		tabs []string
		body string
	}{
		"orders-prod":  {[]string{"Tables", "Query", "Activity", "Info"}, "public · 5 tables"},
		"local-mysql":  {[]string{"Tables", "Query", "Activity", "Info"}, "app · 5 tables"},
		"billing-dev":  {[]string{"Tables", "Query", "Activity", "Info"}, "app · 5 tables"},
		"redis-local":  {[]string{"Keys", "Console", "Activity", "Info"}, "keys · match * · 12 scanned"},
		"events-stage": {[]string{"Topics", "Messages", "Groups", "Brokers"}, "topics · 4"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			m := openByFilter(t, newModel(t, Options{}, 120, 30), name)
			if m.ActiveWorkspace() != name {
				t.Fatalf("active = %q", m.ActiveWorkspace())
			}
			if got := m.Workspace(name).Tabs(); strings.Join(got, ",") != strings.Join(tc.tabs, ",") {
				t.Fatalf("tabs = %v", got)
			}
			v := view(m)
			for i, tab := range tc.tabs {
				if !strings.Contains(v, string(rune('1'+i))+" "+tab) {
					t.Errorf("header lacks tab %q:\n%s", tab, v)
				}
			}
			if !strings.Contains(v, tc.body) {
				t.Errorf("body lacks %q:\n%s", tc.body, v)
			}

			m = drive(t, m, keyMsg("h"))
			if m.ActiveWorkspace() != "" {
				t.Fatal("h did not return home")
			}
			m = drive(t, m, keyMsg("enter"), keyMsg("esc"))
			if m.ActiveWorkspace() != "" {
				t.Fatal("esc did not return home")
			}
		})
	}
}

func TestWorkspaceHeaderProd(t *testing.T) {
	m := openByFilter(t, newModel(t, Options{}, 120, 30), "orders-prod")
	header := strings.SplitN(view(m), "\n", 2)[0]
	for _, want := range []string{"● orders-prod", "postgres 16.4", "PROD", "READ-ONLY", "1 Tables"} {
		if !strings.Contains(header, want) {
			t.Errorf("header %q lacks %q", header, want)
		}
	}
	m = openByFilter(t, drive(t, m, keyMsg("h")), "billing-dev")
	header = strings.SplitN(view(m), "\n", 2)[0]
	if strings.Contains(header, "READ-ONLY") || !strings.Contains(header, "DEV") {
		t.Errorf("dev header = %q", header)
	}
}

func TestWorkspaceKeepsTabState(t *testing.T) {
	m := openByFilter(t, newModel(t, Options{}, 120, 30), "events-stage")
	m = drive(t, m, keyMsg("3"))
	if m.Workspace("events-stage").Active() != 2 {
		t.Fatal("3 did not switch to the third tab")
	}
	m = drive(t, m, keyMsg("tab"))
	if m.Workspace("events-stage").Active() != 3 {
		t.Fatal("tab did not switch to the next tab")
	}
	m = drive(t, m, keyMsg("h"), keyMsg("enter"))
	if m.ActiveWorkspace() != "events-stage" || m.Workspace("events-stage").Active() != 3 {
		t.Fatalf("tab state lost: active=%q tab=%d", m.ActiveWorkspace(), m.Workspace("events-stage").Active())
	}
}

func TestMouseClickTab(t *testing.T) {
	m := openByFilter(t, newModel(t, Options{}, 120, 30), "redis-local")
	header := strings.SplitN(view(m), "\n", 2)[0]
	i := strings.Index(header, "3 Activity")
	if i < 0 {
		t.Fatalf("no Activity tab in %q", header)
	}
	x := ansi.StringWidth(header[:i])
	m = drive(t, m, tea.MouseMsg{X: x + 1, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if got := m.Workspace("redis-local").Active(); got != 2 {
		t.Fatalf("clicking the Activity tab selected tab %d", got)
	}
}

func TestOpenDirect(t *testing.T) {
	m := newModel(t, Options{Open: "events-stage", Tab: 1}, 120, 30)
	if m.ActiveWorkspace() != "events-stage" || m.Workspace("events-stage").Active() != 1 {
		t.Fatalf("active=%q", m.ActiveWorkspace())
	}
	if !strings.Contains(view(m), "Messages") {
		t.Fatal("Messages tab not shown")
	}
}

func TestFilter(t *testing.T) {
	m := newModel(t, Options{}, 120, 30)
	m = drive(t, m, append([]tea.Msg{keyMsg("/")}, typeKeys("kaf")...)...)
	v := view(m)
	if !strings.Contains(v, "KAFKA") || strings.Contains(v, "SQL") || strings.Contains(v, "REDIS") {
		t.Fatalf("filter not applied:\n%s", v)
	}
	// While the filter has focus, q is text, not quit.
	m = drive(t, m, keyMsg("q"))
	if !m.Home().Filtering() {
		t.Fatal("filter lost focus")
	}
	if !strings.Contains(view(m), "no connections match") {
		t.Fatal("expected no match for kafq")
	}
	m = drive(t, m, keyMsg("esc"))
	if v := view(m); !strings.Contains(v, "SQL") || !strings.Contains(v, "/ filter") {
		t.Fatalf("esc did not clear the filter:\n%s", v)
	}
}

func TestFilterMatchesEnv(t *testing.T) {
	m := newModel(t, Options{}, 120, 30)
	m = drive(t, m, append([]tea.Msg{keyMsg("/")}, typeKeys("prod")...)...)
	v := view(m)
	if !strings.Contains(v, "orders-prod") || !strings.Contains(v, "cache-prod") || strings.Contains(v, "kafka-local") {
		t.Fatalf("env filter:\n%s", v)
	}
}

func TestNavigation(t *testing.T) {
	m := newModel(t, Options{}, 120, 30)
	sel := func() string { return m.Home().Selected().Name }
	if sel() != "orders-prod" {
		t.Fatalf("initial selection %q", sel())
	}
	m = drive(t, m, keyMsg("j"), keyMsg("j"))
	if sel() != "local-mysql" {
		t.Fatalf("after jj: %q", sel())
	}
	m = drive(t, m, keyMsg("G"))
	if sel() != "kafka-local" {
		t.Fatalf("after G: %q", sel())
	}
	m = drive(t, m, keyMsg("k"))
	if sel() != "events-stage" {
		t.Fatalf("after k: %q", sel())
	}
	m = drive(t, m, keyMsg("g"))
	if sel() != "orders-prod" {
		t.Fatalf("after g: %q", sel())
	}
}

func TestMouseSelectRow(t *testing.T) {
	m := newModel(t, Options{}, 120, 30)
	// Rows start at y=3 (header, top border, filter); y=3 is the SQL group
	// header, y=5 the second SQL connection.
	m = drive(t, m, tea.MouseMsg{X: 10, Y: 5, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if got := m.Home().Selected().Name; got != "billing-dev" {
		t.Fatalf("click selected %q", got)
	}
	m = drive(t, m, tea.MouseMsg{X: 10, Y: 3, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if got := m.Home().Selected().Name; got != "billing-dev" {
		t.Fatalf("clicking a group header changed the selection to %q", got)
	}
	m = drive(t, m, tea.MouseMsg{X: 10, Y: 10, Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
	if got := m.Home().Selected().Name; got != "local-mysql" {
		t.Fatalf("wheel down selected %q", got)
	}
}

func TestSidePanel(t *testing.T) {
	m := newModel(t, Options{}, 120, 30)
	if !strings.Contains(view(m), "┬") {
		t.Fatal("side panel should be visible at 120 columns")
	}
	m = drive(t, m, keyMsg("v"))
	if strings.Contains(view(m), "┬") {
		t.Fatal("v should hide the side panel")
	}
	m = newModel(t, Options{}, 99, 30)
	if strings.Contains(view(m), "┬") {
		t.Fatal("side panel should auto-hide below 100 columns")
	}
}

func TestSidePanelShowsFailureAndWarnings(t *testing.T) {
	m := newModel(t, Options{}, 120, 30)
	m = drive(t, m, keyMsg("j"), keyMsg("j")) // local-mysql: failed
	v := view(m)
	if !strings.Contains(v, "✕ failed") || !strings.Contains(v, "connection refused") {
		t.Fatalf("failure not shown:\n%s", v)
	}
	m = drive(t, m, keyMsg("j")) // legacy-db: plain-text password
	v = view(m)
	if !strings.Contains(v, "plain text (hidden)") || !strings.Contains(v, "plain-text password") {
		t.Fatalf("warning not shown:\n%s", v)
	}
	if strings.Contains(v, "not-a-real-password") {
		t.Fatal("plain-text password rendered")
	}
}

func TestInvalidConnectionCannotOpen(t *testing.T) {
	cfg := config.Parse("c.yaml", []byte("connections:\n  - {name: broken, type: postgres}\n  - {name: ok, type: redis, url: 'redis://localhost'}\n"))
	m := newModel(t, Options{Config: cfg}, 120, 30)
	m = drive(t, m, keyMsg("enter"))
	if m.ActiveWorkspace() != "" {
		t.Fatal("invalid connection opened")
	}
	v := view(m)
	if !strings.Contains(v, "broken has config errors") || !strings.Contains(v, "url is required") || !strings.Contains(v, "1 config error") {
		t.Fatalf("view:\n%s", v)
	}
}

func TestConfigFileError(t *testing.T) {
	cfg := config.Parse("c.yaml", []byte("connections: [\n"))
	m := newModel(t, Options{Config: cfg}, 120, 30)
	v := view(m)
	if !strings.Contains(v, "0 connections") || !strings.Contains(v, "invalid YAML") {
		t.Fatalf("view:\n%s", v)
	}
}

func TestRecheckAndReload(t *testing.T) {
	calls := map[string]int{}
	opts := Options{Checker: func(ctx context.Context, c *config.Connection) backend.Result {
		calls[c.Name]++
		return fakeCheck(ctx, c)
	}}
	m := newModel(t, opts, 120, 30)
	if calls["orders-prod"] != 1 {
		t.Fatalf("initial checks: %v", calls)
	}
	m = drive(t, m, keyMsg("c"))
	if calls["orders-prod"] != 2 || calls["billing-dev"] != 1 {
		t.Fatalf("c should re-check only the highlighted connection: %v", calls)
	}
	reloaded := 0
	m.opts.Reload = func(string) *config.Config { reloaded++; return loadFixture(t) }
	m = drive(t, m, keyMsg("r"))
	if reloaded != 1 || calls["billing-dev"] != 2 {
		t.Fatalf("r should reload and re-check all: reloaded=%d calls=%v", reloaded, calls)
	}
	if !strings.Contains(view(m), "checked 8") {
		t.Fatalf("status after reload:\n%s", view(m))
	}
}

func TestQuitKeys(t *testing.T) {
	for _, k := range []string{"q", "ctrl+c"} {
		m := newModel(t, Options{}, 120, 30)
		_, cmd := m.Update(keyMsg(k))
		if cmd == nil {
			t.Fatalf("%s: no command", k)
		}
		if _, ok := cmd().(tea.QuitMsg); !ok {
			t.Fatalf("%s did not quit", k)
		}
	}
}

func TestHelpToggle(t *testing.T) {
	m := newModel(t, Options{}, 120, 30)
	m = drive(t, m, keyMsg("?"))
	if !m.HelpOpen() {
		t.Fatal("? did not open help")
	}
	m = drive(t, m, keyMsg("j"))
	if m.Home().Selected().Name != "orders-prod" {
		t.Fatal("keys leaked through the help overlay")
	}
	m = drive(t, m, keyMsg("esc"))
	if m.HelpOpen() {
		t.Fatal("esc did not close help")
	}
	m = openByFilter(t, m, "redis-local")
	m = drive(t, m, keyMsg("?"))
	if v := view(m); !strings.Contains(v, "lode · redis-local") || !strings.Contains(v, "Console") {
		t.Fatalf("workspace help:\n%s", v)
	}
}

func TestCopyName(t *testing.T) {
	var copied string
	m := newModel(t, Options{Copy: func(s string) error { copied = s; return nil }}, 120, 30)
	m = drive(t, m, keyMsg("j"), keyMsg("y"))
	if copied != "billing-dev" {
		t.Fatalf("copied %q", copied)
	}
	if !strings.Contains(view(m), `copied "billing-dev"`) {
		t.Fatal("no confirmation in the status bar")
	}
}

// TestViewFitsTerminal renders every screen with colours on at several
// sizes and checks each line is exactly the terminal width.
func TestViewFitsTerminal(t *testing.T) {
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(termenv.Ascii) })

	sizes := [][2]int{{80, 24}, {99, 30}, {120, 30}, {200, 50}}
	for _, sz := range sizes {
		w, h := sz[0], sz[1]
		m := newModel(t, Options{}, w, h)
		tables := drive(t, openByFilter(t, m, "orders-prod"), keyMsg("j"), keyMsg("j"))
		data := drive(t, tables, keyMsg("enter"), keyMsg("n"))
		screens := map[string]Model{
			"home":           m,
			"home+help":      drive(t, m, keyMsg("?")),
			"tables":         tables,
			"tables+help":    drive(t, tables, keyMsg("?")),
			"tables+nopanel": drive(t, tables, keyMsg("v")),
			"tables+filter":  drive(t, tables, keyMsg("/"), keyMsg("o")),
			"all schemas":    drive(t, tables, keyMsg("s")),
			"data":           data,
			"data+columns":   drive(t, data, keyMsg("down"), tea.KeyMsg{Type: tea.KeyRight}, tea.KeyMsg{Type: tea.KeyRight}),
			"data+help":      drive(t, data, keyMsg("?")),
			"record":         drive(t, data, keyMsg("enter")),
			"ddl":            drive(t, tables, keyMsg("d")),
			"mysql tables":   openByFilter(t, m, "billing-dev"),
			"placeholder":    drive(t, tables, keyMsg("4")),
			"workspace+help": drive(t, openByFilter(t, m, "cache-prod"), keyMsg("?")),
			"record+help":    drive(t, data, keyMsg("enter"), keyMsg("?")),
			"ddl+help":       drive(t, tables, keyMsg("d"), keyMsg("?")),
			"query+help":     drive(t, tables, keyMsg("2"), keyMsg("esc"), keyMsg("?")),
			"kafka+help":     drive(t, openByFilter(t, m, "kafka-local"), keyMsg("?")),
			// M7: the Activity / Info / Brokers tabs and the switcher (each
			// slice also has its own, more detailed fits test).
			"sql activity":      drive(t, tables, keyMsg("3")),
			"sql activity+idle": drive(t, tables, keyMsg("3"), keyMsg("a")),
			"sql info":          drive(t, tables, keyMsg("4")),
			"redis activity":    drive(t, openByFilter(t, m, "redis-local"), keyMsg("3")),
			"redis info":        drive(t, openByFilter(t, m, "redis-local"), keyMsg("4")),
			"brokers":           drive(t, openByFilter(t, m, "events-stage"), keyMsg("4")),
			"brokers+help":      drive(t, openByFilter(t, m, "events-stage"), keyMsg("4"), keyMsg("?")),
			"switcher":          drive(t, tables, ctrlO),
			"switcher+query":    drive(t, tables, ctrlO, keyMsg("r"), keyMsg("e")),
			// The add-connection form, with its tallest layout (Kafka SASL)
			// and a wrapped error.
			"add":       drive(t, m, keyMsg("a")),
			"add+kafka": drive(t, m, keyMsg("a"), right, right, right, right, keyMsg("tab"), keyMsg("tab"), keyMsg("tab"), keyMsg("tab"), right, ctrlS),
		}
		for name, s := range screens {
			checkFits(t, fmt.Sprintf("%dx%d %s", w, h, name), s, w, h)
		}
	}
}

// checkFits asserts that m renders exactly w × h cells and, when the help
// overlay is open, that the whole box is visible (M4 Part A).
func checkFits(t *testing.T, name string, m Model, w, h int) {
	t.Helper()
	lines := strings.Split(m.View(), "\n")
	if len(lines) != h {
		t.Errorf("%s: %d lines, want %d", name, len(lines), h)
	}
	for i, l := range lines {
		if got := ansi.StringWidth(l); got != w {
			t.Errorf("%s: line %d is %d wide: %q", name, i, got, ansi.Strip(l))
		}
	}
	if m.HelpOpen() {
		v := view(m)
		if strings.Count(v, "╭") != 1 || strings.Count(v, "╰") != 1 || !strings.Contains(v, "esc or ? to close") {
			t.Errorf("%s: help box is cut off:\n%s", name, v)
		}
	}
}

func TestTooSmall(t *testing.T) {
	m := newModel(t, Options{}, 40, 8)
	if !strings.Contains(m.View(), "terminal too small") {
		t.Fatal("expected a too-small message")
	}
}

// M4 Part A: a help overlay taller than the terminal scrolls with the
// movement keys; ? reopens it at the top.
func TestHelpScrolls(t *testing.T) {
	m := openByFilter(t, newModel(t, Options{}, 80, 24), "orders-prod")
	m = drive(t, m, keyMsg("?"))
	if v := view(m); !strings.Contains(v, "↑↓ scroll (1–") || strings.Contains(v, "cancel loading") {
		t.Fatalf("expected a scrolling help box at its top:\n%s", v)
	}
	m = drive(t, m, keyMsg("G"))
	if v := view(m); !strings.Contains(v, "GENERAL") || !strings.Contains(v, "cancel loading; quit when idle") {
		t.Fatalf("G did not scroll to the end:\n%s", v)
	}
	m = drive(t, m, keyMsg("g"), keyMsg("j"))
	if v := view(m); !strings.Contains(v, "↑↓ scroll (2–") {
		t.Fatalf("j did not scroll one row:\n%s", v)
	}
	m = drive(t, m, keyMsg("esc"), keyMsg("?"))
	if v := view(m); !strings.Contains(v, "↑↓ scroll (1–") {
		t.Fatalf("reopened help is not at the top:\n%s", v)
	}
}
