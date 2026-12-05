package sqlws

import (
	"context"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/aurelius15/lode/internal/backend/sqldb"
	"github.com/aurelius15/lode/internal/complete"
	"github.com/aurelius15/lode/internal/tui/components/suggest"
)

// keyComplete opens the completion list (ctrl+space arrives as ctrl+@).
var keyComplete = key.NewBinding(key.WithKeys("ctrl+@"))

// Messages of the completion's loads.
type (
	catalogMsg struct {
		gen int
		cat *sqldb.Catalog
		err error
	}
	columnsMsg struct {
		gen  int
		t    complete.TableRef
		cols []sqldb.Column
	}
)

// columnState is a table's columns as far as they are loaded.
type columnState struct {
	cols    []sqldb.Column
	loading bool
}

// completion is the Query editor's completion: the catalog (tables and
// views, loaded on the first completion), the columns of the tables
// statements name (Describe, on demand) and the list.
type completion struct {
	popup suggest.Model
	comp  *complete.SQL

	cat        *sqldb.Catalog
	catLoading bool
	catFailed  bool
	stale      bool // a statement may have changed the schema: reload
	gen        int  // drops loads started before a reload
	cols       map[complete.TableRef]*columnState

	res    complete.Result // what the open list replaces
	wanted bool            // the list is open or waits for names
	forced bool            // … because the user asked (tab, ctrl+space)

	top int // the editor's first visible line (mirrors the textarea's scrolling)
}

func newCompletion(q *Query) completion {
	return completion{popup: suggest.New(q.theme), cols: map[complete.TableRef]*columnState{}}
}

// columns is the completer's view of the loaded columns.
func (q *Query) columns(t complete.TableRef) ([]sqldb.Column, bool) {
	st := q.cmp.cols[t]
	if st == nil || st.loading {
		return nil, false
	}
	return st.cols, true
}

func (q *Query) completer() *complete.SQL {
	if q.cmp.comp == nil {
		q.cmp.comp = complete.NewSQL(q.flavor, q.cmp.cat, q.columns)
	}
	return q.cmp.comp
}

// closeCompletion hides the list and stops waiting for names.
func (q *Query) closeCompletion() {
	q.cmp.popup.Close()
	q.cmp.wanted, q.cmp.forced = false, false
}

// schemaChanged is called after a statement that may have changed the
// schema ran: names are reloaded on the next completion.
func (q *Query) schemaChanged() {
	q.cmp.stale = true
	q.cmp.gen++
	q.cmp.cols = map[complete.TableRef]*columnState{}
	q.cmp.comp = nil
}

// editorKey runs after a key reached the editor: typing a character
// updates (and may open) the list, deleting updates an open list, any
// other key closes it.
func (q *Query) editorKey(msg tea.KeyMsg) tea.Cmd {
	q.syncEditorTop()
	switch {
	case msg.Type == tea.KeyRunes && !msg.Paste:
		return q.refreshCompletion(false)
	case q.cmp.popup.Open() && (msg.Type == tea.KeyBackspace || msg.Type == tea.KeyDelete || msg.Type == tea.KeyCtrlH):
		return q.refreshCompletion(false)
	}
	q.closeCompletion()
	return nil
}

// cursorOffset returns the editor's value and the cursor as a rune
// offset into it.
func (q *Query) cursorOffset() (string, int, int) {
	text := q.editor.Value()
	rows := strings.Split(text, "\n")
	li := q.editor.LineInfo()
	col := li.StartColumn + li.ColumnOffset
	off := 0
	for i := 0; i < q.editor.Line() && i < len(rows); i++ {
		off += len([]rune(rows[i])) + 1
	}
	return text, off + col, col
}

// refreshCompletion recomputes the list for the cursor; force opens it
// without a typed prefix (tab, ctrl+space). It starts the loads the
// list needs (the catalog, columns of named tables).
func (q *Query) refreshCompletion(force bool) tea.Cmd {
	var cmds []tea.Cmd
	c := &q.cmp
	if (c.cat == nil || c.stale) && !c.catLoading && (!c.catFailed || force) {
		cmds = append(cmds, q.loadCatalog())
	}
	text, off, _ := q.cursorOffset()
	res, need := q.completer().Complete(text, off)
	for _, t := range need {
		if c.cols[t] == nil {
			cmds = append(cmds, q.loadColumns(t))
		}
	}
	force = force || c.forced && c.wanted
	if !force && (!res.Auto || res.Exact()) {
		q.closeCompletion()
		return tea.Batch(cmds...)
	}
	loading := c.catLoading || len(need) > 0
	c.wanted, c.forced, c.res = true, force, res
	if len(res.Items) == 0 {
		c.popup.Close()
		if !loading {
			c.wanted, c.forced = false, false
			if force {
				q.setNote("no suggestions here", false)
			}
		}
		return tea.Batch(cmds...)
	}
	note := ""
	switch {
	case c.catLoading:
		note = "loading table names…"
	case len(need) > 0:
		note = "loading columns…"
	case c.cat != nil && c.cat.Truncated:
		note = "more tables than lode lists"
	}
	c.popup.Show(res.Items, note)
	return tea.Batch(cmds...)
}

