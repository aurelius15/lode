package sqlws

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/aurelius15/lode/internal/backend/sqldb"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/history"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/components/confirm"
	"github.com/aurelius15/lode/internal/tui/components/grid"
	"github.com/aurelius15/lode/internal/tui/components/suggest"
	"github.com/aurelius15/lode/internal/tui/keys"
	"github.com/aurelius15/lode/internal/tui/session"
	"github.com/aurelius15/lode/internal/tui/theme"
	"github.com/aurelius15/lode/internal/tui/workspace"
)

// Query tab keys (SPEC §6.4). While the editor has focus only esc, ctrl+…
// and F-keys act as keys; everything else is text (SPEC §6.2).
var (
	keyRun        = key.NewBinding(key.WithKeys("ctrl+r"))
	keyHistPrev   = key.NewBinding(key.WithKeys("ctrl+p"))
	keyHistNext   = key.NewBinding(key.WithKeys("ctrl+n"))
	keyEdit       = key.NewBinding(key.WithKeys("i"))
	keyExport     = key.NewBinding(key.WithKeys("e"))
	keyExportJSON = key.NewBinding(key.WithKeys("E"))
	keyIndent     = key.NewBinding(key.WithKeys("tab"))
)

// indent is what tab inserts in the editor.
const indent = "  "

// Messages of the Query tab's commands.
type (
	queryMsg struct {
		gen  int
		stmt string
		res  *sqldb.QueryResult
		err  error
	}
	historyLoadedMsg struct {
		entries []string
		err     error
	}
	historySavedMsg struct{ err error }
	exportDoneMsg   struct {
		path string
		rows int
		err  error
	}
)

type queryFocus int

const (
	focusEditor queryFocus = iota
	focusResult
)

// dialogPurpose says what a confirmed dialog does.
type dialogPurpose int

const (
	dialogRun dialogPurpose = iota
	dialogExport
)

// QueryOptions configures the Query tab.
type QueryOptions struct {
	// RowLimit caps results (defaults.query_row_limit).
	RowLimit int
	// HistoryDir holds <conn>.sql history files; "" keeps history in
	// memory only.
	HistoryDir string
	// ExportDir is where exports go by default (~/Downloads).
	ExportDir string
	// Home expands ~ in export paths and shortens shown paths.
	Home string
	// Now stamps default export file names; time.Now when nil.
	Now func() time.Time
}

// Query is the SQL Query tab (SPEC §6.4): an editor on top, the result
// grid below.
type Query struct {
	theme  *theme.Theme
	conn   config.Connection
	sess   *Session
	flavor sqldb.Flavor
	opts   QueryOptions

	editor textarea.Model
	focus  queryFocus

	grid      grid.Model
	res       *sqldb.QueryResult
	err       error
	cancelled bool
	req       session.Slot

	rec *recordView

	dialog     *confirm.Model
	dialogFor  dialogPurpose
	pending    string           // statement awaiting confirmation
	exportRS   *sqldb.ResultSet // result being exported
	exportKind exportFormat     // format chosen in the open export dialog
	lastExport exportFormat     // format of the last export; e starts there

	hist        *history.Ring
	store       *history.Store
	histLoaded  bool
	histLoading bool

	spin     spinner.Model
	spinning bool
	note     string
	noteErr  bool

	// lastEditorH remembers the layout for mouse events.
	lastEditorH int

	cmp completion
}

var _ workspace.Tab = (*Query)(nil)

