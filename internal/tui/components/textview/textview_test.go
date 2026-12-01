package textview

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestScrollAndWrap(t *testing.T) {
	var m Model
	m.SetText("CREATE TABLE t (\n\tid bigint,\n" + strings.Repeat("word ", 30) + "\n);\n")
	m.SetSize(40, 3)
	if m.Lines() < 6 {
		t.Fatalf("long line not wrapped: %d lines", m.Lines())
	}
	if got := m.View(); len(got) != 3 || got[1] != "    id bigint," {
		t.Fatalf("view = %q", got)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("G")})
	if m.Top() != m.Lines()-3 || m.View()[2] != ");" {
		t.Fatalf("G: top %d view %q", m.Top(), m.View())
	}
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if m.Top() != m.Lines()-3 {
		t.Fatal("scrolled past the end")
	}
	m.Update(tea.MouseMsg{Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress})
	if m.Top() != m.Lines()-6 {
		t.Fatalf("wheel up: top %d", m.Top())
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("g")})
	if m.Top() != 0 {
		t.Fatal("g did not go to the top")
	}
	if m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")}) {
		t.Fatal("unknown key used")
	}
	m.SetSize(200, 3)
	if m.Lines() != 4 {
		t.Fatalf("rewrap at 200: %d lines", m.Lines())
	}
}

// countWraps counts the lines wrapped while the test runs.
func countWraps(t *testing.T) *int {
	t.Helper()
	n := new(int)
	old := wrap
	wrap = func(s string, w int) []string { *n++; return old(s, w) }
	t.Cleanup(func() { wrap = old })
	return n
}

// M7 follow-up: Append wraps only the new lines (the Redis value view
// appends a page at a time), keeps the scroll position, and ends up with
// the same lines as SetText of the whole text.
func TestAppendWrapsOnlyNewLines(t *testing.T) {
	wraps := countWraps(t)
	var m Model
	m.SetSize(20, 4)
	page := func(p int) string {
		var b strings.Builder
		for i := range 100 {
			fmt.Fprintf(&b, "page %d line %d %s\n", p, i, strings.Repeat("x", i%30))
		}
		return b.String()
	}
	m.SetText("header\n\x1b[2J")
	all := "header\n\x1b[2J\n"
	for p := range 50 {
		*wraps = 0
		m.Append(page(p))
		if *wraps != 100 {
			t.Fatalf("page %d: %d lines wrapped, want the 100 new ones", p, *wraps)
		}
		all += page(p)
		if p == 0 {
			m.ScrollTo(37)
		}
	}
	if m.Top() != 37 {
		t.Fatalf("Append moved the view to line %d", m.Top())
	}
	var whole Model
	whole.SetSize(20, 4)
	whole.SetText(all)
	if m.Lines() != whole.Lines() || m.Text() != whole.Text() {
		t.Fatalf("appended %d lines, SetText %d", m.Lines(), whole.Lines())
	}
	for i := range m.Lines() {
		m.ScrollTo(i)
		whole.ScrollTo(i)
		if m.View()[0] != whole.View()[0] {
			t.Fatalf("line %d: %q, want %q", i, m.View()[0], whole.View()[0])
		}
	}
	// Before a size is known nothing is wrapped; SetSize wraps it all once.
	var unsized Model
	*wraps = 0
	unsized.Append("a\nb")
	if *wraps != 0 || unsized.Lines() != 0 {
		t.Fatalf("unsized: %d wraps, %d lines", *wraps, unsized.Lines())
	}
	unsized.SetSize(10, 2)
	if unsized.Lines() != 2 || unsized.View()[1] != "b" {
		t.Fatalf("after SetSize: %q", unsized.View())
	}
}

// BenchmarkAppendPage appends 100-line pages to a growing text: the cost
// per page stays flat (O(page)), unlike SetText of everything loaded.
func BenchmarkAppendPage(b *testing.B) {
	var page strings.Builder
	for i := range 100 {
		fmt.Fprintf(&page, "field-%d  %s\n", i, strings.Repeat("value ", 20))
	}
	var m Model
	m.SetSize(80, 30)
	m.SetText("header")
	b.ResetTimer()
	for b.Loop() {
		m.Append(page.String())
	}
}

func TestControlCharacters(t *testing.T) {
	var m Model
	m.SetSize(40, 5)
	m.SetText("a \x1b[2J b")
	if got := m.View()[0]; got != "a �[2J b" {
		t.Fatalf("view = %q", got)
	}
}
