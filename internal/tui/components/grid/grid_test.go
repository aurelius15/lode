package grid

import (
	"fmt"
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

func press(t tea.KeyType) tea.KeyMsg { return tea.KeyMsg{Type: t} }

// wide builds a grid with n columns and r rows.
func wide(n, r, w, h int) Model {
	m := New(theme.New())
	cols := make([]string, n)
	for i := range cols {
		cols[i] = fmt.Sprintf("col_%02d", i+1)
	}
	rows := make([][]Cell, r)
	for i := range rows {
		rows[i] = make([]Cell, n)
		for j := range rows[i] {
			rows[i][j] = Cell{Text: fmt.Sprintf("r%dc%d", i+1, j+1)}
		}
	}
	m.SetData(cols, rows)
	m.SetSize(w, h)
	return m
}

func TestRendering(t *testing.T) {
	m := New(theme.New())
	m.SetData([]string{"id", "name", "note"}, [][]Cell{
		{{Text: "1", Right: true}, {Text: "alice"}, {Null: true}},
		{{Text: "10", Right: true}, {Text: strings.Repeat("x", 60)}, {Text: "line\nbreak \x1b[2J"}},
	})
	m.SetSize(80, 5)
	got := m.View()
	for i, l := range got {
		got[i] = strings.TrimRight(ansi.Strip(l), " ")
	}
	want := []string{
		"  id  name                                      note",
		"▸  1  alice                                     NULL",
		"  10  xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx…  line↵break �[2J",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestHorizontalScroll(t *testing.T) {
	m := wide(50, 3, 60, 5)
	first, last := m.VisibleColumns()
	if first != 0 || last >= 49 {
		t.Fatalf("visible %d..%d", first, last)
	}
	for range 20 {
		m.Update(press(tea.KeyRight))
	}
	if _, col := m.Cursor(); col != 20 {
		t.Fatalf("col = %d", col)
	}
	first, last = m.VisibleColumns()
	if first > 20 || last < 20 {
		t.Fatalf("cursor column 20 not visible: %d..%d", first, last)
	}
	header := ansi.Strip(m.View()[0])
	if !strings.Contains(header, "col_21") {
		t.Fatalf("header %q lacks the cursor column", header)
	}
	for range 100 {
		m.Update(press(tea.KeyRight))
	}
	if _, col := m.Cursor(); col != 49 {
		t.Fatalf("col clamps at the last column, got %d", col)
	}
	if !strings.Contains(ansi.Strip(m.View()[0]), "col_50") {
		t.Fatal("last column not visible")
	}
	for range 100 {
		m.Update(press(tea.KeyLeft))
	}
	if first, _ := m.VisibleColumns(); first != 0 {
		t.Fatalf("scrolled back to %d", first)
	}
}

func TestVerticalScrollAndMouse(t *testing.T) {
	m := wide(3, 100, 60, 11) // header + 10 rows
	m.Update(press(tea.KeyPgDown))
	if row, _ := m.Cursor(); row != 9 {
		t.Fatalf("pgdown: row %d", row)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("G")})
	if row, _ := m.Cursor(); row != 99 {
		t.Fatalf("G: row %d", row)
	}
	lines := m.View()
	if len(lines) != 11 || !strings.Contains(ansi.Strip(lines[10]), "▸ r100c1") {
		t.Fatalf("last row not shown:\n%s", ansi.Strip(strings.Join(lines, "\n")))
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("g")})
	m.View()
	// Click the second column of the third visible row.
	header := ansi.Strip(m.View()[0])
	x := strings.Index(header, "col_02")
	m.Update(tea.MouseMsg{X: x + 1, Y: 3, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if row, col := m.Cursor(); row != 2 || col != 1 {
		t.Fatalf("click: %d,%d", row, col)
	}
	m.Update(tea.MouseMsg{Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
	if row, _ := m.Cursor(); row != 5 {
		t.Fatalf("wheel: row %d", row)
	}
	m.Update(tea.MouseMsg{Button: tea.MouseButtonWheelRight, Action: tea.MouseActionPress})
	if _, col := m.Cursor(); col != 2 {
		t.Fatalf("horizontal wheel: col %d", col)
	}
}

func TestViewWidth(t *testing.T) {
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(termenv.Ascii)
	m := wide(50, 30, 77, 12)
	m.Update(press(tea.KeyDown))
	for range 7 {
		m.Update(press(tea.KeyRight))
	}
	for i, l := range m.View() {
		if w := ansi.StringWidth(l); w > 77 {
			t.Errorf("line %d is %d wide", i, w)
		}
	}
}

func TestEmpty(t *testing.T) {
	m := New(theme.New())
	m.SetSize(40, 5)
	if m.View() != nil {
		t.Fatal("no columns renders nothing")
	}
	m.SetData([]string{"a"}, nil)
	if v := ansi.Strip(strings.Join(m.View(), "\n")); !strings.Contains(v, "(no rows)") {
		t.Fatalf("view %q", v)
	}
	m.Update(press(tea.KeyDown)) // must not panic
	m.Update(press(tea.KeyRight))
}

func TestClip(t *testing.T) {
	long := strings.Repeat("é", 2000)
	if got := clip(long); len(got) > maxCellBytes+len("…") || !strings.HasSuffix(got, "…") {
		t.Fatalf("clip kept %d bytes", len(got))
	}
}