// NewQuery returns the Query tab for c using sess.
func NewQuery(t *theme.Theme, c config.Connection, sess *Session, o QueryOptions) *Query {
	if o.RowLimit <= 0 {
		o.RowLimit = config.DefaultQueryRowLimit
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.ExportDir == "" && o.Home != "" {
		o.ExportDir = filepath.Join(o.Home, "Downloads")
	}
	flavor, err := sqldb.FlavorOf(c.Type)
	if err != nil {
		flavor = sqldb.Postgres
	}
	ta := components.NewTextArea()
	ta.ShowLineNumbers = false
	ta.Prompt = ""
	ta.Placeholder = "type SQL · ctrl+r runs it"
	ta.CharLimit = 0
	ta.MaxHeight = 0
	ta.MaxWidth = 0
	style := textarea.Style{
		Base:        lipgloss.NewStyle(),
		CursorLine:  lipgloss.NewStyle(),
		EndOfBuffer: t.Dim,
		Placeholder: t.Dim,
		Text:        t.Text,
	}
	ta.FocusedStyle, ta.BlurredStyle = style, style
	ta.Blur() // applies BlurredStyle
	sp := spinner.New(spinner.WithSpinner(spinner.MiniDot))
	sp.Style = t.Accent
	q := &Query{
		theme:  t,
		conn:   c,
		sess:   sess,
		flavor: flavor,
		opts:   o,
		editor: ta,
		grid:   grid.New(t),
		hist:   history.NewRing(history.DefaultMax),
		store:  history.NewStore(o.HistoryDir, "sql"),
		spin:   sp,
	}
	q.cmp = newCompletion(q)
	return q
}

func (q *Query) setNote(s string, isErr bool) { q.note, q.noteErr = s, isErr }

// --- workspace.Tab ---

// Activate implements workspace.Tab: it loads the history once and
// focuses the editor when it had focus.
func (q *Query) Activate() tea.Cmd {
	var cmds []tea.Cmd
	if !q.histLoaded && !q.histLoading {
		q.histLoading = true
		store, name := q.store, q.conn.Name
		cmds = append(cmds, func() tea.Msg {
			entries, err := store.Load(name)
			return historyLoadedMsg{entries: entries, err: err}
		})
	}
	if q.focus == focusEditor {
		cmds = append(cmds, q.editor.Focus())
	}
	return q.withSpinner(tea.Batch(cmds...))
}

// Deactivate implements workspace.Tab. A running statement keeps running:
// it is the user's operation, and running it again on return could repeat
// a write. ctrl+c in this tab cancels it; closing the workspace does too.
func (q *Query) Deactivate() {
	q.closeCompletion()
	q.editor.Blur()
}

// Cancel implements workspace.Tab: ctrl+c closes an open dialog or
// cancels the running statement (on the server).
func (q *Query) Cancel() bool {
	if q.cmp.popup.Open() && !q.req.Busy {
		q.closeCompletion()
		return true
	}
	if q.dialog != nil {
		q.closeDialog()
		return true
	}
	if q.req.Stop() {
		q.cancelled = true
		q.setNote("cancelled", false)
		return true
	}
	return false
}

// Capturing implements workspace.Tab: the editor and dialogs take plain
// keys.
func (q *Query) Capturing() bool {
	return q.dialog != nil || q.rec == nil && q.focus == focusEditor
}

// Key implements workspace.Tab.
func (q *Query) Key(msg tea.KeyMsg) (tea.Cmd, bool) {
	q.note = ""
	if q.dialog != nil {
		return q.dialogKey(msg), true
	}
	if q.rec != nil {
		if key.Matches(msg, keys.Esc) {
			q.rec = nil
			return nil, true
		}
		return q.rec.key(msg)
	}
	if q.focus == focusEditor && q.cmp.popup.Open() {
		switch q.cmp.popup.Key(msg) {
		case suggest.Accept:
			return q.acceptCompletion(), true
		case suggest.Moved:
			return nil, true
		case suggest.Dismiss:
			q.closeCompletion()
			return nil, true
		}
	}
	if key.Matches(msg, keyRun) {
		q.closeCompletion()
		return q.run(), true
	}
	if key.Matches(msg, keyHistPrev, keyHistNext) {
		q.closeCompletion()
		return q.walkHistory(key.Matches(msg, keyHistPrev)), true
	}
	if q.focus == focusEditor {
		switch {
		case key.Matches(msg, keys.Esc):
			if q.cmp.wanted {
				q.closeCompletion() // names were still loading
				return nil, true
			}
			q.focus = focusResult
			q.editor.Blur()
			return nil, true
		case key.Matches(msg, keyIndent):
			return q.tabKey(), true
		case key.Matches(msg, keyComplete):
			return q.refreshCompletion(true), true
		}
		var cmd tea.Cmd
		q.editor, cmd = q.editor.Update(msg)
		return tea.Batch(cmd, q.editorKey(msg)), true
	}
	switch {
	case key.Matches(msg, keyEdit):
		return q.focusEditor(), true
	case key.Matches(msg, keys.Enter):
		if q.hasRows() && len(q.res.Fields) > 0 && len(q.res.Rows) > 0 {
			row, col := q.grid.Cursor()
			q.openRecord(row, col)
		}
		return nil, true
	case key.Matches(msg, keys.Copy):
		if q.hasRows() {
			row, col := q.grid.Cursor()
			return copyValue(q.setNote, &q.res.ResultSet, row, col), true
		}
		return nil, true
	case key.Matches(msg, keyExport):
		return q.openExport(q.lastExport), true
	case key.Matches(msg, keyExportJSON):
		return q.openExport(formatJSONL), true
	}
	if q.hasRows() {
		return nil, q.grid.Update(msg)
	}
	return nil, false
}

// Update implements workspace.Tab.
func (q *Query) Update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case spinner.TickMsg:
		if !q.req.Busy {
			q.spinning = false
			return nil
		}
		var cmd tea.Cmd
		q.spin, cmd = q.spin.Update(msg)
		return cmd
	case queryMsg:
		q.onQuery(msg)
		return nil
	case catalogMsg:
		return q.onCatalog(msg)
	case columnsMsg:
		return q.onColumns(msg)
	case historyLoadedMsg:
		return q.onHistoryLoaded(msg)
	case historySavedMsg:
		if msg.err != nil {
			q.setNote("history not saved: "+errText(msg.err), true)
		}
		return nil
	case exportDoneMsg:
		switch {
		case errors.Is(msg.err, fs.ErrExist):
			q.setNote("already exists: "+decode.SingleLine(shortenHome(msg.path, q.opts.Home)), true)
			return nil
		case msg.err != nil:
			q.setNote("export failed: "+errText(msg.err), true)
			return nil
		}
		q.setNote(fmt.Sprintf("exported %d rows to %s", msg.rows,
			decode.SingleLine(shortenHome(msg.path, q.opts.Home))), false)
		return nil
	case tea.MouseMsg:
		return q.mouse(msg)
	}
	// Cursor blinks of the editor or a dialog's input.
	if q.dialog != nil {
		_, cmd := q.dialog.Update(msg)
		return cmd
	}
	var cmd tea.Cmd
	q.editor, cmd = q.editor.Update(msg)
	q.syncEditorTop()
	return cmd
}

