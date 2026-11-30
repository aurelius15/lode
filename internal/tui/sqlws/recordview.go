package sqlws

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/aurelius15/lode/internal/backend/sqldb"
	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/keys"
)

// recordView shows one row vertically — column name, full value — with
// JSON pretty-printed (SPEC §6.4). It works on a snapshot of the page its
// Data view showed when it opened; ← → move between that page's rows.
type recordView struct {
	t     *Tables
	data  *dataView
	table sqldb.Table
	rs    *sqldb.ResultSet
	// offset and page number of the snapshot, for the title.
	offset, page int

	row   int
	field int
	top   int // first visible line

	// lines are cached per width and row.
	lines      []recordLine
	linesW     int
	linesRow   int
	viewHeight int

	idle slot // the record view makes no requests
}

type recordLine struct {
	field int
	first bool
	name  string // padded column name, blank on continuation lines
	val   string
	null  bool
}

const (
	recordGutter = 2
	wheelLines   = 3
)

func newRecordView(t *Tables, data *dataView, row, field int) *recordView {
	return &recordView{
		t: t, data: data, table: data.table, rs: data.rs,
		offset: data.current().Offset, page: len(data.pages),
		row: row, field: field, linesRow: -1, viewHeight: 1,
	}
}

func (v *recordView) slot() *slot     { return &v.idle }
func (v *recordView) resume() tea.Cmd { return nil }

func (v *recordView) fields() int { return len(v.rs.Fields) }

func (v *recordView) build(w int) {
	if v.linesW == w && v.linesRow == v.row {
		return
	}
	nameW := 0
	for _, f := range v.rs.Fields {
		nameW = max(nameW, lipgloss.Width(decode.SingleLine(f.Name)))
	}
	nameW = min(nameW, max((w-recordGutter)/3, 8))
	valW := max(w-recordGutter-nameW-2, 8)
	v.lines = v.lines[:0]
	for i, f := range v.rs.Fields {
		vals, null := RecordLines(v.rs.Rows[v.row][i], f.Type)
		first := true
		for _, l := range vals {
			for _, wl := range components.Wrap(l, valW) {
				name := ""
				if first {
					name = decode.SingleLine(f.Name)
				}
				v.lines = append(v.lines, recordLine{field: i, first: first, name: components.Fit(name, nameW), val: wl, null: null})
				first = false
			}
		}
	}
	if v.linesRow != v.row {
		v.top = v.firstLine(v.field)
	}
	v.linesW, v.linesRow = w, v.row
	v.clampTop()
}

func (v *recordView) firstLine(field int) int {
	for i, l := range v.lines {
		if l.field == field {
			return i
		}
	}
	return 0
}

func (v *recordView) lastLine(field int) int {
	last := 0
	for i, l := range v.lines {
		if l.field == field {
			last = i
		}
	}
	return last
}

func (v *recordView) clampTop() {
	v.top = max(min(v.top, len(v.lines)-v.viewHeight), 0)
}

// showField scrolls so the selected field starts on screen and, when it
// fits, is visible whole.
func (v *recordView) showField() {
	first, last := v.firstLine(v.field), v.lastLine(v.field)
	if last >= v.top+v.viewHeight {
		v.top = last - v.viewHeight + 1
	}
	if first < v.top || last-first >= v.viewHeight {
		v.top = first
	}
	v.clampTop()
}

// down scrolls within a field taller than the screen before moving on to
// the next field; up does the same backwards.
func (v *recordView) down() {
	if v.lastLine(v.field) >= v.top+v.viewHeight {
		v.top++
		return
	}
	if v.field < v.fields()-1 {
		v.field++
		v.showField()
	}
}

func (v *recordView) up() {
	if v.firstLine(v.field) < v.top {
		v.top--
		return
	}
	if v.field > 0 {
		v.field--
		v.showField()
	}
}

// scroll moves the view by n lines and selects the field at its top when
// the selected one left the screen.
func (v *recordView) scroll(n int) {
	v.top += n
	v.clampTop()
	if v.top >= len(v.lines) {
		return
	}
	first, last := v.firstLine(v.field), v.lastLine(v.field)
	if last < v.top || first >= v.top+v.viewHeight {
		v.field = v.lines[v.top].field
	}
}

