package splitlist

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"github.com/aurelius15/lode/internal/tui/theme"
)

func init() {
	lipgloss.SetHasDarkBackground(true)
	lipgloss.SetColorProfile(termenv.Ascii)
}

func runes(s string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }

func sample(w, h int) Model {
	m := New(theme.New(), []Column{{Title: "name"}, {Title: "kind"}, {Title: "rows≈", Right: true}})
	m.SetSize(w, h)
	row := func(name, kind string, rows any) Row {
		text := "–"
		if n, ok := rows.(int64); ok {
			text = strings.Repeat("9", int(n%5)+1)
		}
		return Row{Key: name, Cells: []Cell{TextCell(name), TextCell(kind), {Text: text, Sort: rows}}}
	}
	m.SetRows([]Row{
		row("orders", "table", int64(250)),
		row("Users", "table", int64(120)),
		row("v_totals", "view", nil),
		row("events", "table", int64(230)),
	})
	m.SetSort(0, false)
	return m
}

func order(m *Model) string {
	var keys []string
	for _, i := range m.view {
		keys = append(keys, m.rows[i].Key)
	}
	return strings.Join(keys, ",")
}

func TestSortAndCycle(t *testing.T) {
	m := sample(120, 20)
	if got := order(&m); got != "events,orders,Users,v_totals" {
		t.Fatalf("by name: %s", got)
	}
	m.Update(runes(">"))
	m.Update(runes(">"))
	if col, desc := m.Sort(); col != 2 || desc {
		t.Fatalf("sort = %d %v", col, desc)
	}
	if got := order(&m); got != "Users,events,orders,v_totals" {
		t.Fatalf("by rows: %s", got)
	}
	m.Update(runes("S"))
	if got := order(&m); got != "orders,events,Users,v_totals" {
		t.Fatalf("by rows desc (unknown last): %s", got)
	}
	m.Update(runes("<"))
	if col, desc := m.Sort(); col != 1 || desc {
		t.Fatalf("after <: %d %v", col, desc)
	}
	m.Update(runes(">"))
	m.Update(runes(">"))
	if col, _ := m.Sort(); col != 0 {
		t.Fatalf("> should wrap to the first column, got %d", col)
	}
}

func TestFilterAndSelection(t *testing.T) {
	m := sample(120, 20)
	// The selection (first row in natural order) survives re-sorting.
	if m.SelectedKey() != "orders" {
		t.Fatalf("initial selection %q", m.SelectedKey())
	}
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if m.SelectedKey() != "Users" {
		t.Fatalf("down: %q", m.SelectedKey())
	}
	if _, ok := m.Update(runes("/")); !ok || !m.Filtering() {
		t.Fatal("/ should focus the filter")
	}
	for _, r := range "VIEW" {
		m.Update(runes(string(r)))
	}
	if m.Len() != 1 || m.SelectedKey() != "v_totals" {
		t.Fatalf("filter on kind: len %d sel %q", m.Len(), m.SelectedKey())
	}
	// q is text while filtering.
	m.Update(runes("q"))
	if m.Len() != 0 || !strings.Contains(m.View("t", nil), `no rows match "VIEWq"`) {
		t.Fatalf("no-match view:\n%s", m.View("t", nil))
	}
	m.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.Filtering() || m.FilterValue() != "VIEW" || m.Len() != 1 {
		t.Fatalf("enter should keep the filter: %q %d", m.FilterValue(), m.Len())
	}
	if _, ok := m.Update(tea.KeyMsg{Type: tea.KeyEsc}); !ok || m.FilterValue() != "" || m.Len() != 4 {
		t.Fatal("esc should clear an applied filter")
	}
	if _, ok := m.Update(tea.KeyMsg{Type: tea.KeyEsc}); ok {
		t.Fatal("esc without a filter belongs to the owner")
	}
	if _, ok := m.Update(runes("x")); ok {
		t.Fatal("unknown keys belong to the owner")
	}
	m.Update(runes("G"))
	if m.SelectedKey() != "v_totals" {
		t.Fatalf("G: %q", m.SelectedKey())
	}
	m.SetRows(m.rows[:2])
	if m.SelectedKey() != "orders" {
		t.Fatalf("selection after rows vanished: %q", m.SelectedKey())
	}
}

