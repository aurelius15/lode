package form

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/aurelius15/lode/internal/tui/theme"
)

func key(s string) tea.KeyMsg {
	switch s {
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	case "tab":
		return tea.KeyMsg{Type: tea.KeyTab}
	case "shift+tab":
		return tea.KeyMsg{Type: tea.KeyShiftTab}
	case "ctrl+s":
		return tea.KeyMsg{Type: tea.KeyCtrlS}
	case "right":
		return tea.KeyMsg{Type: tea.KeyRight}
	case "left":
		return tea.KeyMsg{Type: tea.KeyLeft}
	case "down":
		return tea.KeyMsg{Type: tea.KeyDown}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
}

func typeText(m *Model, s string) {
	for _, r := range s {
		if r == '\n' {
			m.Update(key("enter"))
			continue
		}
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
}

func produceForm() Model {
	m := New(theme.New(), Options{
		Title: "Produce to orders",
		Verb:  "send",
		Fields: []Field{
			{Label: "key", Placeholder: "none"},
			{Label: "value", Kind: Multiline},
			{Label: "headers", Kind: Multiline, Lines: 2},
			{Label: "partition", Placeholder: "auto"},
		},
	})
	m.Focus()
	return m
}

func TestFormFieldsAndSubmit(t *testing.T) {
	m := produceForm()
	if m.Focused() != 0 {
		t.Fatalf("focus = %d", m.Focused())
	}
	typeText(&m, "order-1")
	// enter in a single-line field moves on (EnterSubmits is off).
	if res, _ := m.Update(key("enter")); res != None || m.Focused() != 1 {
		t.Fatalf("enter: %v, focus %d", res, m.Focused())
	}
	typeText(&m, "{\n\"a\": 1\n}") // enter is a line break in a text area
	if m.Focused() != 1 {
		t.Fatal("enter left the multi-line field")
	}
	m.Update(key("tab"))
	typeText(&m, "trace=1\nq=2")
	m.Update(key("tab"))
	typeText(&m, "q") // plain keys are text, never global
	m.Update(key("shift+tab"))
	if m.Focused() != 2 {
		t.Fatalf("shift+tab: focus %d", m.Focused())
	}
	if res, _ := m.Update(key("ctrl+s")); res != Submitted {
		t.Fatalf("ctrl+s: %v", res)
	}
	if m.Value(0) != "order-1" || m.Value(1) != "{\n\"a\": 1\n}" || m.Value(2) != "trace=1\nq=2" || m.Value(3) != "q" {
		t.Fatalf("values: %q %q %q %q", m.Value(0), m.Value(1), m.Value(2), m.Value(3))
	}
	if res, _ := m.Update(key("esc")); res != Cancelled {
		t.Fatalf("esc: %v", res)
	}
}

func TestFormChoiceAndDisabled(t *testing.T) {
	m := New(theme.New(), Options{
		Title:        "Start position",
		EnterSubmits: true,
		Fields: []Field{
			{Label: "from", Kind: Choice, Options: []string{"newest", "newest − N", "oldest"}, Value: "oldest"},
			{Label: "N", Disabled: true},
			{Label: "partition", Value: "all"},
		},
	})
	m.Focus()
	if m.Value(0) != "oldest" || m.Choice(0) != 2 {
		t.Fatalf("initial choice %q", m.Value(0))
	}
	if res, _ := m.Update(key("right")); res != Changed || m.Value(0) != "newest" {
		t.Fatalf("right: %v %q", res, m.Value(0))
	}
	m.Update(key("left"))
	m.Update(key("left"))
	if m.Value(0) != "newest − N" {
		t.Fatalf("left: %q", m.Value(0))
	}
	// Disabled fields are skipped.
	m.Update(key("tab"))
	if m.Focused() != 2 {
		t.Fatalf("tab skipped to %d", m.Focused())
	}
	m.SetDisabled(1, false)
	m.Update(key("tab"))
	m.Update(key("tab"))
	if m.Focused() != 1 {
		t.Fatalf("enabled field not reached: %d", m.Focused())
	}
	typeText(&m, "100")
	if res, _ := m.Update(key("enter")); res != Submitted || m.Value(1) != "100" {
		t.Fatalf("enter: %v %q", res, m.Value(1))
	}
}

func TestFormViewFits(t *testing.T) {
	m := produceForm()
	m.SetError(strings.Repeat("a long error ", 20))
	for _, sz := range [][2]int{{78, 22}, {118, 28}, {58, 8}} {
		box := m.View(sz[0], sz[1])
		if w := lipgloss.Width(box); w > sz[0] {
			t.Errorf("%v: box is %d wide", sz, w)
		}
		lines := strings.Split(box, "\n")
		if sz[1] >= 20 && len(lines) > sz[1] {
			t.Errorf("%v: box is %d tall", sz, len(lines))
		}
		for i, l := range lines {
			if lipgloss.Width(l) != lipgloss.Width(lines[0]) {
				t.Errorf("%v: line %d is ragged: %q", sz, i, ansi.Strip(l))
			}
		}
	}
	m.SetNote("sent to p3 @ 4123987")
	if v := ansi.Strip(m.View(100, 30)); !strings.Contains(v, "sent to p3 @ 4123987") || !strings.Contains(v, "ctrl+s send") {
		t.Fatalf("note / hints missing:\n%s", v)
	}
}
