package sqlws

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/backend/sqldb"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/components/confirm"
	"github.com/aurelius15/lode/internal/tui/components/splitlist"
	"github.com/aurelius15/lode/internal/tui/keys"
	"github.com/aurelius15/lode/internal/tui/session"
	"github.com/aurelius15/lode/internal/tui/theme"
	"github.com/aurelius15/lode/internal/tui/workspace"
)

// Activity tab keys (SPEC §6.4).
var (
	keyIdleSessions = key.NewBinding(key.WithKeys("a"))
	keyCancelQuery  = key.NewBinding(key.WithKeys("x"))
	keyTerminate    = key.NewBinding(key.WithKeys("X"))
)

// queryPreview caps the query text kept for a list cell; the side panel
// shows all of it.
const queryPreview = 256

// readOnlySessionNote explains why cancelling or terminating is refused
// (SPEC §7.1).
func readOnlySessionNote(terminate bool) string {
	what := "cancelling queries"
	if terminate {
		what = "terminating sessions"
	}
	return "read-only connection: " + what + " is disabled (set readonly: false to allow it)"
}

// Messages of the Activity tab's requests.
type (
	activityMsg struct {
		gen      int
		sessions []sqldb.Session
		took     time.Duration
		err      error
	}
	sessionActionMsg struct {
		gen       int
		id        string
		terminate bool
		err       error
	}
)

// Activity is the SQL Activity tab (SPEC §6.4): the server's sessions,
// refreshed every defaults.refresh, with cancel (x) and terminate (X).
type Activity struct {
	theme    *theme.Theme
	conn     config.Connection
	sess     *Session
	log      *slog.Logger
	readOnly bool
	idWord   string // "pid" (Postgres) or "id"

	showIdle   bool
	loaded     bool
	sessions   map[string]sqldb.Session
	hidden     int
	list       splitlist.Model
	listSlot   session.Slot
	refresh    session.Refresh
	refreshErr error

	dialog    *confirm.Model
	target    sqldb.Session // the session the dialog is about
	terminate bool
	actSlot   session.Slot // the running cancel / terminate

	spin     spinner.Model
	spinning bool
	note     string
	noteErr  bool
	active   bool
}

var _ workspace.Tab = (*Activity)(nil)

// Columns of the sessions list.
const (
	colSessID = iota
	colUser
	colDB
	colClient
	colState
	colDuration
	colQuery
)

// NewActivity returns the Activity tab.
func NewActivity(o Options, sess *Session) *Activity {
	t := o.Theme
	word := "id"
	if o.Conn.Type == config.TypePostgres {
		word = "pid"
	}
	list := splitlist.New(t, []splitlist.Column{
		{Title: word, Right: true},
		{Title: "user", Max: 12, Shrink: true},
		{Title: "db", Max: 12, Shrink: true},
		{Title: "client", Max: 21, Shrink: true, Drop: 1},
		{Title: "state", Max: 16, Shrink: true},
		{Title: "duration", Right: true},
		{Title: "query", Flex: true, Min: 16},
	})
	list.SetSort(colDuration, true)
	list.SetEmpty("connecting…")
	sp := spinner.New(spinner.WithSpinner(spinner.MiniDot))
	sp.Style = t.Accent
	log := o.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Activity{
		theme:    t,
		conn:     o.Conn,
		sess:     sess,
		log:      log,
		readOnly: o.Conn.IsReadOnly(),
		idWord:   word,
		sessions: map[string]sqldb.Session{},
		list:     list,
		refresh:  session.NewRefresh(o.Refresh),
		spin:     sp,
	}
}

func (a *Activity) setNote(s string, isErr bool) { a.note, a.noteErr = s, isErr }

// --- workspace.Tab ---

// Activate implements workspace.Tab: it refreshes now and starts the
// auto-refresh.
func (a *Activity) Activate() tea.Cmd {
	a.active = true
	if a.listSlot.Busy {
		return nil
	}
	return a.withSpinner(a.load())
}