// View implements workspace.Tab.
func (q *Query) View(w, h int) string {
	if q.rec != nil {
		return q.rec.view(w, h)
	}
	cw := components.ContentWidth(w - 2)
	avail := max(h-3, 2)
	eh := min(max(avail/3, 3), 10)
	if avail-eh < 2 {
		eh = max(avail-2, 1)
	}
	rh := avail - eh
	q.lastEditorH = eh
	q.editor.SetWidth(cw)
	q.editor.SetHeight(eh)
	q.grid.SetSize(cw, rh)
	editorTitle := "query"
	if q.focus != focusEditor {
		editorTitle += " · i edits"
	}
	base := components.Stack(q.theme, w,
		components.Section{Title: editorTitle, Lines: strings.Split(q.editor.View(), "\n"), Height: eh},
		components.Section{Title: q.resultTitle(), Lines: q.resultLines(cw, rh), Height: rh},
	)
	if q.dialog != nil {
		return q.dialog.Over(base, w, h)
	}
	if q.focus == focusEditor {
		return q.completionOver(base, w, h)
	}
	return base
}

// Status implements workspace.Tab.
func (q *Query) Status() (string, bool) {
	switch {
	case q.rec != nil && q.note == "":
		return q.rec.status()
	case q.req.Busy:
		return fmt.Sprintf("%s running %s · ctrl+c cancels", q.spin.View(), q.req.Elapsed().Round(100*time.Millisecond)), false
	case q.note != "":
		return q.note, q.noteErr
	case q.err != nil:
		return q.errorText(), true
	case q.res == nil:
		return "", false
	case q.res.Truncated:
		return fmt.Sprintf("showing first %d rows", len(q.res.Rows)), false
	case q.res.HasRows():
		return fmt.Sprintf("%s · %s", rowCount(len(q.res.Rows)), elapsed(q.res.Elapsed)), false
	}
	return q.affected() + " · " + elapsed(q.res.Elapsed), false
}

