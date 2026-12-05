// Package sqlws is the SQL workspace (SPEC §6.4) for Postgres, MySQL and
// MariaDB: Tables (with its Data, record and DDL views), Query, Activity
// and Info. The tabs share one lazily opened backend (Session) and depend
// only on the sqldb.SQL interface.
package sqlws

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/aurelius15/lode/internal/backend/sqldb"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/components/splitlist"
	"github.com/aurelius15/lode/internal/tui/keys"
	"github.com/aurelius15/lode/internal/tui/session"
	"github.com/aurelius15/lode/internal/tui/theme"
	"github.com/aurelius15/lode/internal/tui/workspace"
)

// SQL workspace keys (SPEC §6.4).
var (
	keyDDL       = key.NewBinding(key.WithKeys("d"))
	keyNamespace = key.NewBinding(key.WithKeys("s"))
	keySystem    = key.NewBinding(key.WithKeys("a"))
	keyNextPage  = key.NewBinding(key.WithKeys("n"))
	keyPrevPage  = key.NewBinding(key.WithKeys("N"))
)

// DescribeDelay debounces side-panel requests while the selection moves.
// Tests that run commands synchronously set it to 0.
var DescribeDelay = 120 * time.Millisecond

// Options configures the SQL workspace.
type Options struct {
	Theme *theme.Theme
	Conn  config.Connection
	// Open opens the backend (resolving the password); called lazily.
	Open OpenFunc
	// Timeout bounds every request (defaults.timeout) except the Query
	// tab's statements.
	Timeout time.Duration
	// Query configures the Query tab.
	Query QueryOptions
	// Refresh is the Activity tab's auto-refresh interval
	// (defaults.refresh).
	Refresh time.Duration
	// Log receives debug events (connection name and action only, never
	// secrets). Nil discards them.
	Log *slog.Logger
}

