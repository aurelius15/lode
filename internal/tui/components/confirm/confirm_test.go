package confirm

import (
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/key"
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

func TestChoices(t *testing.T) {
	m := New(theme.New(), Options{Kind: Input, Title: "Export result", Value: "~/x.csv", Verb: "export",
		Choices: []string{"CSV", "JSON lines", "JSON"}, Choice: 1, ChoiceName: "format"})
	m.Focus()
	if m.Choice() != 1 {
		t.Fatalf("initial choice %d", m.Choice())
	}
	v := ansi.Strip(m.View(100))
	for _, want := range []string{"format  ◂ JSON lines ▸", "> ~/x.csv", "tab format · enter export · esc cancel"} {
		if !strings.Contains(v, want) {
			t.Errorf("view lacks %q:\n%s", want, v)
		}
	}
	shiftTab := tea.KeyMsg{Type: tea.KeyShiftTab}
	tab := tea.KeyMsg{Type: tea.KeyTab}
	for _, step := range []struct {
		k    tea.KeyMsg
		want int
	}{{tab, 2}, {tab, 0}, {shiftTab, 2}, {shiftTab, 1}} {
		if r := keys(&m, step.k); r != None || m.Choice() != step.want {
			t.Fatalf("%s: %v, choice %d, want %d", step.k, r, m.Choice(), step.want)
		}
	}
	if m.Value() != "~/x.csv" {
		t.Fatalf("tab changed the value: %q", m.Value())
	}
	m.SetValue("~/x.jsonl")
	if r := keys(&m, enter); r != Confirmed || m.Value() != "~/x.jsonl" || m.Choice() != 1 {
		t.Fatalf("enter: %v %q %d", r, m.Value(), m.Choice())
	}
	// An out-of-range Choice starts at the first option; without choices
	// tab is ordinary input and no choice line is drawn.
	if o := New(theme.New(), Options{Choices: []string{"a"}, Choice: 5}); o.Choice() != 0 {
		t.Fatalf("out of range choice %d", o.Choice())
	}
	plain := New(theme.New(), Options{Kind: Input, Value: "x"})
	plain.Focus()
	if r := keys(&plain, tab); r != None || plain.Choice() != 0 || strings.Contains(ansi.Strip(plain.View(80)), "◂") {
		t.Fatalf("no choices: %v\n%s", r, plain.View(80))
	}
}

// TestAlt: Options.Alt is a second way to confirm, shown after the
// confirming key's hint; it works with an empty input, and without it the
// same key is ordinary input.
func TestAlt(t *testing.T) {
	ctrlY := tea.KeyMsg{Type: tea.KeyCtrlY}
	alt := key.NewBinding(key.WithKeys("ctrl+y"), key.WithHelp("ctrl+y", "copy"))
	m := New(theme.New(), Options{Kind: Input, Title: "Export result", Value: "~/x.csv", Verb: "export",
		Choices: []string{"CSV", "JSON"}, ChoiceName: "format", Alt: alt})
	m.Focus()
	if v := ansi.Strip(m.View(100)); !strings.Contains(v, "tab format · enter export · ctrl+y copy · esc cancel") {
		t.Fatalf("hints:\n%s", v)
	}
	if r := keys(&m, tea.KeyMsg{Type: tea.KeyTab}, tea.KeyMsg{Type: tea.KeyCtrlU}, enter); r != None {
		t.Fatalf("enter with an empty value: %v", r)
	}
	if r := keys(&m, ctrlY); r != AltConfirmed || m.Choice() != 1 || m.Value() != "" {
		t.Fatalf("ctrl+y: %v %d %q", r, m.Choice(), m.Value())
	}
	if v := ansi.Strip(m.View(100)); strings.Contains(v, "enter a value") {
		t.Fatalf("error left after ctrl+y:\n%s", v)
	}
	yn := New(theme.New(), Options{Verb: "run", Alt: alt})
	if v := ansi.Strip(yn.View(100)); !strings.Contains(v, "y run · ctrl+y copy · n/esc cancel") {
		t.Fatalf("yes/no hints:\n%s", v)
	}
	if r := keys(&yn, ctrlY); r != AltConfirmed {
		t.Fatalf("yes/no ctrl+y: %v", r)
	}
	plain := New(theme.New(), Options{Kind: Input, Value: "x"})
	plain.Focus()
	if r := keys(&plain, ctrlY); r != None || strings.Contains(ansi.Strip(plain.View(80)), "ctrl+y") {
		t.Fatalf("no alt: %v\n%s", r, plain.View(80))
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
