// Package grid is the result grid shared by the SQL Data view and the
// Query tab (SPEC §6.4): a header, a row cursor and a column cursor,
// vertical and horizontal scrolling, columns auto-fitted up to a maximum
// width with … truncation, NULL dimmed.
//
// Keys: ↑↓ / jk rows, ←→ columns, pgup / pgdn, g / G. Mouse: click a cell
// to select it, click a header to select the column, wheel scrolls (shift
// or horizontal wheel moves between columns).
package grid

import (
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/keys"
	"github.com/aurelius15/lode/internal/tui/theme"
)

// DefaultMaxWidth caps auto-fitted column widths.
const DefaultMaxWidth = 40

const (
	gutter = 2 // "▸ "
	colGap = 2
	// maxCellBytes bounds the text kept per cell; the grid never shows
	// more than MaxWidth cells of it.
	maxCellBytes = 1024
	wheelRows    = 3
)

// Cell is one grid cell.
type Cell struct {
	Text string
	// Null renders the cell as a dim NULL.
	Null bool
	// Right aligns the cell to the right (numbers).
	Right bool
}

// NullText is how NULL is shown.
const NullText = "NULL"

// Model is a grid.
type Model struct {
	theme *theme.Theme
	// MaxWidth caps column widths (DefaultMaxWidth when 0).
	MaxWidth int

	cols   []string
	rows   [][]Cell
	widths []int
	right  []bool // header alignment per column

	row, col  int
	top, left int

	width, height int
	zones         []components.Zone // columns of the last render, from x=0
	firstCol      int               // first column of the last render
}

// New returns an empty grid.
func New(t *theme.Theme) Model { return Model{theme: t} }

// SetData replaces columns and rows and moves the cursor to the top left.
// Text is made safe for the terminal here.
func (m *Model) SetData(cols []string, rows [][]Cell) {
	m.cols = make([]string, len(cols))
	for i, c := range cols {
		m.cols[i] = decode.SingleLine(c)
	}
	m.rows = make([][]Cell, len(rows))
	for i, r := range rows {
		out := make([]Cell, len(r))
		for j, c := range r {
			if c.Null {
				c.Text = NullText
			} else {
				c.Text = decode.SingleLine(clip(c.Text))
			}
			out[j] = c
		}
		m.rows[i] = out
	}
	m.fit()
	m.row, m.col, m.top, m.left = 0, 0, 0, 0
}

// clip shortens very long values before they are measured.
func clip(s string) string {
	if len(s) <= maxCellBytes {
		return s
	}
	cut := maxCellBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func (m *Model) maxWidth() int {
	if m.MaxWidth > 0 {
		return m.MaxWidth
	}
	return DefaultMaxWidth
}

// fit sizes every column to its widest cell (capped) and right-aligns the
// header of columns whose values are right-aligned (numbers).
func (m *Model) fit() {
	m.widths = make([]int, len(m.cols))
	m.right = make([]bool, len(m.cols))
	for i, c := range m.cols {
		w := lipgloss.Width(c)
		seen := false
		for _, r := range m.rows {
			if i >= len(r) {
				continue
			}
			w = max(w, lipgloss.Width(r[i].Text))
			if !seen && !r[i].Null {
				m.right[i], seen = r[i].Right, true
			}
		}
		m.widths[i] = min(max(w, 1), m.maxWidth())
	}
}

// SetSize sets the grid size: one header line plus height-1 rows.
func (m *Model) SetSize(w, h int) {
	m.width, m.height = w, h
	m.ensureVisible()
}

// Cursor returns the selected row and column.
func (m *Model) Cursor() (row, col int) { return m.row, m.col }

// SetCursor selects a cell, clamped to the data.
func (m *Model) SetCursor(row, col int) {
	m.row = clamp(row, 0, len(m.rows)-1)
	m.col = clamp(col, 0, len(m.cols)-1)
	m.ensureVisible()
}

// Len returns the number of rows.
func (m *Model) Len() int { return len(m.rows) }

// Columns returns the number of columns.
func (m *Model) Columns() int { return len(m.cols) }

// VisibleColumns returns the first and last (inclusive) column that the
// current width shows, at least partly.
func (m *Model) VisibleColumns() (first, last int) {
	first, last = m.left, m.left
	x := gutter
	for i := m.left; i < len(m.cols); i++ {
		if x >= m.width {
			break
		}
		last = i
		x += m.widths[i] + colGap
	}
	return first, last
}

// Update handles keys and mouse events (coordinates relative to the
// grid's top-left corner). It reports whether it used the message.
func (m *Model) Update(msg tea.Msg) bool {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		switch {
		case key.Matches(msg, keys.Up):
			m.moveRow(-1)
		case key.Matches(msg, keys.Down):
			m.moveRow(1)
		case key.Matches(msg, keys.PageUp):
			m.moveRow(-max(m.listHeight()-1, 1))
		case key.Matches(msg, keys.PageDown):
			m.moveRow(max(m.listHeight()-1, 1))
		case key.Matches(msg, keys.Top):
			m.moveRow(-len(m.rows))
		case key.Matches(msg, keys.Bottom):
			m.moveRow(len(m.rows))
		case key.Matches(msg, keys.Left):
			m.moveCol(-1)
		case key.Matches(msg, keys.Right):
			m.moveCol(1)
		default:
			return false
		}
		return true
	case tea.MouseMsg:
		return m.handleMouse(msg)
	}
	return false
}