// Hints implements workspace.Tab.
func (q *Query) Hints() []components.Hint {
	switch {
	case q.dialog != nil:
		return nil
	case q.rec != nil:
		return q.rec.hints()
	case q.focus == focusEditor && q.cmp.popup.Open():
		return []components.Hint{{Key: "tab", Desc: "complete"}, {Key: "↑↓", Desc: "choose"}, {Key: "esc", Desc: "close list"}}
	case q.focus == focusEditor:
		hs := []components.Hint{{Key: "ctrl+r", Desc: "run"}, {Key: "tab", Desc: "complete"}, {Key: "ctrl+p/n", Desc: "history"}, {Key: "esc", Desc: "results"}}
		if q.req.Busy {
			hs = append([]components.Hint{{Key: "ctrl+c", Desc: "cancel"}}, hs...)
		}
		return hs
	}
	if q.hasRows() {
		return []components.Hint{{Key: "i", Desc: "edit"}, {Key: "enter", Desc: "record"}, {Key: "y", Desc: "copy"}, {Key: "e", Desc: "export csv/json"}}
	}
	return []components.Hint{{Key: "i", Desc: "edit"}, {Key: "ctrl+r", Desc: "run"}}
}

// Help implements workspace.Tab.
func (q *Query) Help() []components.HelpSection {
	if q.rec != nil {
		return []components.HelpSection{q.rec.help()}
	}
	editor := components.HelpSection{Title: "Query editor", Keys: []components.Hint{
		{Key: "ctrl+r", Desc: "run the whole buffer as one statement"},
		{Key: "ctrl+c", Desc: "cancel the running statement (quit when idle)"},
		{Key: "ctrl+p / ctrl+n", Desc: "previous / next statement from history"},
		{Key: "esc", Desc: "leave the editor for the result"},
		{Key: "tab", Desc: "complete after a word, else two spaces"},
		{Key: "ctrl+space", Desc: "list completions here"},
		{Key: "list: tab ↑↓ esc", Desc: "accept / choose (then enter) / close"},
		{Key: "ctrl+a / ctrl+e", Desc: "start / end of line"},
		{Key: "ctrl+k / ctrl+u", Desc: "delete to end / start of line"},
	}}
	result := components.HelpSection{Title: "Result", Keys: []components.Hint{
		{Key: "i", Desc: "back to the editor"},
		{Key: "ctrl+r", Desc: "run the editor's statement"},
		{Key: "↑↓ pgup pgdn g G", Desc: "move between rows"},
		{Key: "← →", Desc: "move between columns"},
		{Key: "enter", Desc: "record view of the row"},
		{Key: "y", Desc: "copy the value"},
		{Key: "e", Desc: "export (tab picks CSV, JSON lines or JSON)"},
		{Key: "E", Desc: "export, starting at JSON lines"},
		{Key: "e then ctrl+y", Desc: "copy to the clipboard instead of a file"},
		{Key: "esc", Desc: "back to connections"},
	}}
	if q.focus == focusEditor {
		return []components.HelpSection{editor}
	}
	return []components.HelpSection{result}
}

// --- running ---

func (q *Query) hasRows() bool { return q.res != nil && q.res.HasRows() && q.err == nil && !q.req.Busy }

// needsConfirm reports whether running stmt asks first (SPEC §7.2): it may
// write and the connection is prod without the read-only guard.
func (q *Query) needsConfirm(stmt string) bool {
	return q.conn.Env == config.EnvProd && !q.conn.IsReadOnly() && sqldb.MayWrite(q.flavor, stmt)
}

func (q *Query) run() tea.Cmd {
	stmt := q.editor.Value()
	switch {
	case sqldb.Blank(q.flavor, stmt):
		q.setNote("nothing to run", false)
		return nil
	case q.req.Busy:
		q.setNote("a statement is running — ctrl+c cancels it", false)
		return nil
	case q.needsConfirm(stmt):
		body := []string{"This statement may change data on a production connection:", ""}
		lines := strings.Split(strings.TrimSpace(stmt), "\n")
		for i, l := range lines {
			if i == 4 {
				body = append(body, fmt.Sprintf("… %d more lines", len(lines)-4))
				break
			}
			body = append(body, "  "+l)
		}
		d := confirm.New(q.theme, confirm.Options{
			Title:  "Run on " + q.conn.Name + " (PROD)?",
			Body:   body,
			Verb:   "run",
			Danger: true,
		})
		q.dialog, q.dialogFor, q.pending = &d, dialogRun, stmt
		return nil
	}
	return q.start(stmt)
}

