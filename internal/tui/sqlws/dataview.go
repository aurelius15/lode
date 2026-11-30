package sqlws

import (
	"context"
	"fmt"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/backend/sqldb"
	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/components/grid"
	"github.com/aurelius15/lode/internal/tui/keys"
	"github.com/aurelius15/lode/internal/tui/session"
)

type pageMsg struct {
	v   *dataView
	gen int
	// depth is the page number the request loads: the length of the page
	// stack once it lands (one more than now for n, one less for N, the
	// same for a reload).
	depth int
	cur   sqldb.PageCursor
	rs    *sqldb.ResultSet
	next  sqldb.PageCursor
	err   error
}

// dataView is the full-screen preview of a table (SPEC §6.4): SELECT * …
// LIMIT 100, n / N for the next / previous page.
type dataView struct {
	t     *Tables
	table sqldb.Table
	grid  grid.Model

	rs    *sqldb.ResultSet
	pages []sqldb.PageCursor // start cursor of every page up to the current one
	next  sqldb.PageCursor
	err   error

	req       session.Slot
	wantCur   sqldb.PageCursor
	wantDepth int
}

func newDataView(t *Tables, tb sqldb.Table) *dataView {
	return &dataView{t: t, table: tb, grid: grid.New(t.theme)}
}

func (v *dataView) slot() *session.Slot { return &v.req }

func (v *dataView) resume() tea.Cmd { return v.load(v.wantCur, v.wantDepth) }

// load requests the page starting at cur, which becomes page number depth.
func (v *dataView) load(cur sqldb.PageCursor, depth int) tea.Cmd {
	ctx, gen := v.req.Start()
	v.wantCur, v.wantDepth = cur, depth
	sess, ns, name := v.t.sess, v.table.Namespace, v.table.Name
	return func() tea.Msg {
		msg := pageMsg{v: v, gen: gen, depth: depth, cur: cur}
		msg.err = sess.Do(ctx, func(ctx context.Context, db sqldb.SQL) error {
			var err error
			msg.rs, msg.next, err = db.Page(ctx, ns, name, cur, sqldb.DefaultPageSize)
			return err
		})
		return msg
	}
}

func (v *dataView) onPage(msg pageMsg) {
	if !v.req.Finish(msg.gen) {
		return
	}
	if msg.err != nil {
		v.err = msg.err
		v.t.setNote(errText(msg.err), true)
		return
	}
	v.err = nil
	reload := msg.depth == len(v.pages)
	if msg.depth > len(v.pages) {
		v.pages = append(v.pages, msg.cur)
	} else {
		v.pages = v.pages[:max(msg.depth, 1)]
	}
	row, col := v.grid.Cursor()
	v.rs, v.next = msg.rs, msg.next
	cols := make([]string, len(msg.rs.Fields))
	for i, f := range msg.rs.Fields {
		cols[i] = f.Name
	}
	rows := make([][]grid.Cell, len(msg.rs.Rows))
	for i, r := range msg.rs.Rows {
		cells := make([]grid.Cell, len(r))
		for j, val := range r {
			cells[j] = Cell(val, msg.rs.Fields[j].Type)
		}
		rows[i] = cells
	}
	v.grid.SetData(cols, rows)
	if reload {
		v.grid.SetCursor(row, col)
	} else {
		// Keep the column when paging through a wide table.
		v.grid.SetCursor(0, col)
	}
}

// current is the cursor of the page on screen.
func (v *dataView) current() sqldb.PageCursor {
	if len(v.pages) == 0 {
		return sqldb.PageCursor{}
	}
	return v.pages[len(v.pages)-1]
}

func (v *dataView) key(msg tea.KeyMsg) (tea.Cmd, bool) {
	switch {
	case key.Matches(msg, keyNextPage):
		return v.step(1), true
	case key.Matches(msg, keyPrevPage):
		return v.step(-1), true
	case key.Matches(msg, keys.Refresh):
		return v.load(v.current(), max(len(v.pages), 1)), true
	case key.Matches(msg, keys.Enter):
		switch {
		case v.req.Busy:
			// The page on screen is about to be replaced; the status bar
			// says it is loading.
		case v.rs != nil && len(v.rs.Rows) > 0 && len(v.rs.Fields) > 0:
			row, col := v.grid.Cursor()
			v.t.push(newPageRecord(v.t, v, row, col))
		}
		return nil, true
	case key.Matches(msg, keys.Copy):
		if v.rs != nil {
			row, col := v.grid.Cursor()
			return copyValue(v.t.setNote, v.rs, row, col), true
		}
		return nil, true
	}
	return nil, v.grid.Update(msg)
}

