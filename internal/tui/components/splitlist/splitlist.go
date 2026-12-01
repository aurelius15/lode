// Package splitlist is the list + side panel used by the workspace tabs
// (SPEC §6.1, §8): a filterable, sortable table on the left and details of
// the highlighted row on the right.
//
// Keys: ↑↓ / jk, pgup / pgdn, g / G move; `/` filters (substring,
// case-insensitive, esc clears); `<` `>` cycle the sort column, `S` toggles
// the direction; `v` toggles the side panel, which also hides itself below
// SideMinWidth columns. Mouse: click a row to select it, click a column
// header to sort by it (again to reverse), click the filter row to filter,
// wheel to move.
package splitlist

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/components/filterbar"
	"github.com/aurelius15/lode/internal/tui/keys"
	"github.com/aurelius15/lode/internal/tui/theme"
)

// SideMinWidth is the width below which the side panel hides (SPEC §6.1).
const SideMinWidth = 100

// SidePct is the side panel's share of the width.
const SidePct = 40

// Layout, in rows from the top of the frame: border, filter, column
// header, then the list; the bottom border closes it.
const (
	filterRow = 1
	headerRow = 2
	firstRow  = 3
	chrome    = 4
	gutter    = 2 // "▸ "
	colGap    = 2
	leftEdge  = 2 // border + padding before the content
)

// Column describes one list column.
type Column struct {
	Title string
	// Right aligns the column to the right (numbers).
	Right bool
	// Max caps the width; 0 means no cap.
	Max int
	// Flex marks the column that shrinks when the columns do not fit
	// (the first one when none is marked).
	Flex bool
	// Shrink lets the column give up width, down to its title, when the
	// flex column alone cannot make the columns fit (widest first), so
	// columns after it are not cut off.
	Shrink bool
	// Min is the width the Flex column keeps while Drop and Shrink columns
	// give way (default 4); only then does it shrink further, down to 4.
	Min int
	// Drop hides the column when the columns do not fit with the Flex
	// column at Min, before any Shrink column shrinks: lowest Drop first;
	// 0 never hides it, nor is the sort column hidden. Hidden columns take
	// no width and no gap.
	Drop int
}

// Cell is one list cell.
type Cell struct {
	Text string
	// Sort is the sort key: a string, int64 or float64. nil sorts last in
	// both directions (unknown values).
	Sort any
	// Dim renders the cell dimmed.
	Dim bool
	// Width, when set, is the display width of Text and says that Text is
	// already safe for the terminal (decode.SingleLine): SetRows then
	// takes the cell as is, which matters for lists rebuilt often.
	Width int
}

// TextCell returns a cell that sorts by its text.
func TextCell(s string) Cell { return Cell{Text: s, Sort: s} }

// Row is one list row. Key identifies it across updates.
type Row struct {
	Key   string
	Cells []Cell
}

// SideFunc renders the side panel for a content width and height; it
// returns the panel title and its lines.
type SideFunc func(width, height int) (title string, lines []string)

// Model is a split list.
type Model struct {
	theme *theme.Theme
	cols  []Column

	rows  []Row
	hay   []string // lower-cased filter text per row
	view  []int    // filtered and sorted indices into rows
	cellW []int    // widest cell text per column

	// external: the owner filters the rows itself (see SetExternalFilter).
	external bool
	// fixed: the rows keep their order; sorting is off (SetSortable).
	fixed bool

	sel    string
	offset int

	filter  filterbar.Model
	sortCol int // -1: natural order
	desc    bool
	sideOn  bool
	empty   string

	width, height int
	zones         []components.Zone // header cells of the last render
}

// New returns an empty list with the given columns, in natural order.
func New(t *theme.Theme, cols []Column) Model {
	return Model{theme: t, cols: cols, filter: filterbar.New(t), sortCol: -1, sideOn: true}
}

