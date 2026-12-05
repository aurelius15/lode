// Package form is a small dialog of labelled fields drawn over the current
// view (the Kafka produce form and start-position picker, the M5
// offset-reset wizard, the home screen's add-connection form). It takes
// every key while open (SPEC §6.2 focus rule).
//
// Keys: `tab` / `shift+tab` move between fields (`↑` `↓` too, outside
// multi-line fields); `ctrl+s` submits from anywhere; `enter` submits from
// a single-line field when Options.EnterSubmits is set and moves to the
// next field otherwise, and inserts a line break in a multi-line field;
// `←` `→` (or space) change a choice; `esc` cancels.
package form

import (
	"strings"

	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/theme"
)

// Kind is a field kind.
type Kind int

// Field kinds.
const (
	// Text is a one-line input.
	Text Kind = iota
	// Multiline is a text area.
	Multiline
	// Choice picks one of Options with ← →.
	Choice
)

// Field describes one field.
type Field struct {
	Label       string
	Kind        Kind
	Value       string
	Placeholder string
	// Options are the values of a Choice; Value selects the initial one.
	Options []string
	// Lines is the preferred height of a Multiline field (default 4); it
	// shrinks when the terminal is short.
	Lines int
	// Disabled fields are shown dimmed and skipped by the focus.
	Disabled bool
	// Hidden fields are not shown and skipped by the focus; they keep
	// their value.
	Hidden bool
}

// Options configures a form.
type Options struct {
	Title string
	// Body lines are shown above the fields.
	Body   []string
	Fields []Field
	// Verb names the submit action in the hints ("send", "start").
	Verb string
	// EnterSubmits makes enter in a single-line field submit the form.
	EnterSubmits bool
	// Hints are extra key hints shown after the submit hint (keys the
	// owner handles before calling Update, such as ctrl+t).
	Hints []components.Hint
}

// Result says what a message did.
type Result int

// Results of Update.
const (
	// None: the form stays open.
	None Result = iota
	// Submitted: the user submitted; read the values.
	Submitted
	// Cancelled: the user dismissed the form.
	Cancelled
	// Changed: a choice changed (the owner may enable or relabel fields).
	Changed
)

type field struct {
	Field
	input  textinput.Model
	area   textarea.Model
	choice int
}

// Model is an open form.
type Model struct {
	theme  *theme.Theme
	opts   Options
	fields []*field
	focus  int
	err    string
	note   string
}

const (
	minInner     = 40
	maxInner     = 76
	defaultLines = 4
	// maxMsgLines bounds the wrapped error or note line.
	maxMsgLines = 3
)

// New returns a form. Call Focus to start the cursor.
func New(t *theme.Theme, o Options) Model {
	if o.Verb == "" {
		o.Verb = "submit"
	}
	m := Model{theme: t, opts: o, focus: -1}
	style := textarea.Style{
		Base:        lipgloss.NewStyle(),
		CursorLine:  lipgloss.NewStyle(),
		EndOfBuffer: t.Dim,
		Placeholder: t.Dim,
		Text:        t.Text,
	}
	for _, f := range o.Fields {
		fl := &field{Field: f}
		switch f.Kind {
		case Text:
			ti := components.NewTextInput()
			ti.Prompt = ""
			ti.Placeholder = f.Placeholder
			ti.SetValue(f.Value)
			ti.CursorEnd()
			ti.PlaceholderStyle = t.Dim
			ti.TextStyle = t.Text
			fl.input = ti
		case Multiline:
			ta := components.NewTextArea()
			ta.ShowLineNumbers = false
			ta.Prompt = ""
			ta.Placeholder = f.Placeholder
			ta.CharLimit = 0
			ta.MaxHeight = 0
			ta.MaxWidth = 0
			ta.FocusedStyle, ta.BlurredStyle = style, style
			ta.SetValue(f.Value)
			ta.Blur()
			fl.area = ta
			if fl.Lines <= 0 {
				fl.Lines = defaultLines
			}
		case Choice:
			for i, opt := range f.Options {
				if opt == f.Value {
					fl.choice = i
				}
			}
		}
		m.fields = append(m.fields, fl)
	}
	return m
}

// Focus focuses the first enabled field.
func (m *Model) Focus() tea.Cmd {
	return m.focusField(m.next(-1, 1))
}

// Focused returns the index of the focused field (-1 for none).
func (m *Model) Focused() int { return m.focus }

// Value returns the text of field i (the selected option of a choice).
func (m *Model) Value(i int) string {
	f := m.fields[i]
	switch f.Kind {
	case Multiline:
		return f.area.Value()
	case Choice:
		if f.choice < len(f.Options) {
			return f.Options[f.choice]
		}
		return ""
	}
	return f.input.Value()
}

// Choice returns the selected option index of choice field i.
func (m *Model) Choice(i int) int { return m.fields[i].choice }