// Deactivate implements workspace.Tab: it stops the auto-refresh and the
// running refresh (SPEC §8). A cancel or terminate already sent is not
// interrupted.
func (a *Activity) Deactivate() {
	a.active = false
	a.refresh.Stop()
	a.listSlot.Interrupt()
}

// Cancel implements workspace.Tab: ctrl+c closes the dialog, stops a
// cancel / terminate request or the first load. A background refresh is
// not the user's operation: it keeps running, and ctrl+c quits.
func (a *Activity) Cancel() bool {
	switch {
	case a.dialog != nil:
		a.dialog = nil
		a.setNote("nothing was sent", false)
		return true
	case a.actSlot.Stop():
		a.setNote("stopped waiting — the server may have acted already · r refreshes", false)
		return true
	case !a.loaded && a.listSlot.Stop():
		a.list.SetEmpty("cancelled — r retries")
		a.setNote("cancelled — r retries", false)
		return true
	}
	return false
}

// Capturing implements workspace.Tab: the filter and the dialog take
// plain keys.
func (a *Activity) Capturing() bool { return a.dialog != nil || a.list.Filtering() }

// Key implements workspace.Tab.
func (a *Activity) Key(msg tea.KeyMsg) (tea.Cmd, bool) {
	a.note = ""
	if a.dialog != nil {
		return a.dialogKey(msg), true
	}
	if !a.list.Filtering() {
		switch {
		case key.Matches(msg, keyCancelQuery):
			return a.openConfirm(false), true
		case key.Matches(msg, keyTerminate):
			return a.openConfirm(true), true
		case key.Matches(msg, keys.Refresh):
			if a.listSlot.Busy {
				return nil, true
			}
			return a.withSpinner(a.load()), true
		case key.Matches(msg, keys.Copy):
			return a.copyQuery(), true
		case key.Matches(msg, keyIdleSessions):
			a.showIdle = !a.showIdle
			a.setRows()
			return nil, true
		}
	}
	return a.list.Update(msg)
}

// Update implements workspace.Tab.
func (a *Activity) Update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case spinner.TickMsg:
		if !a.busy() {
			a.spinning = false
			return nil
		}
		var cmd tea.Cmd
		a.spin, cmd = a.spin.Update(msg)
		return cmd
	case session.RefreshTick:
		if !a.refresh.Due(msg) || !a.active || a.listSlot.Busy {
			return nil
		}
		return a.load()
	case activityMsg:
		return a.onActivity(msg)
	case sessionActionMsg:
		return a.onAction(msg)
	case tea.MouseMsg:
		if a.dialog != nil {
			return nil
		}
		cmd, _ := a.list.Update(msg)
		return cmd
	}
	if a.dialog != nil {
		_, cmd := a.dialog.Update(msg) // cursor blinks
		return cmd
	}
	cmd, _ := a.list.Update(msg)
	return cmd
}

// View implements workspace.Tab.
func (a *Activity) View(w, h int) string {
	a.list.SetSize(w, h)
	base := a.list.View(a.listTitle(), a.side)
	if a.dialog != nil {
		return a.dialog.Over(base, w, h)
	}
	return base
}

// Status implements workspace.Tab.
func (a *Activity) Status() (string, bool) {
	switch {
	case a.actSlot.Busy:
		what := "cancelling the query of " + a.target.ID
		if a.terminate {
			what = "terminating session " + a.target.ID
		}
		return fmt.Sprintf("%s %s… %s", a.spin.View(), what, a.actSlot.Elapsed().Round(100*time.Millisecond)), false
	case a.note != "":
		return a.note, a.noteErr
	case a.listSlot.Busy && !a.loaded:
		return fmt.Sprintf("%s loading sessions… %s", a.spin.View(), a.listSlot.Elapsed().Round(100*time.Millisecond)), false
	case a.refreshErr != nil && !a.loaded:
		return "could not load sessions: " + errText(a.refreshErr), true
	case a.refreshErr != nil:
		return "refresh failed: " + errText(a.refreshErr), true
	}
	return "", false
}