// start runs stmt and records it in the history.
func (q *Query) start(stmt string) tea.Cmd {
	ctx, gen := q.req.Start()
	// The previous result goes: keys must not act on it while this
	// statement runs or after it is cancelled.
	q.cancelled, q.err, q.res = false, nil, nil
	if q.hist.Add(stmt) {
		q.setNote("not saved to history: the statement contains a password", false)
	}
	sess, limit := q.sess, q.opts.RowLimit
	run := func() tea.Msg {
		msg := queryMsg{gen: gen, stmt: stmt}
		msg.err = sess.Run(ctx, func(ctx context.Context, db sqldb.SQL) error {
			var err error
			msg.res, err = db.Query(ctx, stmt, limit)
			return err
		})
		return msg
	}
	return q.withSpinner(tea.Batch(run, q.saveHistory()))
}

func (q *Query) onQuery(msg queryMsg) {
	if !q.req.Finish(msg.gen) {
		return
	}
	if msg.err != nil {
		q.err, q.res = msg.err, nil
		return
	}
	q.res, q.err = msg.res, nil
	if sqldb.MayWrite(q.flavor, msg.stmt) {
		q.schemaChanged()
	}
	cols := make([]string, len(msg.res.Fields))
	for i, f := range msg.res.Fields {
		cols[i] = f.Name
	}
	rows := make([][]grid.Cell, len(msg.res.Rows))
	for i, r := range msg.res.Rows {
		cells := make([]grid.Cell, len(msg.res.Fields))
		for j := range msg.res.Fields {
			var v any
			if j < len(r) {
				v = r[j]
			}
			cells[j] = Cell(v, msg.res.Fields[j].Type)
		}
		rows[i] = cells
	}
	q.grid.SetData(cols, rows)
}

// errorText is the error for the status bar, with a hint when a
// read-only connection refused a write.
func (q *Query) errorText() string {
	if q.conn.IsReadOnly() && isReadOnlyError(q.err) {
		return "refused: the connection is read-only · " + errText(q.err)
	}
	return errText(q.err)
}

// isReadOnlyError reports a server refusing a write in a read-only
// transaction (SQLSTATE 25006 on every engine).
func isReadOnlyError(err error) bool {
	s := err.Error()
	return strings.Contains(s, "25006") || strings.Contains(strings.ToLower(s), "read-only transaction") ||
		strings.Contains(s, "READ ONLY transaction")
}

func rowCount(n int) string {
	if n == 1 {
		return "1 row"
	}
	return fmt.Sprintf("%d rows", n)
}

func elapsed(d time.Duration) string {
	if d < time.Millisecond {
		return "<1 ms"
	}
	if d < 10*time.Second {
		return fmt.Sprintf("%d ms", d.Round(time.Millisecond).Milliseconds())
	}
	return d.Round(100 * time.Millisecond).String()
}

// affected describes a statement without a result set.
func (q *Query) affected() string {
	if q.res.RowsAffected < 0 {
		return "done"
	}
	if q.res.RowsAffected == 1 {
		return "1 row affected"
	}
	return fmt.Sprintf("%d rows affected", q.res.RowsAffected)
}

func (q *Query) resultTitle() string {
	s := "result"
	switch {
	case q.req.Busy:
		s += " · running…"
	case q.err != nil:
		s += " · error"
	case q.cancelled:
		s += " · cancelled"
	case q.res == nil:
	case q.res.HasRows():
		n := rowCount(len(q.res.Rows))
		if q.res.Truncated {
			n = "first " + n
		}
		s += " · " + n + " · " + elapsed(q.res.Elapsed)
		if first, last := q.grid.VisibleColumns(); q.grid.Columns() > 0 && (first > 0 || last < q.grid.Columns()-1) {
			s += fmt.Sprintf(" · columns %d–%d of %d", first+1, last+1, q.grid.Columns())
		}
	default:
		s += " · " + q.affected() + " · " + elapsed(q.res.Elapsed)
	}
	return s
}

