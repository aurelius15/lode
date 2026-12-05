package suggest

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/aurelius15/lode/internal/complete"
	"github.com/aurelius15/lode/internal/tui/theme"
)

func items(n int) []complete.Item {
	out := make([]complete.Item, n)
	for i := range out {
		out[i] = complete.Item{Text: fmt.Sprintf("item%02d", i), Label: fmt.Sprintf("item%02d", i), Detail: "column"}
	}
	return out
}

func key(t tea.KeyType) tea.KeyMsg { return tea.KeyMsg{Type: t} }

func TestKeys(t *testing.T) {
	m := New(theme.New())
	if m.Open() || m.Key(key(tea.KeyTab)) != Pass {
		t.Fatal("a closed list takes keys")
	}
	m.Show(items(20), "")
	if got := m.Key(key(tea.KeyEnter)); got != Pass {
		t.Errorf("enter before moving: %v", got)
	}
	if got := m.Key(key(tea.KeyRunes)); got != Pass {
		t.Errorf("runes: %v", got)
	}
	if it, _ := m.Selected(); it.Text != "item00" || m.Key(key(tea.KeyTab)) != Accept {
		t.Errorf("tab accepts the first item: %v", it)
	}
	m.Key(key(tea.KeyDown))
	m.Key(key(tea.KeyDown))
	m.Key(key(tea.KeyUp))
	if it, _ := m.Selected(); it.Text != "item01" || m.Key(key(tea.KeyEnter)) != Accept {
		t.Errorf("after moving: %v", it)
	}
	m.Key(key(tea.KeyPgDown))
	m.Key(key(tea.KeyPgDown))
	m.Key(key(tea.KeyPgDown))
	if it, _ := m.Selected(); it.Text != "item19" {
		t.Errorf("pgdn: %v", it)
	}
	// Narrowing the list keeps the highlighted item.
	m.Show(items(20)[15:], "")
	if it, _ := m.Selected(); it.Text != "item19" {
		t.Errorf("after Show: %v", it)
	}
	m.Show(items(3), "")
	if it, _ := m.Selected(); it.Text != "item00" || m.Key(key(tea.KeyEnter)) != Pass {
		t.Errorf("a new list starts over: %v", it)
	}
	if m.Key(key(tea.KeyEsc)) != Dismiss || m.Open() {
		t.Error("esc does not close")
	}
}

func TestViewAndPlacement(t *testing.T) {
	m := New(theme.New())
	m.Show(items(20), "loading…")
	box := m.View(80)
	lines := strings.Split(ansi.Strip(box), "\n")
	// Border, 8 rows, footer, border.
	if len(lines) != Rows+3 || !strings.Contains(lines[Rows+1], "1 of 20 · loading…") {
		t.Fatalf("box:\n%s", ansi.Strip(box))
	}
	for _, l := range lines {
		if lipgloss.Width(l) != lipgloss.Width(lines[0]) {
			t.Fatalf("ragged box:\n%s", ansi.Strip(box))
		}
	}
	if !strings.Contains(lines[1], "item00  column") {
		t.Errorf("row: %q", lines[1])
	}

	base := strings.TrimSuffix(strings.Repeat(strings.Repeat(".", 40)+"\n", 30), "\n")
	// Below the word when it fits, the labels under the word.
	out := strings.Split(ansi.Strip(m.Over(base, 40, 30, 10, 2)), "\n")
	if !strings.HasPrefix(out[3], strings.Repeat(".", 8)+"┌") || !strings.HasPrefix(out[4], strings.Repeat(".", 8)+"│ item00") {
		t.Errorf("below:\n%s", strings.Join(out, "\n"))
	}
	// Above it otherwise; never on the last column (a frame's border).
	out = strings.Split(ansi.Strip(m.Over(base, 40, 30, 38, 28)), "\n")
	w := lipgloss.Width(lines[0])
	if !strings.HasPrefix(out[28-len(lines)], strings.Repeat(".", 40-w-1)+"┌") || out[28] != strings.Repeat(".", 40) {
		t.Errorf("above:\n%s", strings.Join(out, "\n"))
	}
	for i, l := range out {
		if lipgloss.Width(l) != 40 {
			t.Errorf("line %d is %d wide", i, lipgloss.Width(l))
		}
	}
	// Control characters in names never reach the terminal.
	m.Show([]complete.Item{{Text: "x", Label: "a\x1b[2Jb", Detail: "\x07"}}, "")
	if v := m.View(40); strings.Contains(v, "\x1b[2J") || strings.Contains(v, "\x07") {
		t.Errorf("raw control characters: %q", v)
	}
}