// step moves d pages (n: +1, N: -1) from the page the user is heading to:
// the requested one while a page load runs, else the one on screen. So
// n then N, pressed faster than the page loads, ends where it started.
func (v *dataView) step(d int) tea.Cmd {
	if v.rs == nil {
		return nil // the first page is still loading
	}
	base := len(v.pages)
	if v.req.Busy {
		base = v.wantDepth
	}
	target := base + d
	switch {
	case target < 1:
		v.t.setNote("first page", false)
		return nil
	case target == len(v.pages):
		// Back to the page on screen: drop the pending load.
		v.req.Stop()
		return nil
	case target <= len(v.pages):
		return v.load(v.pages[target-1], target)
	case target == len(v.pages)+1 && base == len(v.pages):
		if v.next.Done {
			v.t.setNote("last page", false)
			return nil
		}
		return v.load(v.next, target)
	}
	// The next page's cursor arrives with the page being loaded.
	return nil
}

// copyValue copies one value of rs, refusing NULL.
func copyValue(note func(string, bool), rs *sqldb.ResultSet, row, col int) tea.Cmd {
	if row < 0 || row >= len(rs.Rows) || col < 0 || col >= len(rs.Fields) || col >= len(rs.Rows[row]) {
		return nil
	}
	val := rs.Rows[row][col]
	if val == nil {
		note("NULL — nothing to copy", false)
		return nil
	}
	return copyCmd(Text(val, rs.Fields[col].Type))
}

func (v *dataView) update(msg tea.Msg) tea.Cmd {
	if m, ok := msg.(tea.MouseMsg); ok && v.rs != nil {
		// The grid starts inside the frame: one border row, border and
		// padding columns.
		m.Y--
		m.X -= 2
		if m.Y >= 0 {
			v.grid.Update(m)
		}
	}
	return nil
}

func (v *dataView) view(w, h int) string {
	t := v.t.theme
	cw := components.ContentWidth(w - 2)
	v.grid.SetSize(cw, h-2)
	var lines []string
	switch {
	case v.rs != nil:
		lines = v.grid.View()
	case v.err != nil:
		lines = components.Wrap(errText(v.err), cw)
		for i, l := range lines {
			lines[i] = t.Error.Render(l)
		}
	case !v.req.Busy && !v.req.Interrupted:
		lines = []string{t.Dim.Render("cancelled — r retries")}
	default:
		lines = []string{t.Dim.Render("loading…")}
	}
	return v.t.frame(w, h, v.title(), lines)
}

func (v *dataView) title() string {
	s := qualified(v.table)
	if v.rs == nil {
		return decode.SingleLine(s)
	}
	cur := v.current()
	page := len(v.pages)
	if n := len(v.rs.Rows); n > 0 {
		s += fmt.Sprintf(" · rows %d–%d", cur.Offset+1, cur.Offset+n)
	} else {
		s += " · no rows"
	}
	if v.table.Rows >= 0 {
		s += " of ≈" + components.HumanCount(v.table.Rows)
	}
	s += fmt.Sprintf(" · page %d", page)
	if first, last := v.grid.VisibleColumns(); v.grid.Columns() > 0 && (first > 0 || last < v.grid.Columns()-1) {
		s += fmt.Sprintf(" · columns %d–%d of %d", first+1, last+1, v.grid.Columns())
	}
	switch {
	case len(v.next.KeyColumns) == 0:
		s += " · no primary key: OFFSET paging"
	case v.next.OffsetOnly:
		s += " · OFFSET paging in key order"
	}
	return decode.SingleLine(s)
}

func (v *dataView) status() (string, bool) {
	if v.req.Busy {
		return fmt.Sprintf("loading page %d of %s…", v.wantPage(), decode.SingleLine(qualified(v.table))), false
	}
	if v.rs != nil {
		return fmt.Sprintf("%d rows · %s", len(v.rs.Rows), v.rs.Elapsed.Round(time.Millisecond)), false
	}
	return "", false
}

func (v *dataView) wantPage() int { return max(v.wantDepth, 1) }

func (v *dataView) hints() []components.Hint {
	return []components.Hint{
		{Key: "n/N", Desc: "page"}, {Key: "←→", Desc: "columns"}, {Key: "enter", Desc: "record"},
		{Key: "y", Desc: "copy value"}, {Key: "esc", Desc: "back"},
	}
}

func (v *dataView) help() components.HelpSection {
	return components.HelpSection{Title: "Data view", Keys: []components.Hint{
		{Key: "n / N", Desc: "next / previous page (100 rows)"},
		{Key: "↑↓ pgup pgdn g G", Desc: "move between rows"},
		{Key: "← →", Desc: "move between columns"},
		{Key: "enter", Desc: "record view of the row"},
		{Key: "y", Desc: "copy the value"},
		{Key: "r", Desc: "reload the page"},
		{Key: "esc", Desc: "back to tables"},
		{Key: "ctrl+c", Desc: "cancel loading"},
	}}
}