// SetRows replaces the rows, keeping the selection when its key is still
// present. Cell text is made safe for the terminal here.
func (m *Model) SetRows(rows []Row) {
	m.rows = make([]Row, len(rows))
	m.hay = m.hay[:0]
	m.cellW = make([]int, len(m.cols))
	texts := make([]string, len(m.cols))
	for i, r := range rows {
		cells := r.Cells
		if !trusted(cells) {
			cells = make([]Cell, len(r.Cells))
			for j, c := range r.Cells {
				c.Text = decode.SingleLine(c.Text)
				c.Width = lipgloss.Width(c.Text)
				cells[j] = c
			}
		}
		for j, c := range cells {
			if j < len(m.cols) {
				texts[j] = c.Text
				m.cellW[j] = max(m.cellW[j], c.Width)
			}
		}
		m.rows[i] = Row{Key: r.Key, Cells: cells}
		if !m.external {
			m.hay = append(m.hay, strings.ToLower(strings.Join(texts[:min(len(cells), len(texts))], "\x00")))
		}
	}
	m.apply()
}

// trusted reports whether every cell carries its width (see Cell.Width).
func trusted(cells []Cell) bool {
	for _, c := range cells {
		if c.Width <= 0 && c.Text != "" {
			return false
		}
	}
	return true
}

// SetExternalFilter hands filtering to the owner: the filter bar still
// edits the text (FilterValue), but every row given to SetRows is shown.
// The owner re-filters when FilterValue changes (for example to support
// regular expressions or to filter on text that is not in the cells).
func (m *Model) SetExternalFilter(on bool) {
	m.external = on
	m.SetRows(m.rows)
}

// SetSortable turns column sorting (keys and header clicks) on or off;
// off shows the rows in the order given (a tree view).
func (m *Model) SetSortable(on bool) {
	m.fixed = !on
	if m.fixed {
		m.sortCol = -1
	}
	m.apply()
}

// SetFilterHint replaces "filter" in the filter row (see
// filterbar.SetHint).
func (m *Model) SetFilterHint(s string) { m.filter.SetHint(s) }

// SetFilterValue replaces the filter text without changing the focus.
func (m *Model) SetFilterValue(s string) {
	m.filter.SetValue(s)
	m.apply()
}

// Visible returns the keys of the rows currently on screen.
func (m *Model) Visible() []string {
	end := min(m.offset+m.listHeight(), len(m.view))
	out := make([]string, 0, max(end-m.offset, 0))
	for _, i := range m.view[m.offset:end] {
		out = append(out, m.rows[i].Key)
	}
	return out
}

// Position returns the index of the highlighted row among the shown rows
// (-1 when none) and how many rows are shown.
func (m *Model) Position() (int, int) { return m.indexOfSelected(), len(m.view) }

// KeyAt returns the key of the i-th shown row ("" when out of range).
func (m *Model) KeyAt(i int) string {
	if i < 0 || i >= len(m.view) {
		return ""
	}
	return m.rows[m.view[i]].Key
}

// PageSize is the number of rows on screen.
func (m *Model) PageSize() int { return m.listHeight() }

// SetEmpty sets the text shown when there are no rows at all.
func (m *Model) SetEmpty(s string) { m.empty = decode.SingleLine(s) }

// SetSize sets the frame size (including borders).
func (m *Model) SetSize(w, h int) {
	m.width, m.height = w, h
	m.filter.SetWidth(w / 2)
	m.ensureVisible()
}

// SetSort sorts by column col (-1 for natural order).
func (m *Model) SetSort(col int, desc bool) {
	m.sortCol, m.desc = col, desc
	m.apply()
}

// Sort returns the sort column (-1 for natural order) and direction.
func (m *Model) Sort() (col int, desc bool) { return m.sortCol, m.desc }

// Selected returns the highlighted row.
func (m *Model) Selected() (Row, bool) {
	for _, i := range m.view {
		if m.rows[i].Key == m.sel {
			return m.rows[i], true
		}
	}
	return Row{}, false
}

// SelectedKey returns the key of the highlighted row ("" if none).
func (m *Model) SelectedKey() string {
	if _, ok := m.Selected(); !ok {
		return ""
	}
	return m.sel
}

// Select highlights the row with key k, if visible.
func (m *Model) Select(k string) {
	for _, i := range m.view {
		if m.rows[i].Key == k {
			m.sel = k
			m.ensureVisible()
			return
		}
	}
}

// FirstKey returns the key of the first row in display order ("" when
// the list is empty).
func (m *Model) FirstKey() string {
	if len(m.view) == 0 {
		return ""
	}
	return m.rows[m.view[0]].Key
}