// New returns the SQL workspace tabs — Tables, Query, Activity and Info —
// and the closer of the shared backend.
func New(o Options) ([]workspace.Tab, workspace.Closer) {
	if o.Refresh <= 0 {
		o.Refresh = config.DefaultRefresh
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	sess := NewSession(o.Conn, o.Open, o.Timeout)
	return []workspace.Tab{
		NewTables(o.Theme, o.Conn, sess),
		NewQuery(o.Theme, o.Conn, sess, o.Query),
		NewActivity(o, sess),
		NewInfo(o, sess),
	}, sess.Close
}

// Messages of the Tables tab's requests.
type (
	listMsg struct {
		gen        int
		namespaces []string // nil when not reloaded
		ns         string
		tables     []sqldb.Table
		err        error
	}
	describeMsg struct {
		gen int
		key string
		det *sqldb.TableDetail
		err error
	}
	describeTick struct{ seq int }
)

// subview is a full-screen view stacked over the list (Data, record and
// DDL views). esc pops it.
type subview interface {
	key(msg tea.KeyMsg) (tea.Cmd, bool)
	update(msg tea.Msg) tea.Cmd
	view(w, h int) string
	status() (string, bool)
	hints() []components.Hint
	help() components.HelpSection
	slot() *session.Slot
	resume() tea.Cmd
}

// modal is a subview that can open a dialog, which takes every key while
// open (esc included).
type modal interface {
	dialogOpen() bool
	// cancel handles ctrl+c before the view's request is stopped (closing
	// the dialog, say) and reports whether it did.
	cancel() bool
}

// dialogOpen reports whether v has an open dialog.
func dialogOpen(v subview) bool {
	m, ok := v.(modal)
	return ok && m.dialogOpen()
}

type detail struct {
	det *sqldb.TableDetail
	err error
}

// Tables is the SQL Tables tab (SPEC §6.4).
type Tables struct {
	theme  *theme.Theme
	sess   *Session
	nsWord string // "schema" or "database"

	namespaces []string
	ns         string // current namespace or sqldb.AllNamespaces; "" before the first load
	showSystem bool
	loaded     bool
	tables     map[string]sqldb.Table
	list       splitlist.Model
	listSlot   session.Slot
	listErr    error
	listWithNS bool // the running list load also reloads namespaces

	details  map[string]detail
	descSlot session.Slot
	descSeq  int
	descKey  string // table the running describe is for

	stack []subview

	spin     spinner.Model
	spinning bool
	note     string
	noteErr  bool
	active   bool
}

var _ workspace.Tab = (*Tables)(nil)

// Columns of the list.
const (
	colName = iota
	colKind
	colRows
	colSize
)

// NewTables returns the Tables tab for c using sess.
func NewTables(t *theme.Theme, c config.Connection, sess *Session) *Tables {
	word := "database"
	if c.Type == config.TypePostgres {
		word = "schema"
	}
	list := splitlist.New(t, []splitlist.Column{
		{Title: "name"},
		{Title: "kind", Max: 11},
		{Title: "rows≈", Right: true},
		{Title: "size", Right: true},
	})
	list.SetSort(colName, false)
	list.SetEmpty("connecting…")
	sp := spinner.New(spinner.WithSpinner(spinner.MiniDot))
	sp.Style = t.Accent
	return &Tables{
		theme:   t,
		sess:    sess,
		nsWord:  word,
		tables:  map[string]sqldb.Table{},
		details: map[string]detail{},
		list:    list,
		spin:    sp,
	}
}

func tableKey(ns, name string) string { return ns + "\x00" + name }

func qualified(tb sqldb.Table) string { return tb.Namespace + "." + tb.Name }

// errText is the one-line form of an error for the status bar.
func errText(err error) string {
	if errors.Is(err, sqldb.ErrNotFound) {
		return "table not found (dropped?) — r refreshes"
	}
	s, _, _ := strings.Cut(err.Error(), "\n")
	return decode.SingleLine(s)
}

func (t *Tables) setNote(s string, isErr bool) { t.note, t.noteErr = s, isErr }

func copyCmd(s string) tea.Cmd {
	return func() tea.Msg { return workspace.CopyMsg{Text: s} }
}

// --- workspace.Tab ---

// Activate implements workspace.Tab: the first activation loads the list;
// later ones resume requests interrupted by Deactivate.
func (t *Tables) Activate() tea.Cmd {
	t.active = true
	var cmds []tea.Cmd
	if !t.loaded && !t.listSlot.Busy || t.listSlot.Interrupted {
		cmds = append(cmds, t.loadList(t.listWithNS || t.namespaces == nil))
	}
	for _, v := range t.stack {
		if v.slot().Interrupted {
			cmds = append(cmds, v.resume())
		}
	}
	// The side panel's details may be missing because a request or a
	// debounce tick was dropped while the tab was hidden.
	t.descSlot.Interrupted = false
	if k := t.list.SelectedKey(); t.loaded && k != "" && !t.descSlot.Busy {
		if _, ok := t.details[k]; !ok {
			cmds = append(cmds, t.scheduleDescribe())
		}
	}
	return t.withSpinner(tea.Batch(cmds...))
}

// Deactivate implements workspace.Tab: it cancels every in-flight request
// and remembers to resume them.
func (t *Tables) Deactivate() {
	t.active = false
	t.listSlot.Interrupt()
	t.descSlot.Interrupt()
	for _, v := range t.stack {
		v.slot().Interrupt()
	}
}

// Cancel implements workspace.Tab: ctrl+c cancels the visible view's load.
func (t *Tables) Cancel() bool {
	if n := len(t.stack); n > 0 {
		if m, ok := t.stack[n-1].(modal); ok && m.cancel() {
			return true
		}
		if t.stack[n-1].slot().Stop() {
			t.setNote("cancelled — r retries", false)
			return true
		}
		return false
	}
	cancelled := false
	if t.listSlot.Stop() {
		cancelled = true
		if !t.loaded {
			t.list.SetEmpty("cancelled")
		}
	}
	if t.descSlot.Stop() && t.descKey != "" {
		// Marks the table the request was for, which is not necessarily
		// the selected one: the selection may have moved meanwhile.
		// Shown in the side panel; selecting the row again retries.
		cancelled = true
		t.details[t.descKey] = detail{err: errCancelled}
	}
	if cancelled {
		t.setNote("cancelled — r retries", false)
	}
	return cancelled
}

// errCancelled marks details whose loading the user cancelled.
var errCancelled = errors.New("cancelled — r retries")

// Capturing implements workspace.Tab: the filter and dialogs take plain
// keys.
func (t *Tables) Capturing() bool {
	if n := len(t.stack); n > 0 {
		return dialogOpen(t.stack[n-1])
	}
	return t.list.Filtering()
}

// Key implements workspace.Tab.
func (t *Tables) Key(msg tea.KeyMsg) (tea.Cmd, bool) {
	t.note = ""
	if n := len(t.stack); n > 0 {
		if key.Matches(msg, keys.Esc) && !dialogOpen(t.stack[n-1]) {
			t.pop()
			return nil, true
		}
		cmd, ok := t.stack[n-1].key(msg)
		return t.withSpinner(cmd), ok
	}
	if !t.list.Filtering() {
		switch {
		case key.Matches(msg, keys.Enter):
			return t.withSpinner(t.openData()), true
		case key.Matches(msg, keyDDL):
			return t.withSpinner(t.openDDL()), true
		case key.Matches(msg, keyNamespace):
			return t.withSpinner(t.cycleNamespace()), true
		case key.Matches(msg, keySystem):
			t.showSystem = !t.showSystem
			return t.withSpinner(t.loadList(true)), true
		case key.Matches(msg, keys.Refresh):
			t.descSlot.Stop() // its result would predate the refresh
			t.details = map[string]detail{}
			return t.withSpinner(t.loadList(true)), true
		case key.Matches(msg, keys.Copy):
			if tb, ok := t.selected(); ok {
				return copyCmd(qualified(tb)), true
			}
			return nil, true
		}
	}
	prev := t.list.SelectedKey()
	cmd, ok := t.list.Update(msg)
	return tea.Batch(cmd, t.selectionMoved(prev)), ok
}

// Update implements workspace.Tab.
func (t *Tables) Update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case spinner.TickMsg:
		if !t.busy() {
			t.spinning = false
			return nil
		}
		var cmd tea.Cmd
		t.spin, cmd = t.spin.Update(msg)
		return cmd
	case listMsg:
		return t.onList(msg)
	case describeTick:
		if msg.seq != t.descSeq {
			return nil
		}
		return t.withSpinner(t.describeSelected())
	case describeMsg:
		if !t.descSlot.Finish(msg.gen) {
			return nil
		}
		t.details[msg.key] = detail{det: msg.det, err: msg.err}
		if msg.err != nil {
			t.setNote(errText(msg.err), true)
		}
		return nil
	case pageMsg:
		msg.v.onPage(msg)
		return nil
	case orderIndexMsg:
		return t.withSpinner(msg.v.onOrderIndex(msg))
	case ddlMsg:
		msg.v.onDDL(msg)
		return nil
	case tea.MouseMsg:
		if n := len(t.stack); n > 0 {
			return t.withSpinner(t.stack[n-1].update(msg))
		}
		prev := t.list.SelectedKey()
		cmd, _ := t.list.Update(msg)
		return tea.Batch(cmd, t.selectionMoved(prev))
	}
	// Filter cursor blinks.
	cmd, _ := t.list.Update(msg)
	return cmd
}

