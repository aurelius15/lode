// Package status tracks the result of background connection checks.
package status

import (
	"github.com/charmbracelet/lipgloss"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/tui/theme"
)

// State of a connection check.
type State int

// States.
const (
	NotChecked State = iota
	Checking
	OK
	Failed
	Invalid
)

// Status is the latest check state and result of one connection.
type Status struct {
	State  State
	Result backend.Result
}

// Glyphs.
const (
	DotOK         = "●"
	DotFailed     = "✕"
	DotNotChecked = "○"
	DotInvalid    = "!"
)

// Glyph returns the status glyph and its style. spin is the current
// spinner frame, used while checking.
func (s Status) Glyph(t *theme.Theme, spin string) (string, lipgloss.Style) {
	switch s.State {
	case OK:
		return DotOK, t.OK
	case Failed:
		return DotFailed, t.Fail
	case Checking:
		return spin, t.Accent
	case Invalid:
		return DotInvalid, t.Warn
	default:
		return DotNotChecked, t.Unknown
	}
}

// Dot renders the status glyph.
func (s Status) Dot(t *theme.Theme, spin string) string {
	g, st := s.Glyph(t, spin)
	return st.Render(g)
}