// Hints implements workspace.Tab.
func (a *Activity) Hints() []components.Hint {
	switch {
	case a.dialog != nil:
		return nil
	case a.list.Filtering():
		return []components.Hint{{Key: "enter", Desc: "apply"}, {Key: "esc", Desc: "clear"}, {Key: "↑↓", Desc: "move"}}
	}
	var hs []components.Hint
	if !a.readOnly {
		hs = append(hs, components.Hint{Key: "x", Desc: "cancel query"}, components.Hint{Key: "X", Desc: "terminate"})
	}
	idle := "show idle"
	if a.showIdle {
		idle = "hide idle"
	}
	return append(hs, components.Hint{Key: "a", Desc: idle}, components.Hint{Key: "y", Desc: "copy query"})
}

// Help implements workspace.Tab.
func (a *Activity) Help() []components.HelpSection {
	var ks []components.Hint
	if !a.readOnly {
		ks = append(ks,
			components.Hint{Key: "x", Desc: "cancel the running query"},
			components.Hint{Key: "X", Desc: "terminate the session"},
		)
	}
	ks = append(ks,
		components.Hint{Key: "a", Desc: "show / hide idle sessions"},
		components.Hint{Key: "/", Desc: "filter (esc clears)"},
		components.Hint{Key: "< > / S", Desc: "sort column / direction"},
		components.Hint{Key: "v", Desc: "toggle side panel"},
		components.Hint{Key: "y", Desc: "copy the query"},
		components.Hint{Key: "r", Desc: fmt.Sprintf("refresh now (auto every %s)", a.refresh.Interval())},
		components.Hint{Key: "esc", Desc: "clear filter / back to connections"},
	)
	return []components.HelpSection{{Title: "Activity", Keys: ks}}
}

// --- loading ---

func (a *Activity) busy() bool {
	return a.listSlot.Busy && !a.loaded || a.actSlot.Busy
}

func (a *Activity) withSpinner(cmd tea.Cmd) tea.Cmd {
	if a.spinning || !a.busy() {
		return cmd
	}
	a.spinning = true
	return tea.Batch(cmd, a.spin.Tick)
}

// load refreshes the sessions (idle ones included, so `a` needs no
// request); the next auto-refresh is scheduled when it finishes. The time
// measured for the back-off is the Activity call only, not connecting.
func (a *Activity) load() tea.Cmd {
	a.refresh.Stop()
	ctx, gen := a.listSlot.Start()
	sess := a.sess
	return func() tea.Msg {
		msg := activityMsg{gen: gen}
		msg.err = sess.Do(ctx, func(ctx context.Context, db sqldb.SQL) error {
			start := time.Now()
			var err error
			msg.sessions, err = db.Activity(ctx, true)
			msg.took = time.Since(start)
			return err
		})
		return msg
	}
}

func (a *Activity) onActivity(msg activityMsg) tea.Cmd {
	if !a.listSlot.Finish(msg.gen) {
		return nil
	}
	if msg.err != nil && !a.loaded {
		// Not connected yet (or the first read failed): no auto-refresh,
		// so a failing password source is not asked every few seconds.
		a.log.Debug("sql activity load failed", "conn", a.conn.Name, "err", msg.err)
		a.refreshErr = msg.err
		a.list.SetEmpty("could not load sessions — r retries")
		return nil
	}
	var next tea.Cmd
	if a.active {
		wasBackedOff := a.refresh.BackedOff()
		next = a.refresh.Done(msg.took)
		if a.refresh.BackedOff() && !wasBackedOff {
			a.setNote(fmt.Sprintf("refresh took %s: refreshing every %s", msg.took.Round(100*time.Millisecond), a.refresh.Interval()), false)
		}
	}
	if msg.err != nil {
		if a.refreshErr == nil {
			a.log.Debug("sql activity refresh failed", "conn", a.conn.Name, "err", msg.err)
		}
		a.refreshErr = msg.err
		return next
	}
	a.refreshErr = nil
	a.loaded = true
	a.sessions = make(map[string]sqldb.Session, len(msg.sessions))
	for _, s := range msg.sessions {
		a.sessions[s.ID] = s
	}
	a.setRows()
	return next
}

