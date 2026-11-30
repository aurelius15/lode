package sqlws

import (
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/config"
)

func runeKey(s string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }

// Regression (M2 follow-up): n then N pressed faster than a page loads
// must end on the page it started from, not two pages away.
func TestPageKeysWhileLoading(t *testing.T) {
	h := newHarness(t, config.TypePostgres)
	h.selectTable("orders")
	h.keys("enter", "n")
	data := h.tab.stack[0].(*dataView)
	check := func(step string, pages int, rows string) {
		t.Helper()
		if len(data.pages) != pages || data.req.busy {
			t.Fatalf("%s: %d pages, busy %v", step, len(data.pages), data.req.busy)
		}
		mustContain(t, h.view(), rows)
	}
	check("start", 2, "rows 101–200")

	// Commands are run only after both keys, as if the page were slow.
	next, _ := h.tab.Key(runeKey("n"))
	prev, _ := h.tab.Key(runeKey("N"))
	h.run(next)
	h.run(prev)
	check("n N", 2, "rows 101–200")

	prev, _ = h.tab.Key(runeKey("N"))
	next, _ = h.tab.Key(runeKey("n"))
	h.run(prev)
	h.run(next)
	check("N n", 2, "rows 101–200")

	h.keys("n")
	check("page 3", 3, "rows 201–250")
	first, _ := h.tab.Key(runeKey("N"))
	second, _ := h.tab.Key(runeKey("N"))
	h.run(first)
	h.run(second)
	check("N N", 1, "rows 1–100")

	// n while the next page is still loading has no cursor to go on.
	next, _ = h.tab.Key(runeKey("n"))
	if again, _ := h.tab.Key(runeKey("n")); again != nil {
		t.Fatal("second n should wait for the first page to load")
	}
	h.run(next)
	check("n n", 2, "rows 101–200")
}

// Regression (M2 follow-up): ctrl+c on the side panel marked the selected
// row as cancelled even when the running request was for another table.
func TestCancelMarksDescribedTable(t *testing.T) {
	h := newHarness(t, config.TypePostgres)
	h.selectTable("orders")
	orders := h.tab.list.SelectedKey()
	delete(h.tab.details, orders)
	describe := h.tab.Update(describeTick{seq: h.tab.descSeq})
	h.tab.list.Update(tea.KeyMsg{Type: tea.KeyDown}) // the debounce has not fired yet
	moved := h.tab.list.SelectedKey()
	if moved == orders {
		t.Fatal("selection did not move")
	}
	delete(h.tab.details, moved)
	if !h.tab.Cancel() {
		t.Fatal("nothing cancelled")
	}
	h.run(describe)
	if d := h.tab.details[orders]; !errors.Is(d.err, errCancelled) {
		t.Fatalf("orders details = %+v", d)
	}
	if d, ok := h.tab.details[moved]; ok {
		t.Fatalf("the newly selected table was marked: %+v", d)
	}
}

// Regression (M2 follow-up): the * namespace read "* · N tables".
func TestAllNamespacesTitle(t *testing.T) {
	h := newHarness(t, config.TypePostgres)
	h.keys("s")
	if h.tab.ns != "*" {
		t.Fatalf("ns = %q", h.tab.ns)
	}
	v := h.view()
	mustContain(t, v, "all schemas · 6 tables")
	if strings.Contains(v, "* · ") {
		t.Fatalf("title still shows *:\n%s", v)
	}
	m := newHarness(t, config.TypeMySQL)
	m.keys("s", "s")
	mustContain(t, m.view(), "all databases · ")
}