func (m *Model) handleMouse(msg tea.MouseMsg) bool {
	if msg.Action != tea.MouseActionPress {
		return false
	}
	switch {
	case msg.Button == tea.MouseButtonWheelUp && msg.Shift, msg.Button == tea.MouseButtonWheelLeft:
		m.moveCol(-1)
	case msg.Button == tea.MouseButtonWheelDown && msg.Shift, msg.Button == tea.MouseButtonWheelRight:
		m.moveCol(1)
	case msg.Button == tea.MouseButtonWheelUp:
		m.moveRow(-wheelRows)
	case msg.Button == tea.MouseButtonWheelDown:
		m.moveRow(wheelRows)
	case msg.Button == tea.MouseButtonLeft:
		col := m.ColumnAt(msg.X)
		if msg.Y >= 1 {
			if r := m.top + msg.Y - 1; r < len(m.rows) {
				m.row = r
			} else {
				return false
			}
		}
		if col >= 0 {
			m.col = col
		}
		m.ensureVisible()
	default:
		return false
	}
	return true
}

// ColumnAt returns the column the last render drew at x (relative to the
// grid's left edge), or -1 for the gutter, a gap or past the last column.
func (m *Model) ColumnAt(x int) int {
	for i, z := range m.zones {
		if z.Contains(x) {
			return m.firstCol + i
		}
	}
	return -1
}

func (m *Model) moveRow(d int) {
	if len(m.rows) == 0 {
		return
	}
	m.row = clamp(m.row+d, 0, len(m.rows)-1)
	m.ensureVisible()
}

func (m *Model) moveCol(d int) {
	if len(m.cols) == 0 {
		return
	}
	m.col = clamp(m.col+d, 0, len(m.cols)-1)
	m.ensureVisible()
}

func (m *Model) listHeight() int { return max(m.height-1, 1) }

func (m *Model) ensureVisible() {
	h := m.listHeight()
	if m.row < m.top {
		m.top = m.row
	}
	if m.row >= m.top+h {
		m.top = m.row - h + 1
	}
	m.top = clamp(m.top, 0, max(len(m.rows)-h, 0))

	if m.col < m.left {
		m.left = m.col
	}
	// Scroll right until the cursor column is fully visible (or first).
	for m.left < m.col {
		x := gutter
		for i := m.left; i < m.col; i++ {
			x += m.widths[i] + colGap
		}
		if x+m.widths[m.col] <= m.width {
			break
		}
		m.left++
	}
}

// View renders the header and the visible rows, each at most width cells
// wide.
func (m *Model) View() []string {
	t := m.theme
	if len(m.cols) == 0 {
		return nil
	}
	first, last := m.VisibleColumns()
	m.firstCol = first
	m.zones = m.zones[:0]

	var hb strings.Builder
	hb.WriteString(strings.Repeat(" ", gutter))
	x := gutter
	for i := first; i <= last; i++ {
		if i > first {
			hb.WriteString(strings.Repeat(" ", colGap))
			x += colGap
		}
		st := t.Group
		if i == m.col {
			st = t.Accent.Bold(true)
		}
		hb.WriteString(st.Render(components.Align(m.cols[i], m.widths[i], m.right[i])))
		m.zones = append(m.zones, components.Zone{Start: x, End: x + m.widths[i]})
		x += m.widths[i]
	}
	lines := []string{components.Fit(hb.String(), m.width)}

	if len(m.rows) == 0 {
		return append(lines, t.Dim.Render("  (no rows)"))
	}
	end := min(m.top+m.listHeight(), len(m.rows))
	for r := m.top; r < end; r++ {
		lines = append(lines, m.rowLine(r, first, last))
	}
	return lines
}

func (m *Model) rowLine(r, first, last int) string {
	t := m.theme
	sel := r == m.row
	var b strings.Builder
	if sel {
		b.WriteString(t.Selected.Render("▸ "))
	} else {
		b.WriteString("  ")
	}
	for i := first; i <= last; i++ {
		if i > first {
			if sel {
				b.WriteString(t.Selected.Render(strings.Repeat(" ", colGap)))
			} else {
				b.WriteString(strings.Repeat(" ", colGap))
			}
		}
		var c Cell
		if i < len(m.rows[r]) {
			c = m.rows[r][i]
		}
		text := components.Align(c.Text, m.widths[i], c.Right)
		st := t.Text
		if c.Null {
			st = t.Dim
		}
		if sel {
			st = st.Inherit(t.Selected)
			if i == m.col {
				st = st.Underline(true)
			}
		}
		b.WriteString(st.Render(text))
	}
	line := b.String()
	w := lipgloss.Width(line)
	if w > m.width {
		return ansi.Truncate(line, m.width, "…")
	}
	if sel && w < m.width {
		// Extend the highlight to the full width.
		line += t.Selected.Render(strings.Repeat(" ", m.width-w))
	}
	return line
}

func clamp(v, lo, hi int) int {
	if hi < lo {
		return lo
	}
	return min(max(v, lo), hi)
}