func (q *Query) resultLines(w, h int) []string {
	t := q.theme
	switch {
	case q.req.Busy:
		return []string{t.Dim.Render(fmt.Sprintf("running %s… ctrl+c cancels", q.req.Elapsed().Round(100*time.Millisecond)))}
	case q.err != nil:
		var lines []string
		for _, l := range decode.Lines(q.err.Error()) {
			for _, wl := range components.Wrap(l, w) {
				lines = append(lines, t.Error.Render(wl))
			}
		}
		if q.conn.IsReadOnly() && isReadOnlyError(q.err) {
			lines = append(lines, "", t.Dim.Render("This connection is read-only (env: prod); the server refuses writes."))
			lines = append(lines, t.Dim.Render("Set readonly: false in the config to allow them."))
		}
		return lines
	case q.cancelled:
		return []string{t.Dim.Render("cancelled — ctrl+r runs it again")}
	case q.res == nil:
		return []string{t.Dim.Render("ctrl+r runs the editor's statement · results appear here")}
	case q.res.HasRows():
		return q.grid.View()
	}
	lines := []string{q.affected()}
	if q.res.Command != "" {
		lines = []string{decode.SingleLine(q.res.Command)}
	}
	if q.res.SessionReset {
		lines = append(lines, "", t.Dim.Render("Session settings and transactions do not carry over: each run uses"),
			t.Dim.Render("a pooled connection, and this one was closed after the statement."))
	}
	return lines
}

// --- editor and history ---

func (q *Query) focusEditor() tea.Cmd {
	q.focus = focusEditor
	return q.editor.Focus()
}

func (q *Query) walkHistory(prev bool) tea.Cmd {
	var cmd tea.Cmd
	if q.focus != focusEditor {
		cmd = q.focusEditor()
	}
	if prev {
		s, ok := q.hist.Prev(q.editor.Value())
		if !ok {
			if q.hist.Len() == 0 {
				q.setNote("no history yet", false)
			} else {
				q.setNote("oldest statement in history", false)
			}
			return cmd
		}
		q.editor.SetValue(s)
		q.cmp.top = 0 // SetValue scrolls the textarea to the top
		return cmd
	}
	s, ok := q.hist.Next()
	if !ok {
		q.setNote("newest statement", false)
		return cmd
	}
	q.editor.SetValue(s)
	q.cmp.top = 0
	return cmd
}

func (q *Query) onHistoryLoaded(msg historyLoadedMsg) tea.Cmd {
	q.histLoading = false
	if msg.err != nil {
		// Not loaded: nothing is saved (it would replace the file with
		// this session's statements); the next visit of the tab retries.
		q.setNote("history not loaded, not saving it: "+errText(msg.err), true)
		return nil
	}
	q.histLoaded = true
	added := q.hist.Len() > 0
	q.hist.Load(msg.entries)
	if added {
		// Statements run before the file was read: write them now.
		return q.saveHistory()
	}
	return nil
}

// saveHistory writes the history file in a command, once the file was
// read (saving earlier would drop its entries).
func (q *Query) saveHistory() tea.Cmd {
	if !q.histLoaded {
		return nil
	}
	store, name, version, entries := q.store, q.conn.Name, q.hist.Version(), q.hist.Persisted()
	return func() tea.Msg { return historySavedMsg{err: store.Save(name, version, entries)} }
}

// --- record view, export, dialogs ---

func (q *Query) openRecord(row, col int) {
	rs := &q.res.ResultSet
	q.rec = newRecordView(q.theme, q.setNote, "result", rs, row, col)
	q.rec.follow = func(r *sqldb.ResultSet, row, field int) {
		if q.res != nil && &q.res.ResultSet == r {
			q.grid.SetCursor(row, field)
		}
	}
}

func (q *Query) defaultExportPath(f exportFormat) string {
	name := fmt.Sprintf("%s-%s.%s", q.conn.Name, q.opts.Now().Format("20060102-150405"), f.ext())
	return shortenHome(filepath.Join(q.opts.ExportDir, name), q.opts.Home)
}