// Len returns the number of rows passing the filter; Total all rows.
func (m *Model) Len() int { return len(m.view) }

// Total returns the number of rows.
func (m *Model) Total() int { return len(m.rows) }

// Filtering reports whether the filter input has focus.
func (m *Model) Filtering() bool { return m.filter.Focused() }

// FilterValue returns the filter text.
func (m *Model) FilterValue() string { return m.filter.Value() }

// SideVisible reports whether the side panel is shown.
func (m *Model) SideVisible() bool { return m.sideOn && m.width >= SideMinWidth }

// Update handles keys and mouse events; mouse coordinates are relative to
// the list's top-left corner. It reports whether it used the message.
func (m *Model) Update(msg tea.Msg) (tea.Cmd, bool) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		return m.handleKey(msg)
	case tea.MouseMsg:
		return m.handleMouse(msg)
	}
	if m.filter.Focused() {
		// Cursor blinks.
		_, cmd := m.filter.Update(msg)
		return cmd, true
	}
	return nil, false
}

func (m *Model) handleKey(msg tea.KeyMsg) (tea.Cmd, bool) {
	if m.filter.Focused() {
		res, cmd := m.filter.Update(msg)
		switch res {
		case filterbar.Move:
			if msg.Type == tea.KeyUp {
				m.move(-1)
			} else {
				m.move(1)
			}
		case filterbar.Changed, filterbar.Cleared:
			m.apply()
		}
		return cmd, true
	}
	switch {
	case key.Matches(msg, keys.Up):
		m.move(-1)
	case key.Matches(msg, keys.Down):
		m.move(1)
	case key.Matches(msg, keys.PageUp):
		m.move(-max(m.listHeight()-1, 1))
	case key.Matches(msg, keys.PageDown):
		m.move(max(m.listHeight()-1, 1))
	case key.Matches(msg, keys.Top):
		m.move(-len(m.view))
	case key.Matches(msg, keys.Bottom):
		m.move(len(m.view))
	case key.Matches(msg, keys.Filter):
		return m.filter.Focus(), true
	case key.Matches(msg, keys.Esc):
		if m.filter.Value() == "" {
			return nil, false
		}
		m.filter.Clear()
		m.apply()
	case m.fixed && (key.Matches(msg, keys.SortNext) || key.Matches(msg, keys.SortPrev) || key.Matches(msg, keys.SortDir)):
		return nil, false
	case key.Matches(msg, keys.SortNext):
		m.cycleSort(1)
	case key.Matches(msg, keys.SortPrev):
		m.cycleSort(-1)
	case key.Matches(msg, keys.SortDir):
		if m.sortCol < 0 {
			m.sortCol = 0
		}
		m.desc = !m.desc
		m.apply()
	case key.Matches(msg, keys.Side):
		m.sideOn = !m.sideOn
	default:
		return nil, false
	}
	return nil, true
}

func (m *Model) cycleSort(d int) {
	n := len(m.cols)
	if n == 0 {
		return
	}
	if m.sortCol < 0 {
		m.sortCol = 0
	} else {
		m.sortCol = (m.sortCol + d + n) % n
	}
	m.desc = false
	m.apply()
}

func (m *Model) handleMouse(msg tea.MouseMsg) (tea.Cmd, bool) {
	if msg.Action != tea.MouseActionPress {
		return nil, false
	}
	switch msg.Button {
	case tea.MouseButtonWheelUp:
		m.move(-1)
		return nil, true
	case tea.MouseButtonWheelDown:
		m.move(1)
		return nil, true
	case tea.MouseButtonLeft:
	default:
		return nil, false
	}
	lw, _ := m.paneWidths()
	if msg.X < leftEdge || msg.X > lw {
		return nil, false
	}
	switch {
	case msg.Y == filterRow:
		return m.filter.Focus(), true
	case msg.Y == headerRow && m.fixed:
		return nil, false
	case msg.Y == headerRow:
		x := msg.X - leftEdge
		for i, z := range m.zones {
			if z.Contains(x) {
				if m.sortCol == i {
					m.desc = !m.desc
				} else {
					m.sortCol, m.desc = i, false
				}
				m.apply()
			}
		}
	case msg.Y >= firstRow && msg.Y < firstRow+m.listHeight():
		idx := m.offset + msg.Y - firstRow
		if idx >= 0 && idx < len(m.view) {
			m.sel = m.rows[m.view[idx]].Key
		}
	default:
		return nil, false
	}
	return nil, true
}