// View implements workspace.Tab.
func (t *Tables) View(w, h int) string {
	if n := len(t.stack); n > 0 {
		return t.stack[n-1].view(w, h)
	}
	t.list.SetSize(w, h)
	return t.list.View(t.listTitle(), t.side)
}

// Status implements workspace.Tab.
func (t *Tables) Status() (string, bool) {
	var (
		text  string
		isErr bool
		s     *session.Slot
	)
	if n := len(t.stack); n > 0 {
		text, isErr = t.stack[n-1].status()
		s = t.stack[n-1].slot()
	} else if t.listSlot.Busy {
		what := "loading tables"
		if t.ns == "" {
			what = "connecting"
		}
		text, s = what+"…", &t.listSlot
	}
	if t.note != "" && (s == nil || !s.Busy) {
		return t.note, t.noteErr
	}
	if s != nil && s.Busy {
		return fmt.Sprintf("%s %s %s", t.spin.View(), text, s.Elapsed().Round(100*time.Millisecond)), false
	}
	return text, isErr
}

// Hints implements workspace.Tab.
func (t *Tables) Hints() []components.Hint {
	if n := len(t.stack); n > 0 {
		return t.stack[n-1].hints()
	}
	if t.list.Filtering() {
		return []components.Hint{{Key: "enter", Desc: "apply"}, {Key: "esc", Desc: "clear"}, {Key: "↑↓", Desc: "move"}}
	}
	return []components.Hint{
		{Key: "enter", Desc: "preview"}, {Key: "d", Desc: "DDL"}, {Key: "u", Desc: "usql"}, {Key: "s", Desc: t.nsWord},
		{Key: "a", Desc: "system " + t.nsWord + "s"}, {Key: "y", Desc: "copy name"},
	}
}

