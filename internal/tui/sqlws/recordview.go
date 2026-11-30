package sqlws

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/keys"
)

// recordView shows one row vertically — column name, full value — with
// JSON pretty-printed (SPEC §6.4). It works on the rows its Data view has
// loaded; ← → move between them.
type recordView struct {
	t     *Tables
	data  *dataView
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

const recordGutter = 2

func newRecordView(t *Tables, data *dataView, row, field int) *recordView {
	return &recordView{t: t, data: data, row: row, field: field, linesRow: -1}
}

func (v *recordView) slot() *slot     { return &v.idle }
func (v *recordView) resume() tea.Cmd { return nil }

func (v *recordView) fields() int { return len(v.data.rs.Fields) }

func (v *recordView) build(w int) {
	if v.linesW == w && v.linesRow == v.row {
		return
	}
	rs := v.data.rs
	nameW := 0
	for _, f := range rs.Fields {
		nameW = max(nameW, lipgloss.Width(decode.SingleLine(f.Name)))
	}
	nameW = min(nameW, max((w-recordGutter)/3, 8))
	valW := max(w-recordGutter-nameW-2, 8)
	v.lines = v.lines[:0]
	for i, f := range rs.Fields {
		vals, null := RecordLines(rs.Rows[v.row][i], f.Type)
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
	v.linesW, v.linesRow = w, v.row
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

// ensureVisible scrolls so the selected field is on screen, showing it
// whole when it fits.
func (v *recordView) ensureVisible() {
	h := max(v.viewHeight, 1)
	first, last := v.firstLine(v.field), v.lastLine(v.field)
	if last >= v.top+h {
		v.top = last - h + 1
	}
	if first < v.top || last-first >= h {
		v.top = first
	}
	v.top = max(min(v.top, len(v.lines)-h), 0)
}

func (v *recordView) key(msg tea.KeyMsg) (tea.Cmd, bool) {
	n := v.fields()
	switch {
	case key.Matches(msg, keys.Up):
		v.field = max(v.field-1, 0)
	case key.Matches(msg, keys.Down):
		v.field = min(v.field+1, n-1)
	case key.Matches(msg, keys.Top):
		v.field = 0
	case key.Matches(msg, keys.Bottom):
		v.field = n - 1
	case key.Matches(msg, keys.PageUp), key.Matches(msg, keys.PageDown):
		h := max(v.viewHeight-1, 1)
		if key.Matches(msg, keys.PageUp) {
			v.top = max(v.top-h, 0)
		} else {
			v.top = max(min(v.top+h, len(v.lines)-v.viewHeight), 0)
		}
		if v.top < len(v.lines) {
			v.field = v.lines[v.top].field
		}
		return nil, true
	case key.Matches(msg, keys.Left):
		if v.row == 0 {
			v.t.setNote("first row of this page", false)
			return nil, true
		}
		v.row--
	case key.Matches(msg, keys.Right):
		if v.row >= len(v.data.rs.Rows)-1 {
			v.t.setNote("last row of this page", false)
			return nil, true
		}
		v.row++
	case key.Matches(msg, keys.Copy):
		return copyValue(v.t, v.data.rs, v.row, v.field), true
	default:
		return nil, false
	}
	v.data.grid.SetCursor(v.row, v.field)
	v.linesRow = -1
	return nil, true
}

func (v *recordView) update(msg tea.Msg) tea.Cmd {
	m, ok := msg.(tea.MouseMsg)
	if !ok || m.Action != tea.MouseActionPress {
		return nil
	}
	switch m.Button {
	case tea.MouseButtonWheelUp:
		v.field = max(v.field-1, 0)
	case tea.MouseButtonWheelDown:
		v.field = min(v.field+1, v.fields()-1)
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
	v.viewHeight = h - 2
	v.build(cw)
	v.ensureVisible()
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
	title := fmt.Sprintf("%s · row %d of %d · page %d · %s", qualified(v.data.table),
		v.data.current().Offset+v.row+1, v.data.current().Offset+len(v.data.rs.Rows), len(v.data.pages),
		v.data.rs.Fields[v.field].Name)
	return v.t.frame(w, h, decode.SingleLine(title), lines)
}

func (v *recordView) status() (string, bool) {
	f := v.data.rs.Fields[v.field]
	return decode.SingleLine(fmt.Sprintf("%s · %s", f.Name, strings.ToLower(f.Type))), false
}

func (v *recordView) hints() []components.Hint {
	return []components.Hint{
		{Key: "↑↓", Desc: "fields"}, {Key: "←→", Desc: "rows"}, {Key: "y", Desc: "copy value"}, {Key: "esc", Desc: "back"},
	}
}

func (v *recordView) help() components.HelpSection {
	return components.HelpSection{Title: "Record view", Keys: []components.Hint{
		{Key: "↑↓ g G", Desc: "move between fields"},
		{Key: "pgup pgdn", Desc: "scroll"},
		{Key: "← →", Desc: "previous / next row of the page"},
		{Key: "y", Desc: "copy the field's value"},
		{Key: "esc", Desc: "back to the data"},
	}}
}