// SetValue replaces the text of field i.
func (m *Model) SetValue(i int, s string) {
	f := m.fields[i]
	switch f.Kind {
	case Multiline:
		f.area.SetValue(s)
	case Text:
		f.input.SetValue(s)
		f.input.CursorEnd()
	}
}

// SetLabel changes the label and placeholder of field i.
func (m *Model) SetLabel(i int, label, placeholder string) {
	f := m.fields[i]
	f.Label, f.Placeholder = label, placeholder
	f.input.Placeholder = placeholder
	f.area.Placeholder = placeholder
}

// SetDisabled enables or disables field i.
func (m *Model) SetDisabled(i int, disabled bool) { m.fields[i].Disabled = disabled }

// SetHidden shows or hides field i. Hiding the focused field moves the
// focus to the next shown one.
func (m *Model) SetHidden(i int, hidden bool) tea.Cmd {
	m.fields[i].Hidden = hidden
	if hidden && i == m.focus {
		return m.focusField(m.next(i, 1))
	}
	return nil
}

// SetMasked shows the text of single-line field i as dots (for input that
// may be a secret) or in clear.
func (m *Model) SetMasked(i int, masked bool) {
	f := &m.fields[i].input
	if masked {
		f.EchoMode, f.EchoCharacter = textinput.EchoPassword, '•'
	} else {
		f.EchoMode = textinput.EchoNormal
	}
}

// SetOptions replaces the options of choice field i, keeping the selected
// index when it still exists.
func (m *Model) SetOptions(i int, opts []string) {
	f := m.fields[i]
	f.Options = opts
	if f.choice >= len(opts) {
		f.choice = 0
	}
}

// SetError shows an error line (empty clears it).
func (m *Model) SetError(s string) { m.err, m.note = s, "" }

// SetNote shows an informational line (empty clears it).
func (m *Model) SetNote(s string) { m.note, m.err = s, "" }

// next returns the next enabled, shown field after i in direction d,
// wrapping; -1 when there is none.
func (m *Model) next(i, d int) int {
	n := len(m.fields)
	for k := 1; k <= n; k++ {
		j := ((i+d*k)%n + n) % n
		if f := m.fields[j]; !f.Disabled && !f.Hidden {
			return j
		}
	}
	return -1
}

func (m *Model) focusField(i int) tea.Cmd {
	if m.focus >= 0 && m.focus < len(m.fields) {
		f := m.fields[m.focus]
		f.input.Blur()
		f.area.Blur()
	}
	m.focus = i
	if i < 0 {
		return nil
	}
	f := m.fields[i]
	switch f.Kind {
	case Text:
		return f.input.Focus()
	case Multiline:
		return f.area.Focus()
	}
	return nil
}

func (m *Model) move(d int) tea.Cmd {
	if j := m.next(m.focus, d); j >= 0 {
		return m.focusField(j)
	}
	return nil
}

// Update handles a message; keys never leak to the view behind.
func (m *Model) Update(msg tea.Msg) (Result, tea.Cmd) {
	k, ok := msg.(tea.KeyMsg)
	if !ok {
		return None, m.forward(msg) // cursor blinks
	}
	if m.focus >= 0 && (m.fields[m.focus].Disabled || m.fields[m.focus].Hidden) {
		m.focus = m.next(m.focus, 1)
	}
	var f *field
	if m.focus >= 0 {
		f = m.fields[m.focus]
	}
	switch k.String() {
	case "esc":
		return Cancelled, nil
	case "ctrl+s":
		return Submitted, nil
	case "tab":
		return None, m.move(1)
	case "shift+tab":
		return None, m.move(-1)
	}
	if f == nil {
		return None, nil
	}
	m.err = ""
	switch f.Kind {
	case Text, Choice:
		switch k.String() {
		case "enter":
			if m.opts.EnterSubmits {
				return Submitted, nil
			}
			return None, m.move(1)
		case "up":
			return None, m.move(-1)
		case "down":
			return None, m.move(1)
		}
		if f.Kind == Choice {
			return m.choose(f, k.String())
		}
		var cmd tea.Cmd
		f.input, cmd = f.input.Update(msg)
		return None, cmd
	case Multiline:
		var cmd tea.Cmd
		f.area, cmd = f.area.Update(msg)
		return None, cmd
	}
	return None, nil
}

func (m *Model) choose(f *field, key string) (Result, tea.Cmd) {
	n := len(f.Options)
	if n == 0 {
		return None, nil
	}
	switch key {
	case "right", "l", " ":
		f.choice = (f.choice + 1) % n
	case "left", "h":
		f.choice = (f.choice + n - 1) % n
	default:
		return None, nil
	}
	return Changed, nil
}

