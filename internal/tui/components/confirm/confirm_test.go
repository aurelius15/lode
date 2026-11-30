package confirm

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"github.com/aurelius15/lode/internal/tui/theme"
)

func init() { lipgloss.SetColorProfile(termenv.Ascii) }

func keys(m *Model, ks ...tea.KeyMsg) Result {
	r := None
	for _, k := range ks {
		r, _ = m.Update(k)
	}
	return r
}

func runes(s string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }

var (
	enter = tea.KeyMsg{Type: tea.KeyEnter}
	esc   = tea.KeyMsg{Type: tea.KeyEsc}
)

func TestYesNo(t *testing.T) {
	m := New(theme.New(), Options{Title: "Run on prod?", Body: []string{"update orders"}, Verb: "run", Danger: true})
	if r := keys(&m, enter, runes("x"), runes("q")); r != None {
		t.Fatalf("enter / other keys must not confirm: %v", r)
	}
	if r := keys(&m, runes("y")); r != Confirmed {
		t.Fatalf("y: %v", r)
	}
	for _, k := range []tea.KeyMsg{runes("n"), esc} {
		m := New(theme.New(), Options{})
		if r := keys(&m, k); r != Cancelled {
			t.Fatalf("%s: %v", k, r)
		}
	}
	v := ansi.Strip(m.View(100))
	for _, want := range []string{"Run on prod?", "update orders", "y run", "n/esc cancel", "╭"} {
		if !strings.Contains(v, want) {
			t.Errorf("view lacks %q:\n%s", want, v)
		}
	}
}

func TestTyped(t *testing.T) {
	m := New(theme.New(), Options{Kind: Typed, Title: "Reset offsets", Expect: "billing", Verb: "reset"})
	m.Focus()
	if r := keys(&m, runes("bill"), enter); r != None {
		t.Fatalf("partial name confirmed: %v", r)
	}
	if v := ansi.Strip(m.View(80)); !strings.Contains(v, "type billing exactly") || !strings.Contains(v, "type billing to reset") {
		t.Fatalf("view:\n%s", v)
	}
	if r := keys(&m, runes("ing"), enter); r != Confirmed || m.Value() != "billing" {
		t.Fatalf("full name: %v %q", r, m.Value())
	}
}

func TestInput(t *testing.T) {
	m := New(theme.New(), Options{Kind: Input, Title: "Export CSV", Value: "~/Downloads/x.csv", Verb: "export"})
	m.Focus()
	if r := keys(&m, tea.KeyMsg{Type: tea.KeyBackspace}, runes("v"), runes("y")); r != None {
		t.Fatalf("typing y in an input must not confirm: %v", r)
	}
	if r := keys(&m, enter); r != Confirmed || m.Value() != "~/Downloads/x.csvy" {
		t.Fatalf("enter: %v %q", r, m.Value())
	}
	empty := New(theme.New(), Options{Kind: Input})
	empty.Focus()
	if r := keys(&empty, enter); r != None {
		t.Fatalf("empty value confirmed: %v", r)
	}
}

func TestViewFits(t *testing.T) {
	m := New(theme.New(), Options{Title: strings.Repeat("long title ", 20), Body: []string{strings.Repeat("x", 300), "line\x1b[2Jclear"}})
	for _, w := range []int{40, 78, 118, 198} {
		v := m.View(w)
		if got := lipgloss.Width(v); got > w {
			t.Errorf("width %d: box is %d wide", w, got)
		}
		if strings.Contains(v, "\x1b[2J") {
			t.Error("control sequence reached the terminal")
		}
	}
}