func (q *Query) openExport(f exportFormat) tea.Cmd {
	if !q.hasRows() {
		q.setNote("no rows to export — run a query first", false)
		return nil
	}
	n := rowCount(len(q.res.Rows))
	body := []string{fmt.Sprintf("%s of %s.", n, decode.SingleLine(q.conn.Name))}
	if q.res.Truncated {
		body[0] = fmt.Sprintf("The first %s (query_row_limit) of %s.", n, decode.SingleLine(q.conn.Name))
	}
	d := confirm.New(q.theme, confirm.Options{
		Kind:       confirm.Input,
		Title:      "Export result",
		Body:       body,
		Verb:       "export",
		Value:      q.defaultExportPath(f),
		Choices:    formatNames(),
		Choice:     int(f),
		ChoiceName: "format",
		Alt:        keys.CopyExport,
	})
	q.dialog, q.dialogFor = &d, dialogExport
	q.exportRS, q.exportKind = &q.res.ResultSet, f
	return d.Focus()
}

func (q *Query) closeDialog() {
	q.dialog, q.pending, q.exportRS = nil, "", nil
}

func (q *Query) dialogKey(msg tea.KeyMsg) tea.Cmd {
	res, cmd := q.dialog.Update(msg)
	switch res {
	case confirm.Confirmed:
		value, purpose, stmt, rs, f := q.dialog.Value(), q.dialogFor, q.pending, q.exportRS, exportFormat(q.dialog.Choice())
		q.closeDialog()
		if purpose == dialogRun {
			return q.start(stmt)
		}
		q.lastExport = f
		path := expandHome(strings.TrimSpace(value), q.opts.Home)
		return func() tea.Msg {
			return exportDoneMsg{path: path, rows: len(rs.Rows), err: writeExport(path, f, rs)}
		}
	case confirm.AltConfirmed:
		rs, f := q.exportRS, exportFormat(q.dialog.Choice())
		q.closeDialog()
		q.lastExport = f
		return copyExport(f, rs)
	case confirm.Cancelled:
		purpose := q.dialogFor
		q.closeDialog()
		if purpose == dialogRun {
			q.setNote("not run", false)
		} else {
			q.setNote("export cancelled", false)
		}
		return nil
	}
	if q.dialogFor == dialogExport {
		if f := exportFormat(q.dialog.Choice()); f != q.exportKind {
			q.dialog.SetValue(withExt(q.dialog.Value(), q.exportKind, f))
			q.exportKind = f
		}
	}
	return cmd
}

// copyExport renders rs in format f off the update loop and asks the app
// to copy it: ctrl+y in the export dialog.
func copyExport(f exportFormat, rs *sqldb.ResultSet) tea.Cmd {
	return func() tea.Msg {
		text, err := exportText(f, rs)
		if err != nil {
			return exportDoneMsg{err: err}
		}
		return workspace.CopyMsg{Text: text, Done: fmt.Sprintf("copied %s as %s", rowCount(len(rs.Rows)), f)}
	}
}

// mouse handles clicks and the wheel: the editor occupies the rows below
// the top border, the result grid starts after the separator line.
func (q *Query) mouse(m tea.MouseMsg) tea.Cmd {
	if q.dialog != nil {
		return nil
	}
	if m.Action == tea.MouseActionPress {
		q.closeCompletion()
	}
	if q.rec != nil {
		return q.rec.update(m)
	}
	gridTop := q.lastEditorH + 2
	switch {
	case m.Y >= gridTop:
		if m.Action == tea.MouseActionPress && m.Button == tea.MouseButtonLeft && q.focus == focusEditor {
			q.focus = focusResult
			q.editor.Blur()
		}
		if q.hasRows() {
			m.Y -= gridTop
			m.X -= 2
			q.grid.Update(m)
		}
	case m.Y >= 1 && m.Action == tea.MouseActionPress && m.Button == tea.MouseButtonLeft && q.focus != focusEditor:
		return q.focusEditor()
	}
	return nil
}

func (q *Query) withSpinner(cmd tea.Cmd) tea.Cmd {
	if q.spinning || !q.req.Busy {
		return cmd
	}
	q.spinning = true
	return tea.Batch(cmd, q.spin.Tick)
}
