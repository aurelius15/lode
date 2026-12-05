// Package suggest is the completion list shown under (or above) the word
// being typed in the Query editor and the Redis Console.
//
// The list opens while a word is typed (or on ctrl+space) and never takes
// a key it does not use: tab accepts the highlighted item, ↑ ↓ pgup pgdn
// move the highlight, enter accepts only once the highlight was moved
// (otherwise it is the input's enter: a new line, run), and esc closes
// the list. Every other key goes to the input, which then updates the
// list.
package suggest

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/aurelius15/lode/internal/complete"
	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/theme"
)

// Rows is how many items the list shows at once.
const Rows = 8

// Widest label and detail shown (longer ones are cut with …).
const (
	maxLabel  = 48
	maxDetail = 28
)

// Action is what a key did to the list.
type Action int

// Actions of Key.
const (
	// Pass: the key is not the list's; the input handles it.
	Pass Action = iota
	// Moved: the highlight moved.
	Moved
	// Accept: insert the highlighted item.
	Accept
	// Dismiss: the list closed.
	Dismiss
)

// Model is the list. The zero value is closed; use New.
type Model struct {
	theme  *theme.Theme
	items  []complete.Item
	sel    int
	top    int
	picked bool // the highlight was moved: enter accepts
	note   string
}

// New returns a closed list.
func New(t *theme.Theme) Model { return Model{theme: t} }

// Open reports whether the list is shown.
func (m *Model) Open() bool { return len(m.items) > 0 }

// Show opens the list with items (closes it when there are none) and a
// dimmed note under them ("loading columns…"). The highlight stays on
// the same item when it is still listed.
func (m *Model) Show(items []complete.Item, note string) {
	var keep string
	if m.sel < len(m.items) && m.picked {
		keep = m.items[m.sel].Text
	}
	m.items, m.note, m.sel, m.top = items, note, 0, 0
	if keep == "" {
		m.picked = false
		return
	}
	for i, it := range items {
		if it.Text == keep {
			m.sel = i
			m.top = max(i-Rows+1, 0)
			return
		}
	}
	m.picked = false
}

// Close hides the list.
func (m *Model) Close() { m.items, m.note, m.sel, m.top, m.picked = nil, "", 0, 0, false }

// Selected returns the highlighted item.
func (m *Model) Selected() (complete.Item, bool) {
	if m.sel >= len(m.items) {
		return complete.Item{}, false
	}
	return m.items[m.sel], true
}

// Key handles a key while the list is open.
func (m *Model) Key(msg tea.KeyMsg) Action {
	if !m.Open() {
		return Pass
	}
	switch msg.Type {
	case tea.KeyTab:
		return Accept
	case tea.KeyEnter:
		if m.picked {
			return Accept
		}
		return Pass
	case tea.KeyEsc:
		m.Close()
		return Dismiss
	case tea.KeyUp:
		m.move(-1)
	case tea.KeyDown:
		m.move(1)
	case tea.KeyPgUp:
		m.move(-Rows)
	case tea.KeyPgDown:
		m.move(Rows)
	default:
		return Pass
	}
	return Moved
}

func (m *Model) move(d int) {
	m.picked = true
	m.sel = min(max(m.sel+d, 0), len(m.items)-1)
	if m.sel < m.top {
		m.top = m.sel
	}
	if m.sel >= m.top+Rows {
		m.top = m.sel - Rows + 1
	}
}

// View renders the list as a bordered box at most maxWidth cells wide.
func (m *Model) View(maxWidth int) string {
	t := m.theme
	labelW, detailW := 0, 0
	for _, it := range m.items {
		labelW = max(labelW, lipgloss.Width(decode.SingleLine(it.Label)))
		detailW = max(detailW, lipgloss.Width(decode.SingleLine(it.Detail)))
	}
	labelW, detailW = min(labelW, maxLabel), min(detailW, maxDetail)
	footer := m.note
	if len(m.items) > Rows {
		pos := fmt.Sprintf("%d of %d", m.sel+1, len(m.items))
		if footer != "" {
			pos += " · " + footer
		}
		footer = pos
	}
	inner := labelW
	if detailW > 0 {
		inner += 2 + detailW
	}
	inner = max(inner, lipgloss.Width(footer))
	inner = min(inner, max(maxWidth-4, 4))
	b := t.Accent.Render
	lines := []string{b("┌" + strings.Repeat("─", inner+2) + "┐")}
	for i := m.top; i < min(m.top+Rows, len(m.items)); i++ {
		it := m.items[i]
		label := decode.SingleLine(it.Label)
		row := components.Fit(label, min(labelW, inner))
		if detailW > 0 && inner > labelW+2 {
			row += "  " + components.Fit(decode.SingleLine(it.Detail), inner-labelW-2)
		}
		row = components.Fit(row, inner)
		if i == m.sel {
			row = t.Selected.Render(" " + ansi.Strip(row) + " ")
		} else {
			// The detail is dimmed: cut it off the label part.
			lw := min(labelW, inner)
			row = " " + t.Text.Render(ansi.Cut(row, 0, lw)) + t.Dim.Render(ansi.Cut(row, lw, inner)) + " "
		}
		lines = append(lines, b("│")+row+b("│"))
	}
	if footer != "" {
		lines = append(lines, b("│")+" "+t.Dim.Render(components.Fit(footer, inner))+" "+b("│"))
	}
	lines = append(lines, b("└"+strings.Repeat("─", inner+2)+"┘"))
	return strings.Join(lines, "\n")
}

// Over draws the list over base (width × height cells) for a word that
// starts at cell (x, y): below that line when it fits, else above it,
// with the labels aligned under the word. It keeps off the first and
// last columns (the frame's borders).
func (m *Model) Over(base string, width, height, x, y int) string {
	if !m.Open() {
		return base
	}
	box := m.View(max(width-2, 1))
	bw, bh := lipgloss.Width(box), lipgloss.Height(box)
	top := y + 1
	if top+bh > height {
		top = max(y-bh, 0)
	}
	left := min(max(x-2, 1), max(width-bw-1, 0))
	return components.OverlayAt(base, box, left, top, width, height)
}