// hiddenByDefault reports whether `a` is needed to see a session: idle
// ones and background processes.
func hiddenByDefault(s sqldb.Session) bool { return s.Idle || s.Background }

func (a *Activity) setRows() {
	rows := make([]splitlist.Row, 0, len(a.sessions))
	a.hidden = 0
	for _, id := range slices.SortedFunc(maps.Keys(a.sessions), compareIDs) {
		s := a.sessions[id]
		dim := hiddenByDefault(s)
		if dim && !a.showIdle {
			a.hidden++
			continue
		}
		cell := func(text string, sort any) splitlist.Cell { return splitlist.Cell{Text: text, Sort: sort, Dim: dim} }
		var dur any
		if s.Duration >= 0 {
			dur = int64(s.Duration)
		}
		var idSort any = id
		if n, err := strconv.ParseInt(id, 10, 64); err == nil {
			idSort = n
		}
		rows = append(rows, splitlist.Row{Key: id, Cells: []splitlist.Cell{
			cell(id, idSort),
			cell(s.User, s.User),
			cell(s.DB, s.DB),
			cell(clientHost(s.Client), s.Client),
			cell(shortState(s.State), s.State),
			cell(humanDuration(s.Duration), dur),
			cell(oneLine(s.Query), s.Query),
		}})
	}
	empty := "no sessions"
	if a.hidden > 0 {
		empty = "no active sessions — a shows idle ones"
	}
	a.list.SetEmpty(empty)
	a.list.SetRows(rows)
}

// compareIDs orders numeric ids numerically.
func compareIDs(x, y string) int {
	if len(x) != len(y) {
		return len(x) - len(y)
	}
	return strings.Compare(x, y)
}

// clientHost drops the port from "addr:port" for the list; the side
// panel shows the whole client.
func clientHost(c string) string {
	host, port, err := net.SplitHostPort(c)
	if err != nil || port == "" {
		return c
	}
	if _, err := strconv.Atoi(port); err != nil {
		return c
	}
	return host
}

// shortState abbreviates states for the list (the side panel shows them
// whole): Postgres "idle in transaction" is "idle in tx"; MySQL / MariaDB
// queries show their stage ("executing" for "Query · executing").
func shortState(s string) string {
	if rest, ok := strings.CutPrefix(s, "Query · "); ok {
		return rest
	}
	s = strings.Replace(s, "Sleep · in transaction", "Sleep in tx", 1)
	return strings.Replace(s, "idle in transaction", "idle in tx", 1)
}

// oneLine is a query on one line for the list: white space collapsed,
// cut to queryPreview runes, made safe for the terminal.
func oneLine(q string) string {
	if len(q) > 4*queryPreview {
		q = q[:4*queryPreview]
	}
	q = strings.Join(strings.Fields(q), " ")
	if r := []rune(q); len(r) > queryPreview {
		q = string(r[:queryPreview]) + "…"
	}
	return decode.SingleLine(q)
}

// humanDuration formats a session's duration: 3.2s, 42s, 4m12s, 2h05m,
// 3d4h; negative is unknown (–).
func humanDuration(d time.Duration) string {
	switch {
	case d < 0:
		return components.Unknown
	case d < 10*time.Second:
		s := strconv.FormatFloat(math.Floor(d.Seconds()*10)/10, 'f', 1, 64)
		return strings.TrimSuffix(s, ".0") + "s"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d/time.Second))
	case d < time.Hour:
		return fmt.Sprintf("%dm%02ds", int(d/time.Minute), int(d%time.Minute/time.Second))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d/time.Hour), int(d%time.Hour/time.Minute))
	}
	return fmt.Sprintf("%dd%dh", int(d/(24*time.Hour)), int(d%(24*time.Hour)/time.Hour))
}