// acceptCompletion replaces the word at the cursor with the highlighted
// item, editing through the textarea's own keys so its view follows.
func (q *Query) acceptCompletion() tea.Cmd {
	it, ok := q.cmp.popup.Selected()
	res := q.cmp.res
	q.closeCompletion()
	if !ok {
		return nil
	}
	text, _, col := q.cursorOffset()
	row := []rune(strings.Split(text, "\n")[q.editor.Line()])
	if res.Before > col || col+res.After > len(row) {
		return nil // the word spans lines (a quoted name): leave it
	}
	var cmds []tea.Cmd
	send := func(m tea.KeyMsg) {
		var cmd tea.Cmd
		q.editor, cmd = q.editor.Update(m)
		cmds = append(cmds, cmd)
	}
	for range res.After {
		send(tea.KeyMsg{Type: tea.KeyDelete})
	}
	for range res.Before {
		send(tea.KeyMsg{Type: tea.KeyBackspace})
	}
	send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(it.Text)})
	q.syncEditorTop()
	return tea.Batch(cmds...)
}

func (q *Query) loadCatalog() tea.Cmd {
	q.cmp.catLoading = true
	sess, gen := q.sess, q.cmp.gen
	return func() tea.Msg {
		msg := catalogMsg{gen: gen}
		msg.err = sess.Do(context.Background(), func(ctx context.Context, db sqldb.SQL) error {
			var err error
			msg.cat, err = db.Catalog(ctx)
			return err
		})
		return msg
	}
}

func (q *Query) loadColumns(t complete.TableRef) tea.Cmd {
	q.cmp.cols[t] = &columnState{loading: true}
	sess, gen := q.sess, q.cmp.gen
	return func() tea.Msg {
		msg := columnsMsg{gen: gen, t: t}
		// A table that cannot be described completes no columns.
		_ = sess.Do(context.Background(), func(ctx context.Context, db sqldb.SQL) error {
			det, err := db.Describe(ctx, t.Namespace, t.Name)
			if err == nil {
				msg.cols = det.Columns
			}
			return err
		})
		return msg
	}
}

func (q *Query) onCatalog(msg catalogMsg) tea.Cmd {
	c := &q.cmp
	c.catLoading = false
	if msg.gen != c.gen {
		// The schema changed while it loaded: load it again if needed.
		if c.wanted {
			return q.refreshCompletion(c.forced)
		}
		return nil
	}
	if msg.err != nil {
		c.catFailed = true
		q.setNote("no table names to complete: "+errText(msg.err), true)
	} else {
		c.cat, c.catFailed, c.stale = msg.cat, false, false
	}
	c.comp = nil
	if c.wanted && q.focus == focusEditor {
		return q.refreshCompletion(c.forced)
	}
	return nil
}

func (q *Query) onColumns(msg columnsMsg) tea.Cmd {
	c := &q.cmp
	if msg.gen != c.gen {
		return nil
	}
	c.cols[msg.t] = &columnState{cols: msg.cols}
	if c.wanted && q.focus == focusEditor {
		return q.refreshCompletion(c.forced)
	}
	return nil
}

// tabKey is tab in the editor with the list closed: after a word or a
// qualifier's dot it completes (a single candidate at once), elsewhere
// it indents.
func (q *Query) tabKey() tea.Cmd {
	text, _, col := q.cursorOffset()
	row := []rune(strings.Split(text, "\n")[q.editor.Line()])
	if col > 0 && col <= len(row) && isWordRune(row[col-1]) {
		cmd := q.refreshCompletion(true)
		if q.cmp.popup.Open() {
			if len(q.cmp.res.Items) == 1 {
				return tea.Batch(cmd, q.acceptCompletion())
			}
			return cmd
		}
		if q.cmp.wanted {
			return cmd // waiting for names
		}
		q.note = "" // nothing to complete: indent
	}
	q.editor.InsertString(indent)
	return nil
}

func isWordRune(r rune) bool {
	return r == '_' || r == '.' || r == '"' || r == '`' || r == '$' ||
		r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r > 0x7f
}

// --- placing the list ---

// cursorLine returns the editor's visual (soft-wrapped) line of the
// cursor, counting from the first line of the text.
func cursorLine(ta textarea.Model) int {
	n := 0
	for ta.Line() > 0 || ta.LineInfo().RowOffset > 0 {
		ta.CursorUp()
		n++
		if n > 100_000 {
			break
		}
	}
	return n
}

// syncEditorTop mirrors the textarea's scrolling (its viewport keeps the
// cursor line in view after every update), which it does not expose.
func (q *Query) syncEditorTop() {
	line, h := cursorLine(q.editor), max(q.editor.Height(), 1)
	switch {
	case line < q.cmp.top:
		q.cmp.top = line
	case line > q.cmp.top+h-1:
		q.cmp.top = line - h + 1
	}
}

// completionOver draws the open list over the tab's view under the word
// being completed.
func (q *Query) completionOver(base string, w, h int) string {
	if !q.cmp.popup.Open() {
		return base
	}
	li := q.editor.LineInfo()
	text, _, col := q.cursorOffset()
	row := []rune(strings.Split(text, "\n")[q.editor.Line()])
	start := max(col-q.cmp.res.Before, li.StartColumn)
	x := 2 + li.CharOffset - lipgloss.Width(string(row[start:min(col, len(row))]))
	y := 1 + min(max(cursorLine(q.editor)-q.cmp.top, 0), max(q.lastEditorH-1, 0))
	return q.cmp.popup.Over(base, w, h, max(x, 2), y)
}