func (m *Model) forward(msg tea.Msg) tea.Cmd {
	if m.focus < 0 {
		return nil
	}
	f := m.fields[m.focus]
	var cmd tea.Cmd
	switch f.Kind {
	case Text:
		f.input, cmd = f.input.Update(msg)
	case Multiline:
		f.area, cmd = f.area.Update(msg)
	}
	return cmd
}

// View renders the box within maxWidth × maxHeight cells; multi-line
// fields shrink to fit.
func (m *Model) View(maxWidth, maxHeight int) string {
	t := m.theme
	inner := min(max(maxWidth-6, minInner), maxInner, max(maxWidth-6, 10))
	labelW := 0
	for _, f := range m.fields {
		if !f.Hidden {
			labelW = max(labelW, lipgloss.Width(f.Label))
		}
	}
	valueW := max(inner-labelW-2, 8)

	var msg []string
	msgSt := t.Error
	switch {
	case m.err != "":
		msg = wrapMsg(m.err, inner)
	case m.note != "":
		msg, msgSt = wrapMsg(m.note, inner), t.OK
	default:
		msg = []string{""}
	}

	// Rows besides the multi-line fields: border 2, title, body, blank,
	// one per single-line field, blank, message, hints.
	fixed := 2 + 1 + len(m.opts.Body) + 1 + 1 + len(msg) + 1
	want := 0
	for _, f := range m.fields {
		switch {
		case f.Hidden:
		case f.Kind == Multiline:
			want += f.Lines
		default:
			fixed++
		}
	}
	spare := maxHeight - fixed
	heights := make([]int, len(m.fields))
	for i, f := range m.fields {
		if f.Kind != Multiline || f.Hidden {
			continue
		}
		h := f.Lines
		if want > 0 && spare < want {
			h = max(f.Lines*max(spare, 0)/want, 1)
		}
		heights[i] = h
	}

	lines := []string{t.Title.Render(components.Fit(decode.SingleLine(m.opts.Title), inner))}
	for _, b := range m.opts.Body {
		lines = append(lines, components.Fit(decode.SingleLine(b), inner))
	}
	lines = append(lines, "")
	for i, f := range m.fields {
		if f.Hidden {
			continue
		}
		lst := t.Dim
		switch {
		case i == m.focus:
			lst = t.Key
		case !f.Disabled:
			lst = t.Text
		}
		label := lst.Render(components.PadRight(f.Label, labelW)) + "  "
		pad := strings.Repeat(" ", labelW+2)
		switch f.Kind {
		case Text:
			f.input.Width = max(valueW-1, 4)
			v := f.input.View()
			if f.Disabled {
				v = t.Dim.Render(components.Fit(decode.SingleLine(f.input.Placeholder), valueW))
			}
			lines = append(lines, label+components.Fit(v, valueW))
		case Choice:
			opt := ""
			if f.choice < len(f.Options) {
				opt = f.Options[f.choice]
			}
			v := "◂ " + opt + " ▸"
			if i == m.focus {
				v = t.Accent.Render("◂ ") + t.Bold.Render(opt) + t.Accent.Render(" ▸")
			}
			lines = append(lines, label+components.Fit(v, valueW))
		case Multiline:
			f.area.SetWidth(valueW)
			f.area.SetHeight(heights[i])
			for j, l := range strings.Split(f.area.View(), "\n") {
				if j >= heights[i] {
					break
				}
				prefix := pad
				if j == 0 {
					prefix = label
				}
				lines = append(lines, prefix+components.Fit(l, valueW))
			}
		}
	}
	lines = append(lines, "")
	for _, l := range msg {
		lines = append(lines, msgSt.Render(l))
	}
	submit := components.Hint{Key: "ctrl+s", Desc: m.opts.Verb}
	if m.opts.EnterSubmits {
		submit.Key = "enter"
	}
	hints := append(append([]components.Hint{submit}, m.opts.Hints...),
		components.Hint{Key: "tab", Desc: "next field"}, components.Hint{Key: "esc", Desc: "close"})
	lines = append(lines, components.Fit(components.Hints(t, hints), inner))
	for i, l := range lines {
		lines[i] = components.Fit(l, inner)
	}
	box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).Padding(0, 2).BorderForeground(t.Accent.GetForeground())
	return box.Render(strings.Join(lines, "\n"))
}

// wrapMsg wraps an error or note to at most maxMsgLines lines of w cells;
// a longer text ends with "…".
func wrapMsg(s string, w int) []string {
	lines := components.Wrap(decode.SingleLine(s), w)
	if len(lines) > maxMsgLines {
		lines = lines[:maxMsgLines]
		lines[maxMsgLines-1] = components.Fit(lines[maxMsgLines-1]+"…", w)
	}
	for i, l := range lines {
		lines[i] = components.Fit(l, w)
	}
	return lines
}

// Over draws the form centred over base (width × height cells).
func (m *Model) Over(base string, width, height int) string {
	return components.Overlay(base, m.View(width-2, height), width, height)
}