func (v *recordView) key(msg tea.KeyMsg) (tea.Cmd, bool) {
	switch {
	case key.Matches(msg, keys.Up):
		v.up()
	case key.Matches(msg, keys.Down):
		v.down()
	case key.Matches(msg, keys.Top):
		v.field = 0
		v.showField()
	case key.Matches(msg, keys.Bottom):
		v.field = v.fields() - 1
		v.showField()
	case key.Matches(msg, keys.PageUp):
		v.scroll(-max(v.viewHeight-1, 1))
	case key.Matches(msg, keys.PageDown):
		v.scroll(max(v.viewHeight-1, 1))
	case key.Matches(msg, keys.Left):
		if v.row == 0 {
			v.t.setNote("first row of this page", false)
			return nil, true
		}
		v.setRow(v.row - 1)
	case key.Matches(msg, keys.Right):
		if v.row >= len(v.rs.Rows)-1 {
			v.t.setNote("last row of this page", false)
			return nil, true
		}
		v.setRow(v.row + 1)
	case key.Matches(msg, keys.Copy):
		return copyValue(v.t, v.rs, v.row, v.field), true
	default:
		return nil, false
	}
	return nil, true
}

func (v *recordView) setRow(r int) {
	v.row = r
	if v.data.rs == v.rs {
		v.data.grid.SetCursor(v.row, v.field)
	}
}

func (v *recordView) update(msg tea.Msg) tea.Cmd {
	m, ok := msg.(tea.MouseMsg)
	if !ok || m.Action != tea.MouseActionPress {
		return nil
	}
	switch m.Button {
	case tea.MouseButtonWheelUp:
		v.scroll(-wheelLines)
	case tea.MouseButtonWheelDown:
		v.scroll(wheelLines)
	case tea.MouseButtonLeft:
		if i := v.top + m.Y - 1; m.Y >= 1 && i < len(v.lines) {
			v.field = v.lines[i].field
		}
	}
	return nil
}

func (v *recordView) view(w, h int) string {
	t := v.t.theme
	cw := components.ContentWidth(w - 2)
	v.viewHeight = max(h-2, 1)
	v.build(cw)
	v.clampTop()
	end := min(v.top+v.viewHeight, len(v.lines))
	lines := make([]string, 0, end-v.top)
	for _, l := range v.lines[v.top:end] {
		gutter := "  "
		if l.field == v.field && l.first {
			gutter = "▸ "
		}
		var text string
		switch {
		case l.field == v.field:
			text = t.Selected.Render(components.Fit(l.name+"  "+l.val, cw-recordGutter))
		case l.null:
			text = t.Dim.Render(l.name + "  " + l.val)
		default:
			text = t.Dim.Render(l.name) + "  " + t.Text.Render(l.val)
		}
		lines = append(lines, gutter+text)
	}
	title := fmt.Sprintf("%s · row %d of %d · page %d · %s", qualified(v.table),
		v.offset+v.row+1, v.offset+len(v.rs.Rows), v.page, v.rs.Fields[v.field].Name)
	return v.t.frame(w, h, decode.SingleLine(title), lines)
}

func (v *recordView) status() (string, bool) {
	f := v.rs.Fields[v.field]
	return decode.SingleLine(fmt.Sprintf("%s · %s", f.Name, strings.ToLower(f.Type))), false
}

func (v *recordView) hints() []components.Hint {
	return []components.Hint{
		{Key: "↑↓", Desc: "fields"}, {Key: "←→", Desc: "rows"}, {Key: "y", Desc: "copy value"}, {Key: "esc", Desc: "back"},
	}
}

func (v *recordView) help() components.HelpSection {
	return components.HelpSection{Title: "Record view", Keys: []components.Hint{
		{Key: "↑↓", Desc: "previous / next field (scrolls long values)"},
		{Key: "pgup pgdn", Desc: "scroll"},
		{Key: "g G", Desc: "first / last field"},
		{Key: "← →", Desc: "previous / next row of the page"},
		{Key: "y", Desc: "copy the field's value"},
		{Key: "esc", Desc: "back to the data"},
	}}
}
