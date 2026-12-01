// Package textview is a read-only, scrollable block of text wrapped to the
// view width (DDL, long values).
//
// Keys: ↑↓ / jk, pgup / pgdn, g / G. Mouse: wheel scrolls.
package textview

import (
	"strings"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/keys"
)

const wheelLines = 3

// wrap wraps one source line to a width (a var so tests can count calls).
var wrap = components.Wrap

// Model is a text view.
type Model struct {
	text  []string // sanitized source lines
	lines []string // wrapped to wrapW
	wrapW int
	top   int

	width, height int
}

// SetText replaces the text and scrolls to the top. Control characters are
// made safe here.
func (m *Model) SetText(s string) {
	m.text = decode.Lines(strings.TrimRight(s, "\n"))
	m.wrapW = 0
	m.top = 0
	m.rewrap()
}

// Append adds the lines of s after the text (s starts a new line) and
// keeps the scroll position. Only the new lines are made safe and
// wrapped, so appending page after page costs O(page), not O(text).
func (m *Model) Append(s string) {
	add := decode.Lines(strings.TrimRight(s, "\n"))
	m.text = append(m.text, add...)
	if m.width > 0 && m.wrapW == m.width {
		m.lines = appendWrapped(m.lines, add, m.width)
	}
	m.clamp()
}

// Text returns the source text (sanitized).
func (m *Model) Text() string { return strings.Join(m.text, "\n") }

// SetSize sets the view size.
func (m *Model) SetSize(w, h int) {
	m.width, m.height = w, h
	m.rewrap()
}

func (m *Model) rewrap() {
	if m.width <= 0 || m.wrapW == m.width {
		m.clamp()
		return
	}
	m.wrapW = m.width
	m.lines = appendWrapped(m.lines[:0], m.text, m.width)
	m.clamp()
}

// appendWrapped appends src wrapped to width w to dst.
func appendWrapped(dst, src []string, w int) []string {
	for _, l := range src {
		if l == "" {
			dst = append(dst, "")
			continue
		}
		dst = append(dst, wrap(l, w)...)
	}
	return dst
}

func (m *Model) clamp() {
	m.top = min(m.top, max(len(m.lines)-m.height, 0))
	m.top = max(m.top, 0)
}

// ScrollTo makes line the first visible line (clamped).
func (m *Model) ScrollTo(line int) {
	m.top = line
	m.clamp()
}

// Lines returns the number of wrapped lines.
func (m *Model) Lines() int { return len(m.lines) }

// Top returns the first visible line.
func (m *Model) Top() int { return m.top }

// Update scrolls on keys and the mouse wheel. It reports whether it used
// the message.
func (m *Model) Update(msg tea.Msg) bool {
	page := max(m.height-1, 1)
	switch msg := msg.(type) {
	case tea.KeyMsg:
		switch {
		case key.Matches(msg, keys.Up):
			m.top--
		case key.Matches(msg, keys.Down):
			m.top++
		case key.Matches(msg, keys.PageUp):
			m.top -= page
		case key.Matches(msg, keys.PageDown):
			m.top += page
		case key.Matches(msg, keys.Top):
			m.top = 0
		case key.Matches(msg, keys.Bottom):
			m.top = len(m.lines)
		default:
			return false
		}
	case tea.MouseMsg:
		if msg.Action != tea.MouseActionPress {
			return false
		}
		switch msg.Button {
		case tea.MouseButtonWheelUp:
			m.top -= wheelLines
		case tea.MouseButtonWheelDown:
			m.top += wheelLines
		default:
			return false
		}
	default:
		return false
	}
	m.clamp()
	return true
}

// View returns the visible lines.
func (m *Model) View() []string {
	end := min(m.top+m.height, len(m.lines))
	if m.top >= end {
		return nil
	}
	return m.lines[m.top:end]
}