func (a *Activity) listTitle() string {
	if !a.loaded {
		return "sessions"
	}
	n := a.list.Total()
	title := fmt.Sprintf("sessions · %d", n)
	if a.list.Len() != n {
		title = fmt.Sprintf("sessions · %d of %d", a.list.Len(), n)
	}
	switch {
	case a.showIdle:
		title += " · idle shown"
	case a.hidden > 0:
		title += fmt.Sprintf(" · %d idle hidden", a.hidden)
	}
	if a.refresh.BackedOff() {
		title += fmt.Sprintf(" · every %s (slow)", a.refresh.Interval())
	}
	return title
}

func (a *Activity) selected() (sqldb.Session, bool) {
	s, ok := a.sessions[a.list.SelectedKey()]
	return s, ok
}

func (a *Activity) copyQuery() tea.Cmd {
	s, ok := a.selected()
	switch {
	case !ok:
		return nil
	case strings.TrimSpace(s.Query) == "":
		a.setNote("no query to copy", false)
		return nil
	}
	return copyCmd(s.Query)
}

// --- side panel ---

func (a *Activity) side(w, h int) (string, []string) {
	th := a.theme
	s, ok := a.selected()
	if !ok {
		return "session", nil
	}
	title := a.idWord + " " + s.ID
	if s.User != "" {
		title += " · " + decode.SingleLine(s.User)
	}
	label := func(l string) string { return th.Dim.Render(components.PadRight(l, 11)) }
	vw := max(w-11, 1)
	var lines []string
	add := func(l, v string) {
		if v == "" {
			return
		}
		for i, part := range components.Wrap(decode.SingleLine(v), vw) {
			if i == 0 {
				lines = append(lines, label(l)+part)
			} else {
				lines = append(lines, strings.Repeat(" ", 11)+part)
			}
		}
	}
	add("state", s.State)
	add("wait", s.WaitEvent)
	if s.Duration >= 0 {
		add("duration", humanDuration(s.Duration))
	}
	if s.TxAge >= 0 {
		tx := humanDuration(s.TxAge) + " ago"
		if !s.TxStart.IsZero() {
			tx = s.TxStart.Local().Format(time.DateTime) + " · " + tx
		}
		add("tx start", tx)
	}
	add("app", s.Application)
	add("client", s.Client)
	add("database", s.DB)
	if s.Connected >= 0 {
		add("connected", humanDuration(s.Connected))
	}
	if s.Background {
		add("type", s.BackendType)
	}
	if strings.TrimSpace(s.Query) != "" {
		lines = append(lines, th.Group.Render("QUERY"))
		for _, l := range decode.Lines(strings.TrimRight(s.Query, "\n")) {
			if l == "" {
				lines = append(lines, "")
				continue
			}
			lines = append(lines, components.Wrap(l, w)...)
		}
	}
	if len(lines) > h {
		more := len(lines) - h + 1
		lines = append(lines[:h-1], th.Dim.Render(fmt.Sprintf("… %d more lines · y copies the query", more)))
	}
	return title, lines
}

// --- cancel / terminate ---

