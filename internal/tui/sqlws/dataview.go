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
	"github.com/aurelius15/lode/internal/tui/components/confirm"
	"github.com/aurelius15/lode/internal/tui/components/grid"
	"github.com/aurelius15/lode/internal/tui/keys"
	"github.com/aurelius15/lode/internal/tui/session"
)

// Data view order keys: o orders by the selected column ascending, O
// descending; the same key again goes back to the default order.
var (
	keyOrderAsc  = key.NewBinding(key.WithKeys("o"))
	keyOrderDesc = key.NewBinding(key.WithKeys("O"))
)

// SmallTableRows is the row estimate up to which the Data view orders by a
// column that no index serves without asking first: sorting that many rows
// is quick on any server.
const SmallTableRows = 10_000

// orderWrap is the width the order warning is wrapped to; the dialog is at
// least that wide on an 80-column terminal.
const orderWrap = 64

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

// orderIndexMsg answers the index check of an order.
type orderIndexMsg struct {
	v     *dataView
	gen   int
	order sqldb.Order
	index string
	err   error
}

// dataView is the full-screen preview of a table (SPEC §6.4): SELECT * …
// LIMIT 100, n / N for the next / previous page, o / O to order by the
// selected column (asking first when no index serves that order).
type dataView struct {
	t     *Tables
	table sqldb.Table
	grid  grid.Model

	rs *sqldb.ResultSet
	// pages holds the start cursor of every page up to the current one,
	// all in the same order.
	pages []sqldb.PageCursor
	next  sqldb.PageCursor
	err   error

	// req runs a page load, or the index check of wantOrder when checking
	// is set.
	req       session.Slot
	wantCur   sqldb.PageCursor
	wantDepth int
	checking  bool
	wantOrder sqldb.Order

	// indexes caches the index checks: column → OrderIndex ("" for none).
	indexes map[string]string
	// ask is the open warning before ordering by askOrder.
	ask      *confirm.Model
	askOrder sqldb.Order
}

func newDataView(t *Tables, tb sqldb.Table) *dataView {
	return &dataView{t: t, table: tb, grid: grid.New(t.theme), indexes: map[string]string{}}
}

func (v *dataView) slot() *session.Slot { return &v.req }

func (v *dataView) resume() tea.Cmd {
	if v.checking {
		return v.checkOrder(v.wantOrder)
	}
	return v.load(v.wantCur, v.wantDepth)
}

// dialogOpen implements modal.
func (v *dataView) dialogOpen() bool { return v.ask != nil }

// cancel implements modal: ctrl+c closes the order warning or stops the
// index check, leaving the order as it is.
func (v *dataView) cancel() bool {
	switch {
	case v.ask != nil:
		v.ask = nil
	case v.checking && v.req.Stop():
		v.checking = false
	default:
		return false
	}
	v.t.setNote("order unchanged", false)
	return true
}