// apply recomputes the visible rows from the filter and the sort order.
func (m *Model) apply() {
	q := m.filter.Query()
	m.view = m.view[:0]
	for i := range m.rows {
		if q == "" || m.external || strings.Contains(m.hay[i], q) {
			m.view = append(m.view, i)
		}
	}
	if c := m.sortCol; c >= 0 && c < len(m.cols) {
		slices.SortStableFunc(m.view, func(a, b int) int {
			return compareCells(cellAt(m.rows[a], c).Sort, cellAt(m.rows[b], c).Sort, m.desc)
		})
	}
	if _, ok := m.Selected(); !ok {
		m.sel = ""
		if len(m.view) > 0 {
			m.sel = m.rows[m.view[0]].Key
		}
	}
	m.ensureVisible()
}

func cellAt(r Row, i int) Cell {
	if i < len(r.Cells) {
		return r.Cells[i]
	}
	return Cell{}
}

// compareCells orders sort keys; nil (unknown) sorts last either way.
func compareCells(a, b any, desc bool) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return 1
	case b == nil:
		return -1
	}
	var c int
	af, aNum := number(a)
	bf, bNum := number(b)
	switch {
	case aNum && bNum:
		c = cmp.Compare(af, bf)
	default:
		as, bs := fmt.Sprint(a), fmt.Sprint(b)
		c = cmp.Compare(strings.ToLower(as), strings.ToLower(bs))
		if c == 0 {
			c = cmp.Compare(as, bs)
		}
	}
	if desc {
		return -c
	}
	return c
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}

func (m *Model) indexOfSelected() int {
	for j, i := range m.view {
		if m.rows[i].Key == m.sel {
			return j
		}
	}
	return -1
}

func (m *Model) move(delta int) {
	if len(m.view) == 0 {
		return
	}
	cur := max(m.indexOfSelected(), 0)
	cur = min(max(cur+delta, 0), len(m.view)-1)
	m.sel = m.rows[m.view[cur]].Key
	m.ensureVisible()
}

func (m *Model) listHeight() int { return max(m.height-chrome, 1) }

func (m *Model) ensureVisible() {
	h := m.listHeight()
	idx := m.indexOfSelected()
	if idx < 0 {
		m.offset = 0
		return
	}
	if idx < m.offset {
		m.offset = idx
	}
	if idx >= m.offset+h {
		m.offset = idx - h + 1
	}
	m.offset = max(min(m.offset, len(m.view)-h), 0)
}

func (m *Model) paneWidths() (left, right int) {
	if !m.SideVisible() {
		return m.width - 2, 0
	}
	return components.SplitWidths(m.width, SidePct)
}

// View renders the frame: the list titled title, and the side panel from
// side when it is visible.
func (m *Model) View(title string, side SideFunc) string {
	if m.width <= 0 || m.height < 2 {
		return ""
	}
	lw, rw := m.paneWidths()
	panes := []components.Pane{{Title: title, Lines: m.lines(components.ContentWidth(lw)), Width: lw}}
	if m.SideVisible() && side != nil {
		st, sl := side(components.ContentWidth(rw), m.height-2)
		panes = append(panes, components.Pane{Title: st, Lines: sl, Width: rw})
	}
	return components.Frame(m.theme, m.height, panes...)
}