// Handoff implements workspace.Handoffer: `u` opens usql on the
// connection (SPEC §6.7).
func (t *Tables) Handoff() workspace.HandoffMsg { return workspace.HandoffMsg{} }

// Help implements workspace.Tab.
func (t *Tables) Help() []components.HelpSection {
	if n := len(t.stack); n > 0 {
		return []components.HelpSection{t.stack[n-1].help()}
	}
	return []components.HelpSection{{Title: "Tables", Keys: []components.Hint{
		{Key: "enter", Desc: "preview data"},
		{Key: "d", Desc: "show DDL"},
		{Key: "s", Desc: "next " + t.nsWord + " (* = all)"},
		{Key: "a", Desc: "show / hide system " + t.nsWord + "s"},
		{Key: "/", Desc: "filter (esc clears)"},
		{Key: "< > / S", Desc: "sort column / direction"},
		{Key: "↑↓ pgup pgdn g G", Desc: "move"},
		{Key: "v", Desc: "toggle side panel"},
		{Key: "y", Desc: "copy table name"},
		{Key: "r", Desc: "refresh"},
		{Key: "esc", Desc: "clear filter / back to connections"},
	}}}
}

// --- list ---

// busy reports whether any request runs (for the spinner).
func (t *Tables) busy() bool {
	if t.listSlot.Busy || t.descSlot.Busy {
		return true
	}
	for _, v := range t.stack {
		if v.slot().Busy {
			return true
		}
	}
	return false
}

// withSpinner starts the spinner along with cmd when something is loading.
func (t *Tables) withSpinner(cmd tea.Cmd) tea.Cmd {
	if t.spinning || !t.busy() {
		return cmd
	}
	t.spinning = true
	return tea.Batch(cmd, t.spin.Tick)
}

// loadList loads the tables of the current namespace, and the namespaces
// first when withNamespaces is set (or nothing is loaded yet).
func (t *Tables) loadList(withNamespaces bool) tea.Cmd {
	ctx, gen := t.listSlot.Start()
	if t.ns == "" {
		withNamespaces = true
	}
	t.listWithNS = withNamespaces
	sess, cur, sys := t.sess, t.ns, t.showSystem
	return t.withSpinner(func() tea.Msg {
		msg := listMsg{gen: gen, ns: cur}
		msg.err = sess.Do(ctx, func(ctx context.Context, db sqldb.SQL) error {
			if withNamespaces {
				nss, err := db.Namespaces(ctx, sys)
				if err != nil {
					return err
				}
				msg.namespaces = nss
				msg.ns = pickNamespace(cur, db.DefaultNamespace(), nss)
			}
			var err error
			msg.tables, err = db.Tables(ctx, msg.ns)
			return err
		})
		return msg
	})
}

// pickNamespace keeps the current namespace when it still exists, else
// takes the default one, else all.
func pickNamespace(cur, def string, list []string) string {
	switch {
	case cur == sqldb.AllNamespaces || cur != "" && slices.Contains(list, cur):
		return cur
	case def != "" && slices.Contains(list, def):
		return def
	}
	return sqldb.AllNamespaces
}

func (t *Tables) onList(msg listMsg) tea.Cmd {
	if !t.listSlot.Finish(msg.gen) {
		return nil
	}
	if msg.err != nil {
		t.listErr = msg.err
		t.setNote(errText(msg.err), true)
		if !t.loaded {
			t.list.SetEmpty("could not load tables — r retries")
		}
		return nil
	}
	if msg.namespaces != nil {
		t.namespaces = msg.namespaces
	}
	t.ns, t.loaded, t.listErr = msg.ns, true, nil
	t.setTables(msg.tables)
	return t.scheduleDescribe()
}

func (t *Tables) setTables(ts []sqldb.Table) {
	all := t.ns == sqldb.AllNamespaces
	t.tables = make(map[string]sqldb.Table, len(ts))
	rows := make([]splitlist.Row, 0, len(ts))
	for _, tb := range ts {
		k := tableKey(tb.Namespace, tb.Name)
		t.tables[k] = tb
		name := tb.Name
		if all {
			name = qualified(tb)
		}
		rows = append(rows, splitlist.Row{Key: k, Cells: []splitlist.Cell{
			splitlist.TextCell(name),
			splitlist.TextCell(tb.Kind),
			numCell(components.HumanCount(tb.Rows), tb.Rows),
			numCell(components.HumanBytes(tb.Size), tb.Size),
		}})
	}
	t.list.SetEmpty("no tables in " + t.nsLabel())
	t.list.SetRows(rows)
}

