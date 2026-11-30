// Package confirm is the dialog shared by every confirmation and short
// prompt (SPEC §7.2): a box drawn over the current view that takes all
// keys while open.
//
//   - YesNo: `y` confirms, `n` / `esc` cancel; other keys are ignored, so a
//     stray `enter` never confirms a destructive action.
//   - Typed: the user types the target's name exactly (prod offset resets,
//     terminating sessions); `enter` confirms, `esc` cancels.
//   - Input: a one-line value such as a file path; `enter` confirms a
//     non-empty value, `esc` cancels.
package confirm

import (
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/theme"
)

// Kind is the kind of dialog.
type Kind int

// Dialog kinds.
const (
	YesNo Kind = iota
	Typed
	Input
)

// Result says what a key did.
type Result int

// Results of Update.
const (
	// None: the dialog stays open.
	None Result = iota
	// Confirmed: the user confirmed; Value holds the input (Typed, Input).
	Confirmed
	// Cancelled: the user dismissed the dialog.
	Cancelled
)

// Options configures a dialog.
type Options struct {
	Kind  Kind
	Title string
	// Body lines; they are made safe for the terminal and cut to the box.
	Body []string
	// Verb names the confirmed action in the key hints ("run", "export").
	Verb string
	// Expect is the text a Typed dialog wants.
	Expect string
	// Value is the initial value of an Input dialog.
	Value string
	// Danger draws the box in the error colour.
	Danger bool
}

// Model is an open dialog.
type Model struct {
	theme *theme.Theme
	opts  Options
	input textinput.Model
	err   string
}

// minWidth is the narrowest box content.
const minWidth = 36

// New returns a dialog. Call Focus to start the cursor of text dialogs.
func New(t *theme.Theme, o Options) Model {
	if o.Verb == "" {
		o.Verb = "confirm"
	}
	ti := textinput.New()
	ti.Prompt = "> "
	ti.CharLimit = 4096
	switch o.Kind {
	case Typed:
		ti.Placeholder = o.Expect
	case Input:
		ti.SetValue(o.Value)
		ti.CursorEnd()
	}
	return Model{theme: t, opts: o, input: ti}
}

// Kind returns the dialog's kind.
func (m *Model) Kind() Kind { return m.opts.Kind }

// Focus focuses the text input (Typed, Input).
func (m *Model) Focus() tea.Cmd {
	if m.opts.Kind == YesNo {
		return nil
	}
	return m.input.Focus()
}

// Value returns the typed text.
func (m *Model) Value() string { return m.input.Value() }

// Update handles a message; keys never leak to the view behind.
func (m *Model) Update(msg tea.Msg) (Result, tea.Cmd) {
	k, ok := msg.(tea.KeyMsg)
	if !ok {
		var cmd tea.Cmd
		if m.opts.Kind != YesNo {
			m.input, cmd = m.input.Update(msg) // cursor blink
		}
		return None, cmd
	}
	if k.Type == tea.KeyEsc {
		return Cancelled, nil
	}
	switch m.opts.Kind {
	case YesNo:
		switch k.String() {
		case "y", "Y":
			return Confirmed, nil
		case "n", "N":
			return Cancelled, nil
		}
		return None, nil
	case Typed:
		if k.Type == tea.KeyEnter {
			if m.input.Value() == m.opts.Expect {
				return Confirmed, nil
			}
			m.err = "type " + m.opts.Expect + " exactly"
			return None, nil
		}
	case Input:
		if k.Type == tea.KeyEnter {
			if strings.TrimSpace(m.input.Value()) != "" {
				return Confirmed, nil
			}
			m.err = "enter a value"
			return None, nil
		}
	}
	m.err = ""
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return None, cmd
}

// View renders the box, at most maxWidth cells wide.
func (m *Model) View(maxWidth int) string {
	t := m.theme
	inner := max(min(maxWidth-6, 72), minWidth) // border and padding
	inner = min(inner, max(maxWidth-6, 10))
	box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).Padding(0, 2)
	title := t.Title
	if m.opts.Danger {
		box = box.BorderForeground(t.Error.GetForeground())
		title = t.Error.Bold(true)
	} else {
		box = box.BorderForeground(t.Accent.GetForeground())
	}
	lines := []string{title.Render(components.Fit(decode.SingleLine(m.opts.Title), inner)), ""}
	for _, l := range m.opts.Body {
		lines = append(lines, components.Fit(decode.SingleLine(l), inner))
	}
	var hints []components.Hint
	switch m.opts.Kind {
	case YesNo:
		hints = []components.Hint{{Key: "y", Desc: m.opts.Verb}, {Key: "n/esc", Desc: "cancel"}}
	case Typed:
		lines = append(lines, "", components.Fit("type "+decode.SingleLine(m.opts.Expect)+" to "+m.opts.Verb, inner))
		fallthrough
	case Input:
		if m.opts.Kind == Input {
			lines = append(lines, "")
		}
		m.input.Width = max(inner-lipgloss.Width(m.input.Prompt)-1, 4)
		lines = append(lines, components.Fit(m.input.View(), inner))
		hints = []components.Hint{{Key: "enter", Desc: m.opts.Verb}, {Key: "esc", Desc: "cancel"}}
	}
	if m.err != "" {
		lines = append(lines, t.Error.Render(components.Fit(m.err, inner)))
	}
	lines = append(lines, "", components.Fit(components.Hints(t, hints), inner))
	return box.Render(strings.Join(lines, "\n"))
}

// Over draws the dialog centred over base (width × height cells).
func (m *Model) Over(base string, width, height int) string {
	return components.Overlay(base, m.View(width-2), width, height)
}
