package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/exp/golden"
)

// Completion in the Query editor and the Redis Console.

var (
	ctrlSpace = tea.KeyMsg{Type: tea.KeyCtrlAt} // ctrl+space arrives as ctrl+@
	listHints = "tab complete · ↑↓ choose · esc close list"
)

func refuseView(t *testing.T, m Model, nots ...string) {
	t.Helper()
	v := view(m)
	for _, n := range nots {
		if strings.Contains(v, n) {
			t.Fatalf("view has %q:\n%s", n, v)
		}
	}
}

func TestQueryCompletion(t *testing.T) {
	fk := newFakes(nil)
	m := queryModel(t, Options{OpenSQL: fk.open}, "orders-prod")
	// A keyword completes from its first letters; tab takes it.
	m = drive(t, m, typeKeys("sel")...)
	requireView(t, m, "│ select  keyword", listHints)
	m = drive(t, m, keyMsg("tab"))
	requireView(t, m, "│ select ", "tab complete · ctrl+p/n history")
	refuseView(t, m, "keyword")
	// After FROM: tables, and no keywords that cannot stand there.
	m = drive(t, m, typeKeys(" * from o")...)
	requireView(t, m, "│ order_items  table", "│ orders       table")
	refuseView(t, m, "order by")
	// ↑↓ choose, then enter takes the highlighted name.
	m = drive(t, m, keyMsg("down"), keyMsg("enter"))
	requireView(t, m, "select * from orders ")
	// Columns of the table an alias names.
	m = drive(t, m, typeKeys(" o where o.st")...)
	requireView(t, m, "│ status  text")
	m = drive(t, m, keyMsg("tab"))
	requireView(t, m, "select * from orders o where o.status ")
	// Nothing inside a string literal.
	m = drive(t, m, typeKeys(" = 'sel")...)
	refuseView(t, m, "keyword", listHints)

	var calls int
	for _, f := range fk.all("orders-prod") {
		calls += f.Calls("Catalog")
	}
	if calls != 1 {
		t.Errorf("the catalog was loaded %d times", calls)
	}
}

func TestQueryCompletionKeys(t *testing.T) {
	m := queryModel(t, Options{}, "orders-prod")
	// Tab after a space indents.
	m = drive(t, m, keyMsg(" "), keyMsg("tab"), keyMsg("x"))
	requireView(t, m, "│    x")
	// Ctrl+space lists what may start a statement.
	m = drive(t, m, tea.KeyMsg{Type: tea.KeyCtrlU}, ctrlSpace)
	requireView(t, m, "│ ALTER", "│ CREATE", listHints)
	// Esc closes the list and keeps the editor.
	m = drive(t, m, keyMsg("esc"))
	refuseView(t, m, listHints)
	requireView(t, m, "ctrl+r run")
	// Enter with the list open (nothing chosen) is still a new line.
	m = drive(t, m, typeKeys("sel")...)
	requireView(t, m, listHints)
	m = drive(t, m, keyMsg("enter"), keyMsg("x"))
	refuseView(t, m, listHints)
	requireView(t, m, "│ sel ", "│ x ")
}

func TestRedisConsoleCompletion(t *testing.T) {
	m := redisModel(t, Options{}, "redis-local", 120, 30)
	m = drive(t, m, keyMsg("2"))
	// Commands: several candidates stay in the list; tab takes the first.
	m = drive(t, m, typeKeys("hge")...)
	requireView(t, m, "│ hget ", "│ hgetall", listHints)
	m = drive(t, m, keyMsg("tab"))
	requireView(t, m, "> hget ")
	// Keys come from a bounded SCAN of the prefix.
	m = drive(t, m, typeKeys("user:1:s")...)
	requireView(t, m, "│ user:1:session")
	refuseView(t, m, "user:1:cart")
	m = drive(t, m, keyMsg("tab"))
	requireView(t, m, "> hget user:1:session ")
	m = drive(t, m, paste("created"), keyMsg("enter"))
	requireView(t, m, `"2026-11-30T17:58:02Z"`)
	// Subcommands, in the command's case.
	m = drive(t, m, paste("config "), keyMsg("tab"))
	requireView(t, m, "│ get ", "│ resetstat")
	m = drive(t, m, keyMsg("esc"))
	refuseView(t, m, listHints)
	requireView(t, m, "> config ")
	// Nothing to complete at a value.
	m = drive(t, m, tea.KeyMsg{Type: tea.KeyCtrlU}, paste("SET k "), ctrlSpace)
	requireView(t, m, "nothing to complete here")
}

func TestQueryCompletionGolden(t *testing.T) {
	tm := openQueryTab(t, Options{})
	tm.Type("select o.id, u.email\nfrom orders o\njoin users u on u.id = o.")
	waitFor(t, tm, "user_id     bigint")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestRedisConsoleCompletionGolden(t *testing.T) {
	tm := openRedisGolden(t, Options{}, "redis-local")
	sendKeys(tm, "2")
	waitFor(t, tm, "console · db0")
	tm.Type("HGETALL user:")
	waitFor(t, tm, "user:3:session")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}