func numCell(text string, n int64) splitlist.Cell {
	if n < 0 {
		return splitlist.Cell{Text: text, Dim: true}
	}
	return splitlist.Cell{Text: text, Sort: n}
}

func (t *Tables) nsLabel() string {
	if t.ns == sqldb.AllNamespaces {
		return "all " + t.nsWord + "s"
	}
	return t.ns
}

func (t *Tables) cycleNamespace() tea.Cmd {
	if !t.loaded && t.namespaces == nil {
		return nil
	}
	opts := append(slices.Clone(t.namespaces), sqldb.AllNamespaces)
	i := slices.Index(opts, t.ns)
	t.ns = opts[(i+1)%len(opts)]
	t.loaded = false
	t.list.SetEmpty("loading…")
	t.list.SetRows(nil)
	return t.loadList(false)
}

func (t *Tables) listTitle() string {
	if t.ns == "" {
		return "tables"
	}
	n := t.list.Total()
	count := fmt.Sprintf("%d tables", n)
	if n == 1 {
		count = "1 table"
	}
	if t.list.Len() != n {
		count = fmt.Sprintf("%d of %s", t.list.Len(), count)
	}
	title := t.nsLabel() + " · " + count
	if t.showSystem {
		title += " · system shown"
	}
	return decode.SingleLine(title)
}

func (t *Tables) selected() (sqldb.Table, bool) {
	tb, ok := t.tables[t.list.SelectedKey()]
	return tb, ok
}

// selectionMoved schedules the side panel's details when the selection
// changed.
func (t *Tables) selectionMoved(prev string) tea.Cmd {
	if t.list.SelectedKey() == prev {
		return nil
	}
	return t.scheduleDescribe()
}

func (t *Tables) scheduleDescribe() tea.Cmd {
	t.descSeq++
	seq := t.descSeq
	return tea.Tick(DescribeDelay, func(time.Time) tea.Msg { return describeTick{seq: seq} })
}

func (t *Tables) describeSelected() tea.Cmd {
	k := t.list.SelectedKey()
	tb, ok := t.tables[k]
	if !ok || !t.active {
		return nil
	}
	if d, ok := t.details[k]; ok && d.err == nil {
		return nil
	}
	ctx, gen := t.descSlot.Start()
	t.descKey = k
	sess := t.sess
	return func() tea.Msg {
		msg := describeMsg{gen: gen, key: k}
		msg.err = sess.Do(ctx, func(ctx context.Context, db sqldb.SQL) error {
			var err error
			msg.det, err = db.Describe(ctx, tb.Namespace, tb.Name)
			return err
		})
		return msg
	}
}

// --- side panel ---

func (t *Tables) side(w, h int) (string, []string) {
	th := t.theme
	tb, ok := t.selected()
	if !ok {
		return t.nsWord, nil
	}
	title := decode.SingleLine(qualified(tb))
	d, ok := t.details[tableKey(tb.Namespace, tb.Name)]
	switch {
	case !ok:
		return title, []string{th.Dim.Render("loading…")}
	case d.err != nil:
		var lines []string
		for _, l := range components.Wrap(errText(d.err), w) {
			lines = append(lines, th.Error.Render(l))
		}
		return title, lines
	}
	lines := detailLines(th, d.det, w)
	if len(lines) > h {
		more := len(lines) - h + 1
		lines = append(lines[:h-1], th.Dim.Render(fmt.Sprintf("… %d more lines · d shows the DDL", more)))
	}
	return title, lines
}