// widths returns the column widths for content width cw; 0 marks a
// hidden (Drop) column. When the columns do not fit, the Flex column gives
// way down to its Min, then Drop columns are hidden (lowest Drop first: a
// hidden column beats cutting every row's value), then the Shrink columns
// shrink, and last the Flex column goes down to 4.
func (m *Model) widths(cw int) []int {
	ws := make([]int, len(m.cols))
	for i, c := range m.cols {
		w := lipgloss.Width(c.Title) + 2 // room for the sort arrow
		if i < len(m.cellW) {
			w = max(w, m.cellW[i])
		}
		if c.Max > 0 {
			w = min(w, max(c.Max, lipgloss.Width(c.Title)+2))
		}
		ws[i] = w
	}
	total := gutter + colGap*max(len(ws)-1, 0)
	for _, w := range ws {
		total += w
	}
	over := total - cw
	if over <= 0 || len(ws) == 0 {
		return ws
	}
	flex := 0
	for i, c := range m.cols {
		if c.Flex {
			flex = i
			break
		}
	}
	natural := ws[flex]
	floor := min(natural, max(m.cols[flex].Min, 4))
	take := min(over, natural-floor)
	ws[flex] -= take
	over -= take
	for over > 0 {
		d := m.nextDrop(ws, flex)
		if d < 0 {
			break
		}
		over -= ws[d] + colGap
		ws[d] = 0
	}
	if over < 0 { // a drop freed more than needed: give it back
		give := min(-over, natural-ws[flex])
		ws[flex] += give
		over += give
	}
	over = m.shrink(ws, over)
	if over > 0 {
		ws[flex] = max(ws[flex]-over, 4)
	}
	return ws
}

// nextDrop returns the visible column with the lowest Drop (never the Flex
// or the sort column, so the sort is always on screen), or -1.
func (m *Model) nextDrop(ws []int, flex int) int {
	best := -1
	for i, c := range m.cols {
		if c.Drop > 0 && i != flex && i != m.sortCol && ws[i] > 0 && (best < 0 || c.Drop < m.cols[best].Drop) {
			best = i
		}
	}
	return best
}

// shrink takes over cells from the Shrink columns, one at a time from the
// widest, never below their title's width, and returns what is still over.
func (m *Model) shrink(ws []int, over int) int {
	for ; over > 0; over-- {
		best := -1
		for i, c := range m.cols {
			if c.Shrink && ws[i] > lipgloss.Width(c.Title) && (best < 0 || ws[i] > ws[best]) {
				best = i
			}
		}
		if best < 0 {
			return over
		}
		ws[best]--
	}
	return 0
}

func (m *Model) lines(cw int) []string {
	t := m.theme
	lines := []string{m.filter.View()}
	ws := m.widths(cw)

	// Column header.
	var hb strings.Builder
	hb.WriteString(strings.Repeat(" ", gutter))
	m.zones = m.zones[:0]
	pos := gutter
	shown := 0
	for i, c := range m.cols {
		if ws[i] == 0 { // hidden: no header, no click zone
			m.zones = append(m.zones, components.Zone{})
			continue
		}
		if shown > 0 {
			hb.WriteString(strings.Repeat(" ", colGap))
			pos += colGap
		}
		shown++
		title := c.Title
		st := t.Group
		if i == m.sortCol {
			st = t.Accent.Bold(true)
			if m.desc {
				title += " ▼"
			} else {
				title += " ▲"
			}
		}
		hb.WriteString(st.Render(components.Align(title, ws[i], c.Right)))
		m.zones = append(m.zones, components.Zone{Start: pos, End: pos + ws[i]})
		pos += ws[i]
	}
	lines = append(lines, hb.String())

	if len(m.view) == 0 {
		msg := m.empty
		if len(m.rows) > 0 && !m.external {
			msg = fmt.Sprintf("no rows match %q", m.filter.Value())
		}
		return append(lines, t.Dim.Render(msg))
	}
	end := min(m.offset+m.listHeight(), len(m.view))
	for _, i := range m.view[m.offset:end] {
		lines = append(lines, m.rowLine(m.rows[i], ws, cw))
	}
	return lines
}

func (m *Model) rowLine(r Row, ws []int, cw int) string {
	t := m.theme
	sel := r.Key == m.sel
	var b strings.Builder
	if sel {
		b.WriteString("▸ ")
	} else {
		b.WriteString("  ")
	}
	shown := 0
	for i, c := range m.cols {
		if ws[i] == 0 {
			continue
		}
		if shown > 0 {
			b.WriteString(strings.Repeat(" ", colGap))
		}
		shown++
		cell := cellAt(r, i)
		text := components.Align(cell.Text, ws[i], c.Right)
		switch {
		case sel:
			b.WriteString(text)
		case cell.Dim:
			b.WriteString(t.Dim.Render(text))
		default:
			b.WriteString(t.Text.Render(text))
		}
	}
	if sel {
		return t.Selected.Render(components.Fit(b.String(), cw))
	}
	return b.String()
}