// load requests the page starting at cur, which becomes page number depth.
func (v *dataView) load(cur sqldb.PageCursor, depth int) tea.Cmd {
	ctx, gen := v.req.Start()
	v.wantCur, v.wantDepth, v.checking = cur, depth, false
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
	// A page of another order starts over at page 1.
	reload := msg.depth == len(v.pages) && msg.cur.Order == v.current().Order
	if msg.depth > len(v.pages) {
		v.pages = append(v.pages, msg.cur)
	} else {
		v.pages = append(v.pages[:max(msg.depth, 1)-1], msg.cur)
	}
	row, col := v.grid.Cursor()
	v.rs, v.next = msg.rs, msg.next
	order := msg.cur.Order
	cols := make([]string, len(msg.rs.Fields))
	for i, f := range msg.rs.Fields {
		cols[i] = f.Name
		if !order.IsZero() && f.Name == order.Column {
			cols[i] += " " + orderArrow(order)
		}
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
	if v.ask != nil {
		res, _ := v.ask.Update(msg)
		switch res {
		case confirm.Confirmed:
			o := v.askOrder
			v.ask = nil
			return v.load(sqldb.PageCursor{Order: o}, 1), true
		case confirm.Cancelled:
			v.ask = nil
			v.t.setNote("order unchanged", false)
		}
		return nil, true
	}
	switch {
	case key.Matches(msg, keyOrderAsc):
		return v.orderKey(false), true
	case key.Matches(msg, keyOrderDesc):
		return v.orderKey(true), true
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
	if v.req.Busy && (v.checking || v.wantCur.Order != v.current().Order) {
		return nil // a new order is on its way, starting at page 1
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

// --- order ---

// orderArrow marks the direction of an order.
func orderArrow(o sqldb.Order) string {
	if o.Desc {
		return "▼"
	}
	return "▲"
}

// orderWords names an order for dialogs and the status bar.
func orderWords(o sqldb.Order) string {
	if o.Desc {
		return o.Column + " descending"
	}
	return o.Column + " ascending"
}

// selectedColumn is the name of the grid's selected column.
func (v *dataView) selectedColumn() (string, bool) {
	if v.rs == nil {
		return "", false // the first page is still loading
	}
	_, col := v.grid.Cursor()
	if col < 0 || col >= len(v.rs.Fields) {
		return "", false
	}
	return v.rs.Fields[col].Name, true
}

// targetOrder is the order the user is heading to: the one a running
// check or load asks for, else the one on screen.
func (v *dataView) targetOrder() sqldb.Order {
	switch {
	case v.req.Busy && v.checking:
		return v.wantOrder
	case v.req.Busy:
		return v.wantCur.Order
	}
	return v.current().Order
}

// orderKey handles o (ascending) and O (descending): order by the
// selected column, or go back to the default order when that is already
// the order asked for.
func (v *dataView) orderKey(desc bool) tea.Cmd {
	col, ok := v.selectedColumn()
	if !ok {
		return nil
	}
	o := sqldb.Order{Column: col, Desc: desc}
	if o == v.targetOrder() {
		o = sqldb.Order{}
	}
	return v.orderBy(o)
}

// cycleOrder handles a click on the selected column's header: ascending,
// then descending, then the default order.
func (v *dataView) cycleOrder() tea.Cmd {
	col, ok := v.selectedColumn()
	if !ok {
		return nil
	}
	cur := v.targetOrder()
	o := sqldb.Order{Column: col}
	switch {
	case cur.Column != col:
	case !cur.Desc:
		o.Desc = true
	default:
		o = sqldb.Order{}
	}
	return v.orderBy(o)
}

// orderBy shows the pages in order o from page 1. The default order loads
// at once; an order by a column first checks (once per column) whether an
// index serves it, and asks before ordering without one.
func (v *dataView) orderBy(o sqldb.Order) tea.Cmd {
	if v.req.Busy && o == v.current().Order {
		// Back to the order on screen: drop the pending check or load.
		v.req.Stop()
		v.checking = false
		return nil
	}
	if o.IsZero() {
		return v.load(sqldb.PageCursor{}, 1)
	}
	if index, ok := v.indexes[o.Column]; ok {
		return v.decideOrder(o, index, nil)
	}
	return v.checkOrder(o)
}

// checkOrder asks the server for an index that serves o.
func (v *dataView) checkOrder(o sqldb.Order) tea.Cmd {
	ctx, gen := v.req.Start()
	v.checking, v.wantOrder = true, o
	sess, ns, name := v.t.sess, v.table.Namespace, v.table.Name
	return func() tea.Msg {
		msg := orderIndexMsg{v: v, gen: gen, order: o}
		msg.err = sess.Do(ctx, func(ctx context.Context, db sqldb.SQL) error {
			var err error
			msg.index, err = db.OrderIndex(ctx, ns, name, o.Column)
			return err
		})
		return msg
	}
}

func (v *dataView) onOrderIndex(msg orderIndexMsg) tea.Cmd {
	if !v.req.Finish(msg.gen) {
		return nil
	}
	v.checking = false
	if msg.err == nil {
		v.indexes[msg.order.Column] = msg.index
	}
	return v.decideOrder(msg.order, msg.index, msg.err)
}

// decideOrder loads the first page in order o, or opens the warning when
// ordering may be slow (see orderWarning).
func (v *dataView) decideOrder(o sqldb.Order, index string, err error) tea.Cmd {
	body := orderWarning(v.table, o.Column, index, err, v.t.sess.Timeout())
	if body == nil {
		return v.load(sqldb.PageCursor{Order: o}, 1)
	}
	d := confirm.New(v.t.theme, confirm.Options{
		Title: "Order " + qualified(v.table) + " by " + orderWords(o) + "?",
		Body:  body,
		Verb:  "order anyway",
	})
	v.ask, v.askOrder = &d, o
	return nil
}

// orderWarning explains why ordering tb by column may be slow, or returns
// nil when it should not be: an index serves the order (index), or the
// table is known to be small. err is a failed index check.
func orderWarning(tb sqldb.Table, column, index string, err error, timeout time.Duration) []string {
	small := tb.Rows >= 0 && tb.Rows <= SmallTableRows
	if err == nil && (index != "" || small) {
		return nil
	}
	name := qualified(tb)
	rows := "every row"
	if tb.Rows >= 0 {
		rows = "all ≈" + components.HumanCount(tb.Rows) + " rows"
	}
	var text string
	switch {
	case err != nil:
		text = fmt.Sprintf("Could not check the indexes of %s (%s). Without an index on %s the server reads %s and sorts them for every page,",
			name, errText(err), column, rows)
	case tb.Kind == sqldb.KindView || tb.Kind == sqldb.KindForeign:
		kind := "a view"
		if tb.Kind == sqldb.KindForeign {
			kind = "a foreign table"
		}
		text = fmt.Sprintf("%s is %s: lode cannot tell whether an index serves this order. The server may read %s and sort them for every page,",
			name, kind, rows)
	default:
		text = fmt.Sprintf("No index of %s serves an order by %s, so the server reads %s and sorts them for every page,",
			name, column, rows)
	}
	text += " which can be slow and loads the server."
	body := components.Wrap(text, orderWrap)
	return append(body, "", fmt.Sprintf("Each page times out after %s; ctrl+c cancels it.", timeout))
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
	m, ok := msg.(tea.MouseMsg)
	if !ok || v.rs == nil || v.ask != nil {
		return nil
	}
	// The grid starts inside the frame: one border row, border and
	// padding columns.
	m.Y--
	m.X -= 2
	if m.Y < 0 {
		return nil
	}
	if m.Y == 0 && m.Action == tea.MouseActionPress && m.Button == tea.MouseButtonLeft {
		// A click on the selected column's header orders by it; on
		// another header it selects that column.
		if col := v.grid.ColumnAt(m.X); col >= 0 {
			if _, sel := v.grid.Cursor(); col == sel {
				return v.cycleOrder()
			}
		}
	}
	v.grid.Update(m)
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
	base := v.t.frame(w, h, v.title(), lines)
	if v.ask != nil {
		return v.ask.Over(base, w, h)
	}
	return base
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
	if o := cur.Order; !o.IsZero() {
		s += " · ordered by " + o.Column + " " + orderArrow(o)
	}
	if first, last := v.grid.VisibleColumns(); v.grid.Columns() > 0 && (first > 0 || last < v.grid.Columns()-1) {
		s += fmt.Sprintf(" · columns %d–%d of %d", first+1, last+1, v.grid.Columns())
	}
	switch {
	case !cur.Order.IsZero():
		if !v.next.Keyset() {
			s += " · OFFSET paging"
		}
	case len(v.next.KeyColumns) == 0:
		s += " · no primary key: OFFSET paging"
	case v.next.OffsetOnly:
		s += " · OFFSET paging in key order"
	}
	return decode.SingleLine(s)
}

func (v *dataView) status() (string, bool) {
	if v.req.Busy {
		name := qualified(v.table)
		switch o := v.wantCur.Order; {
		case v.checking:
			return decode.SingleLine("checking the indexes of " + name + " for " + v.wantOrder.Column + "…"), false
		case o == v.current().Order:
		case o.IsZero():
			return decode.SingleLine("loading " + name + " in the default order…"), false
		default:
			return decode.SingleLine("ordering " + name + " by " + orderWords(o) + "…"), false
		}
		return fmt.Sprintf("loading page %d of %s…", v.wantPage(), decode.SingleLine(name)), false
	}
	if v.rs != nil {
		return fmt.Sprintf("%d rows · %s", len(v.rs.Rows), v.rs.Elapsed.Round(time.Millisecond)), false
	}
	return "", false
}

func (v *dataView) wantPage() int { return max(v.wantDepth, 1) }

func (v *dataView) hints() []components.Hint {
	if v.ask != nil {
		return nil // the dialog shows its keys
	}
	return []components.Hint{
		{Key: "n/N", Desc: "page"}, {Key: "←→", Desc: "columns"}, {Key: "o/O", Desc: "order"},
		{Key: "enter", Desc: "record"}, {Key: "y", Desc: "copy value"}, {Key: "esc", Desc: "back"},
	}
}

func (v *dataView) help() components.HelpSection {
	return components.HelpSection{Title: "Data view", Keys: []components.Hint{
		{Key: "n / N", Desc: "next / previous page (100 rows)"},
		{Key: "↑↓ pgup pgdn g G", Desc: "move between rows"},
		{Key: "← →", Desc: "move between columns"},
		{Key: "o / O", Desc: "order by the column ascending / descending (again: default order)"},
		{Key: "click header", Desc: "of the selected column: ascending, descending, default"},
		{Key: "enter", Desc: "record view of the row"},
		{Key: "y", Desc: "copy the value"},
		{Key: "r", Desc: "reload the page"},
		{Key: "esc", Desc: "back to tables"},
		{Key: "ctrl+c", Desc: "cancel loading"},
	}}
}
