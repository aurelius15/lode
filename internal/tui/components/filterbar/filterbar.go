// Package filterbar is the `/` filter input shared by every list (SPEC
// §6.1): substring, case-insensitive, `esc` clears.
//
// While it has focus it takes all plain keys (SPEC §6.2 focus rule);
// `enter` keeps the text and leaves the input, `esc` clears it, `↑` / `↓`
// are left to the list so the selection can move while typing.
package filterbar

import (
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/theme"
)

// Result says what a key did to the filter.
type Result int

// Results of Update.
const (
	// None: the message did not concern the filter value (cursor blink).
	None Result = iota
	// Changed: the text may have changed; re-apply the filter.
	Changed
	// Applied: enter left the input, keeping the text.
	Applied
	// Cleared: esc cleared the text and left the input.
	Cleared
	// Move: an arrow key the owner should use to move its selection.
	Move
)

// Model is a filter input.
type Model struct {
	theme *theme.Theme
	input textinput.Model
	// hint names what the input does ("filter", "match pattern (glob)").
	hint string
}

// New returns an empty filter.
func New(t *theme.Theme) Model {
	ti := components.NewTextInput()
	ti.Prompt = "/ "
	ti.Placeholder = "filter"
	ti.CharLimit = 128
	return Model{theme: t, input: ti, hint: "filter"}
}

// SetHint replaces "filter" in the placeholder and the idle row (the Redis
// Keys tab's "/" sets a MATCH pattern instead).
func (m *Model) SetHint(s string) {
	m.hint = s
	m.input.Placeholder = s
}

// SetValue replaces the text without changing the focus.
func (m *Model) SetValue(s string) { m.input.SetValue(s) }

// Focus gives the input focus.
func (m *Model) Focus() tea.Cmd { return m.input.Focus() }

// Focused reports whether the input has focus.
func (m *Model) Focused() bool { return m.input.Focused() }

// Value returns the filter text.
func (m *Model) Value() string { return m.input.Value() }

// Query returns the trimmed, lower-cased filter text for matching.
func (m *Model) Query() string { return strings.ToLower(strings.TrimSpace(m.input.Value())) }

// Clear empties the filter and leaves the input.
func (m *Model) Clear() {
	m.input.Blur()
	m.input.SetValue("")
}

// SetWidth sets the width of the text field.
func (m *Model) SetWidth(w int) { m.input.Width = max(w, 10) }

// Update handles a message while the input has focus.
func (m *Model) Update(msg tea.Msg) (Result, tea.Cmd) {
	if k, ok := msg.(tea.KeyMsg); ok {
		switch k.Type {
		case tea.KeyEsc:
			m.Clear()
			return Cleared, nil
		case tea.KeyEnter:
			m.input.Blur()
			return Applied, nil
		case tea.KeyUp, tea.KeyDown:
			return Move, nil
		}
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		return Changed, cmd
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return None, cmd
}

// View renders the filter row: the input while focused, the applied text,
// or a dim "/ filter" hint.
func (m *Model) View() string {
	t := m.theme
	switch {
	case m.input.Focused():
		return m.input.View()
	case m.input.Value() != "":
		return t.Accent.Render("/ ") + t.Text.Render(m.input.Value()) + t.Dim.Render("  esc clears")
	default:
		return t.Dim.Render("/ " + m.hint)
	}
}

// Matches reports whether any of the fields contains the query q (as
// returned by Query).
func Matches(q string, fields ...string) bool {
	if q == "" {
		return true
	}
	for _, f := range fields {
		if strings.Contains(strings.ToLower(f), q) {
			return true
		}
	}
	return false
}