// detailLines renders a table's details for the side panel.
func detailLines(th *theme.Theme, det *sqldb.TableDetail, w int) []string {
	safe := decode.SingleLine
	summary := []string{det.Kind}
	if det.Rows >= 0 {
		summary = append(summary, "≈ "+components.HumanCount(det.Rows)+" rows")
	}
	if det.Size >= 0 {
		summary = append(summary, components.HumanBytes(det.Size))
	}
	lines := []string{th.Dim.Render(strings.Join(summary, " · "))}

	lines = append(lines, th.Group.Render("COLUMNS"))
	nameW, typeW := 0, 0
	for _, c := range det.Columns {
		nameW = max(nameW, lipgloss.Width(safe(c.Name)))
		typeW = max(typeW, lipgloss.Width(safe(shortType(c.Type))))
	}
	nameW, typeW = min(nameW, max(w/3, 8)), min(typeW, max(w/3, 8))
	for _, c := range det.Columns {
		line := components.Fit(safe(c.Name), nameW) + "  " + th.Dim.Render(components.Fit(safe(shortType(c.Type)), typeW))
		if flags := columnFlags(c); flags != "" {
			line += "  " + safe(flags)
		}
		lines = append(lines, line)
	}

	if len(det.Indexes) > 0 {
		lines = append(lines, th.Group.Render("INDEXES"))
		for _, ix := range det.Indexes {
			var tags []string
			switch {
			case ix.Primary:
				tags = append(tags, "primary")
			case ix.Unique:
				tags = append(tags, "unique")
			}
			if ix.Method != "" && ix.Method != "btree" {
				tags = append(tags, ix.Method)
			}
			line := safe(ix.Name) + "  (" + safe(strings.Join(ix.Columns, ", ")) + ")"
			if len(tags) > 0 {
				line += "  " + th.Dim.Render(strings.Join(tags, " "))
			}
			lines = append(lines, line)
		}
	}
	if len(det.ForeignKeys) > 0 {
		lines = append(lines, th.Group.Render("FOREIGN KEYS"))
		for _, fk := range det.ForeignKeys {
			lines = append(lines, safe(fmt.Sprintf("(%s) → %s.%s(%s)",
				strings.Join(fk.Columns, ", "), fk.RefNamespace, fk.RefTable, strings.Join(fk.RefColumns, ", "))))
		}
	}
	if len(det.ReferencedBy) > 0 {
		lines = append(lines, th.Group.Render("REFERENCED BY"))
		for _, fk := range det.ReferencedBy {
			lines = append(lines, safe(fmt.Sprintf("%s.%s(%s) → (%s)",
				fk.Namespace, fk.Table, strings.Join(fk.Columns, ", "), strings.Join(fk.RefColumns, ", "))))
		}
	}
	return lines
}

// typeAbbrev shortens Postgres' long type names for the narrow side panel
// (the names psql users know); the DDL view keeps the full names.
var typeAbbrev = strings.NewReplacer(
	"timestamp with time zone", "timestamptz",
	"timestamp without time zone", "timestamp",
	"time with time zone", "timetz",
	"time without time zone", "time",
	"character varying", "varchar",
	"double precision", "float8",
	"bit varying", "varbit",
)

func shortType(t string) string {
	t = typeAbbrev.Replace(t)
	if rest, ok := strings.CutPrefix(t, "character"); ok && (rest == "" || rest[0] == '(' || rest[0] == '[') {
		return "char" + rest
	}
	return t
}

// columnFlags renders key, nullability, key roles, extra and default of a
// column ("PK", "not null  fk ix", "not null  default now()"). The default,
// often the longest part, comes last so a narrow panel only cuts it.
func columnFlags(c sqldb.Column) string {
	pk := slices.Contains(c.Key, sqldb.KeyPrimary)
	var parts []string
	if pk {
		parts = append(parts, sqldb.KeyPrimary)
	}
	if !c.Nullable && !pk {
		parts = append(parts, "not null")
	}
	var other []string
	for _, k := range c.Key {
		if k != sqldb.KeyPrimary {
			other = append(other, k)
		}
	}
	if len(other) > 0 {
		parts = append(parts, strings.Join(other, " "))
	}
	if c.Extra != "" {
		parts = append(parts, c.Extra)
	}
	if c.Default != "" {
		parts = append(parts, "default "+c.Default)
	}
	return strings.Join(parts, "  ")
}

// --- stacked views ---

func (t *Tables) push(v subview) { t.stack = append(t.stack, v) }

// pop leaves the top view, cancelling its requests.
func (t *Tables) pop() {
	n := len(t.stack)
	t.stack[n-1].slot().Stop()
	t.stack = t.stack[:n-1]
}

func (t *Tables) openData() tea.Cmd {
	tb, ok := t.selected()
	if !ok {
		return nil
	}
	v := newDataView(t, tb)
	t.push(v)
	return v.load(sqldb.PageCursor{}, 1)
}

func (t *Tables) openDDL() tea.Cmd {
	tb, ok := t.selected()
	if !ok {
		return nil
	}
	v := newDDLView(t, tb)
	t.push(v)
	return v.load()
}

// frame renders a full-width single-pane frame of lines.
func (t *Tables) frame(w, h int, title string, lines []string) string {
	return components.Frame(t.theme, h, components.Pane{Title: title, Lines: lines, Width: w - 2})
}