func TestMouse(t *testing.T) {
	m := sample(120, 20)
	click := func(x, y int) bool {
		_, ok := m.Update(tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
		return ok
	}
	if !click(5, firstRow+2) || m.SelectedKey() != "Users" {
		t.Fatalf("click row: %q", m.SelectedKey())
	}
	view := ansi.Strip(m.View("t", nil))
	header := strings.Split(view, "\n")[headerRow]
	x := strings.Index(header, "kind")
	if x < 0 {
		t.Fatalf("no kind header in %q", header)
	}
	click(ansi.StringWidth(header[:x])+1, headerRow)
	if col, desc := m.Sort(); col != 1 || desc {
		t.Fatalf("header click: %d %v", col, desc)
	}
	click(ansi.StringWidth(header[:x])+1, headerRow)
	if col, desc := m.Sort(); col != 1 || !desc {
		t.Fatalf("second header click should reverse: %d %v", col, desc)
	}
	m.Update(tea.MouseMsg{Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
	if m.SelectedKey() == "Users" {
		t.Fatal("wheel did not move")
	}
	if cmd, ok := m.Update(tea.MouseMsg{X: 5, Y: filterRow, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress}); !ok || cmd == nil || !m.Filtering() {
		t.Fatal("clicking the filter row should focus it")
	}
}

func TestSidePanel(t *testing.T) {
	side := func(w, h int) (string, []string) { return "detail", []string{"side line"} }
	m := sample(120, 12)
	if !m.SideVisible() || !strings.Contains(m.View("t", side), "side line") {
		t.Fatal("side panel should show at 120 columns")
	}
	m.Update(runes("v"))
	if m.SideVisible() || strings.Contains(m.View("t", side), "side line") {
		t.Fatal("v should hide the side panel")
	}
	m = sample(99, 12)
	if m.SideVisible() {
		t.Fatal("side panel should hide below 100 columns")
	}
}

func TestViewFits(t *testing.T) {
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(termenv.Ascii)
	for _, sz := range [][2]int{{60, 8}, {80, 20}, {120, 30}} {
		m := sample(sz[0], sz[1])
		m.SetRows(append(m.rows, Row{Key: "long", Cells: []Cell{TextCell(strings.Repeat("very_long_table_name_", 8) + "\x1b[2J")}}))
		lines := strings.Split(m.View("title", func(w, h int) (string, []string) { return "side", nil }), "\n")
		if len(lines) != sz[1] {
			t.Errorf("%v: %d lines", sz, len(lines))
		}
		for i, l := range lines {
			if w := ansi.StringWidth(l); w != sz[0] {
				t.Errorf("%v: line %d is %d wide: %q", sz, i, w, ansi.Strip(l))
			}
			if strings.Contains(ansi.Strip(l), "\x1b") {
				t.Errorf("control characters reached the view: %q", l)
			}
		}
	}
}

func TestEmpty(t *testing.T) {
	m := New(theme.New(), []Column{{Title: "name"}})
	m.SetSize(80, 10)
	m.SetEmpty("loading…")
	if !strings.Contains(m.View("t", nil), "loading…") || m.SelectedKey() != "" {
		t.Fatal("empty message missing")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyDown}) // must not panic
}

// Shrink columns give up width (widest first, down to their title) when
// the flex column alone cannot make the row fit, so later columns stay
// visible.
func TestShrinkColumns(t *testing.T) {
	m := New(theme.New(), []Column{
		{Title: "id", Right: true},
		{Title: "client", Shrink: true},
		{Title: "state", Shrink: true},
		{Title: "duration", Right: true},
		{Title: "query", Flex: true},
	})
	m.sideOn = false
	m.SetRows([]Row{{Key: "1", Cells: []Cell{
		TextCell("4242"), TextCell("172.31.255.255"), TextCell("Waiting for table metadata lock"),
		TextCell("2h05m"), TextCell("SELECT 1"),
	}}})
	m.SetSize(44, 6) // content width 40
	ws := m.widths(40)
	total := gutter + colGap*(len(ws)-1)
	for _, w := range ws {
		total += w
	}
	if total != 40 || ws[4] != 4 || ws[3] != 10 || ws[1] < len("client") || ws[2] < len("state") {
		t.Fatalf("widths %v (total %d)", ws, total)
	}
	if v := ansi.Strip(m.View("t", nil)); !strings.Contains(v, "2h05m") {
		t.Fatalf("duration cut off:\n%s", v)
	}
	// Without Shrink columns only the flex column shrinks (and the row is
	// cut at the edge), as before.
	m.cols[1].Shrink, m.cols[2].Shrink = false, false
	if ws := m.widths(40); ws[1] != 14 || ws[4] != 4 {
		t.Fatalf("widths without shrink %v", ws)
	}
}

// The flex column keeps Min while a Drop column is hidden first (no
// header, no gap, no click zone), and gets back what the drop freed; the
// Shrink columns give way only after that.
func TestMinAndDropColumns(t *testing.T) {
	m := New(theme.New(), []Column{
		{Title: "id", Right: true},
		{Title: "client", Max: 21, Shrink: true, Drop: 1},
		{Title: "state", Shrink: true},
		{Title: "query", Flex: true, Min: 12},
	})
	m.sideOn = false
	m.SetRows([]Row{{Key: "1", Cells: []Cell{
		TextCell("4242"), TextCell("172.31.255.255"), TextCell("active"), TextCell("SELECT o.id, o.total FROM orders"),
	}}})
	m.SetSize(44, 6) // content width 40
	ws := m.widths(40)
	// gutter 2 + id 4 + state 7 + 2 gaps = 17: the query gets 23.
	if ws[1] != 0 || ws[0] != 4 || ws[2] != 7 || ws[3] != 23 {
		t.Fatalf("widths %v", ws)
	}
	v := ansi.Strip(m.View("t", nil))
	if strings.Contains(v, "client") || strings.Contains(v, "172.31") || !strings.Contains(v, "SELECT o.id, o.total") {
		t.Fatalf("client not hidden or query cut:\n%s", v)
	}
	if z := m.zones[1]; z.End != z.Start {
		t.Fatalf("hidden column has a click zone %v", z)
	}
	// Wide enough: nothing hidden.
	if ws := m.widths(80); ws[1] != 14 || ws[3] != 32 {
		t.Fatalf("wide widths %v", ws)
	}
	// The sort column stays visible (shrunk instead of hidden).
	m.SetSort(1, false)
	if ws := m.widths(40); ws[1] == 0 || ws[3] != 12 {
		t.Fatalf("sorted by a dropped column: widths %v", ws)
	}
	m.SetSort(-1, false)
	// Narrower than Min with nothing left to drop: Shrink columns, then
	// the flex column down to 4.
	if ws := m.widths(20); ws[1] != 0 || ws[2] != len("state") || ws[3] != 5 {
		t.Fatalf("narrow widths %v", ws)
	}
}