// openConfirm asks before cancelling the selected session's query or
// terminating it; refused on read-only connections (SPEC §7.1). On prod
// connections (only reachable with readonly: false) the id must be typed
// (SPEC §7.2).
func (a *Activity) openConfirm(terminate bool) tea.Cmd {
	if a.readOnly {
		a.setNote(readOnlySessionNote(terminate), true)
		return nil
	}
	s, ok := a.selected()
	if !ok {
		return nil
	}
	if a.actSlot.Busy {
		a.setNote("waiting for the previous request — ctrl+c stops waiting", false)
		return nil
	}
	who := []string{}
	for _, p := range [][2]string{{"user", s.User}, {"db", s.DB}, {"client", s.Client}} {
		if p[1] != "" {
			who = append(who, p[0]+" "+p[1])
		}
	}
	o := confirm.Options{
		Title:  fmt.Sprintf("Cancel the query of %s %s?", a.idWord, s.ID),
		Verb:   "cancel the query",
		Danger: terminate || a.conn.Env == config.EnvProd,
	}
	effect := "The running statement stops with an error; the session stays connected."
	if terminate {
		o.Title = fmt.Sprintf("Terminate session %s %s?", a.idWord, s.ID)
		o.Verb = "terminate"
		effect = "The connection is closed and its open transaction rolled back."
	}
	if len(who) > 0 {
		o.Body = append(o.Body, strings.Join(who, " · "))
	}
	o.Body = append(o.Body, queryPreviewLines(s.Query, 3)...)
	o.Body = append(o.Body, "", effect)
	if a.conn.Env == config.EnvProd {
		o.Kind, o.Expect = confirm.Typed, s.ID
	}
	d := confirm.New(a.theme, o)
	a.dialog, a.target, a.terminate = &d, s, terminate
	return d.Focus()
}

// queryPreviewLines are the first n lines of a query for a dialog.
func queryPreviewLines(q string, n int) []string {
	q = strings.TrimSpace(q)
	if q == "" {
		return []string{"", "(no query running)"}
	}
	lines := decode.Lines(q)
	out := []string{""}
	for i, l := range lines {
		if i == n {
			out = append(out, fmt.Sprintf("  … %d more lines", len(lines)-n))
			break
		}
		out = append(out, "  "+l)
	}
	return out
}

func (a *Activity) dialogKey(msg tea.KeyMsg) tea.Cmd {
	res, cmd := a.dialog.Update(msg)
	switch res {
	case confirm.Confirmed:
		a.dialog = nil
		return a.withSpinner(a.act(a.target.ID, a.terminate))
	case confirm.Cancelled:
		a.dialog = nil
		a.setNote("nothing was sent", false)
		return nil
	}
	return cmd
}

func actionName(terminate bool) string {
	if terminate {
		return "terminate"
	}
	return "cancel"
}

// act sends the cancel or terminate.
func (a *Activity) act(id string, terminate bool) tea.Cmd {
	ctx, gen := a.actSlot.Start()
	a.log.Debug("sql session action", "conn", a.conn.Name, "action", actionName(terminate), "id", id)
	sess := a.sess
	return func() tea.Msg {
		msg := sessionActionMsg{gen: gen, id: id, terminate: terminate}
		msg.err = sess.Do(ctx, func(ctx context.Context, db sqldb.SQL) error {
			return db.Cancel(ctx, id, terminate)
		})
		return msg
	}
}

func (a *Activity) onAction(msg sessionActionMsg) tea.Cmd {
	if !a.actSlot.Finish(msg.gen) {
		return nil
	}
	switch {
	case errors.Is(msg.err, sqldb.ErrReadOnly):
		a.setNote(readOnlySessionNote(msg.terminate), true)
	case msg.err != nil:
		a.log.Debug("sql session action failed", "conn", a.conn.Name, "action", actionName(msg.terminate), "id", msg.id, "err", msg.err)
		what := "cancel the query of "
		if msg.terminate {
			what = "terminate session "
		}
		a.setNote("could not "+what+msg.id+": "+errText(msg.err), true)
	case msg.terminate:
		a.setNote("terminated session "+msg.id, false)
	default:
		a.setNote("cancelled the query of "+msg.id, false)
	}
	// Show the outcome: refresh now (showing the tab refreshes anyway).
	if a.active {
		return a.load()
	}
	return nil
}
