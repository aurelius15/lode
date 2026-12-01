package redisws

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/backend/redis"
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

// Activity tab keys (SPEC §6.5).
var (
	keyIdleClients = key.NewBinding(key.WithKeys("a"))
	keySlowLog     = key.NewBinding(key.WithKeys("s"))
	keyLatency     = key.NewBinding(key.WithKeys("L"))
	keyNode        = key.NewBinding(key.WithKeys("n"))
	keyKill        = key.NewBinding(key.WithKeys("x"))
)

// idleLimit is the idle time above which `a` hides clients.
const idleLimit = 60 * time.Second

// actView is what the Activity tab shows.
type actView int

const (
	viewClients actView = iota
	viewSlowLog
	viewLatency
)

func (v actView) noun() string {
	return [...]string{"clients", "slowlog", "latency events"}[v]
}

// Messages of the Activity tab's requests.
type (
	activityMsg struct {
		gen     int
		view    actView
		node    string
		nodes   []redis.Node
		clients []redis.ClientEntry
		slow    []redis.SlowEntry
		latency []redis.LatencyEvent
		took    time.Duration
		err     error
	}
	killMsg struct {
		gen int
		id  int64
		err error
	}
)

// viewState is what one view loaded.
type viewState struct {
	loaded bool
	// err is the last load's error; partial a merged read's failed
	// nodes (the rows hold the others).
	err     error
	partial error
}

// Activity is the Redis Activity tab (SPEC §6.5): CLIENT LIST, the
// slowlog (s) and LATENCY LATEST (L), refreshed every defaults.refresh,
// with a node selector (n) in cluster mode and CLIENT KILL (x).
type Activity struct {
	theme    *theme.Theme
	conn     config.Connection
	sess     *Session
	log      *slog.Logger
	now      func() time.Time
	readOnly bool
	cluster  bool

	view  actView
	node  string // "" = every node (cluster mode)
	nodes []redis.Node

	hideIdle bool // a: hide clients idle > 60 s
	hidden   int

	clients map[string]redis.ClientEntry
	slow    map[string]redis.SlowEntry
	latency map[string]redis.LatencyEvent
	lists   [3]splitlist.Model
	state   [3]viewState
	slot    session.Slot
	refresh session.Refresh

	dialog   *confirm.Model
	target   redis.ClientEntry
	killSlot session.Slot

	spin     spinner.Model
	spinning bool
	note     string
	noteErr  bool
	active   bool
}

var _ workspace.Tab = (*Activity)(nil)

// NewActivity returns the Activity tab.
func NewActivity(o Options, sess *Session) *Activity {
	sp := spinner.New(spinner.WithSpinner(spinner.MiniDot))
	sp.Style = o.Theme.Accent
	a := &Activity{
		theme:    o.Theme,
		conn:     o.Conn,
		sess:     sess,
		log:      o.Log,
		now:      o.Now,
		readOnly: o.Conn.IsReadOnly(),
		cluster:  o.Conn.IsCluster(),
		clients:  map[string]redis.ClientEntry{},
		slow:     map[string]redis.SlowEntry{},
		latency:  map[string]redis.LatencyEvent{},
		refresh:  session.NewRefresh(o.Refresh),
		spin:     sp,
	}
	a.buildLists()
	return a
}

// nodeColumn reports whether the lists have a node column: cluster mode
// with every node merged.
func (a *Activity) nodeColumn() bool { return a.cluster && a.node == "" }

// Column titles; the node column comes first when shown.
const (
	colNodeTitle = "node"
	colIdleTitle = "idle"
	colTimeTitle = "time"
)

// buildLists (re)creates the three lists for the node selection.
func (a *Activity) buildLists() {
	var node []splitlist.Column
	if a.nodeColumn() {
		node = []splitlist.Column{{Title: colNodeTitle, Max: 21, Shrink: true}}
	}
	// Narrow lists (the side panel open) hide the library first, then
	// shrink the node, and keep at least 10 cells of the name; the list
	// shows the client's host (the side panel the whole address). The
	// cluster has DB 0 only: no db column there.
	cols := append(slices.Clone(node),
		splitlist.Column{Title: "id", Right: true},
		splitlist.Column{Title: "addr", Max: 21},
		splitlist.Column{Title: "name", Max: 16, Flex: true, Min: 10},
		splitlist.Column{Title: "lib", Max: 24, Drop: 1},
	)
	if !a.cluster {
		cols = append(cols, splitlist.Column{Title: "db", Right: true})
	}
	cols = append(cols,
		splitlist.Column{Title: "age", Right: true},
		splitlist.Column{Title: colIdleTitle, Right: true},
		splitlist.Column{Title: "cmd", Max: 16},
	)
	clients := splitlist.New(a.theme, cols)
	clients.SetSort(len(cols)-2, false) // idle ascending: busiest first
	slow := splitlist.New(a.theme, append(slices.Clone(node),
		splitlist.Column{Title: colTimeTitle, Max: 14},
		splitlist.Column{Title: "duration", Right: true},
		splitlist.Column{Title: "command", Flex: true},
		splitlist.Column{Title: "client", Max: 22, Shrink: true},
	))
	slow.SetSort(len(node), true) // newest first
	lat := splitlist.New(a.theme, append(slices.Clone(node),
		splitlist.Column{Title: "event", Flex: true},
		splitlist.Column{Title: colTimeTitle, Max: 14},
		splitlist.Column{Title: "latest", Right: true},
		splitlist.Column{Title: "max", Right: true},
	))
	lat.SetSort(len(node)+1, true)
	a.lists = [3]splitlist.Model{clients, slow, lat}
	for i := range a.lists {
		a.lists[i].SetEmpty("connecting…")
	}
}

func (a *Activity) setNote(s string, isErr bool) { a.note, a.noteErr = decode.SingleLine(s), isErr }

func (a *Activity) list() *splitlist.Model { return &a.lists[a.view] }

// --- workspace.Tab ---

// Activate implements workspace.Tab: it refreshes the shown view now and
// starts the auto-refresh.
func (a *Activity) Activate() tea.Cmd {
	a.active = true
	if a.slot.Busy {
		return nil
	}
	return a.withSpinner(a.load())
}

// Deactivate implements workspace.Tab: it stops the auto-refresh and the
// running refresh (SPEC §8). A kill already sent is not interrupted.
func (a *Activity) Deactivate() {
	a.active = false
	a.refresh.Stop()
	a.slot.Interrupt()
}

// Cancel implements workspace.Tab: ctrl+c closes the dialog, stops
// waiting for a kill or stops a view's first load. A background refresh
// is not the user's operation: it keeps running, and ctrl+c quits.
func (a *Activity) Cancel() bool {
	switch {
	case a.dialog != nil:
		a.dialog = nil
		a.setNote("nothing was sent", false)
		return true
	case a.killSlot.Stop():
		a.setNote("stopped waiting — the server may have closed the client already · r refreshes", false)
		return true
	case !a.state[a.view].loaded && a.slot.Stop():
		a.list().SetEmpty("cancelled — r retries")
		a.setNote("cancelled — r retries", false)
		return true
	}
	return false
}

// Capturing implements workspace.Tab: the filter and the dialog take
// plain keys.
func (a *Activity) Capturing() bool { return a.dialog != nil || a.list().Filtering() }

// Key implements workspace.Tab.
func (a *Activity) Key(msg tea.KeyMsg) (tea.Cmd, bool) {
	a.note = ""
	if a.dialog != nil {
		return a.dialogKey(msg), true
	}
	l := a.list()
	if !l.Filtering() {
		switch {
		case a.view == viewClients && key.Matches(msg, keyKill):
			return a.openKill(), true
		case key.Matches(msg, keySlowLog):
			return a.switchView(viewSlowLog), true
		case key.Matches(msg, keyLatency):
			return a.switchView(viewLatency), true
		case a.cluster && key.Matches(msg, keyNode):
			return a.nextNode(), true
		case a.view == viewClients && key.Matches(msg, keyIdleClients):
			a.hideIdle = !a.hideIdle
			a.setRows()
			return nil, true
		case key.Matches(msg, keys.Refresh):
			if a.slot.Busy {
				return nil, true
			}
			return a.withSpinner(a.load()), true
		case key.Matches(msg, keys.Copy):
			return a.copySelected(), true
		case a.view != viewClients && key.Matches(msg, keys.Esc) && l.FilterValue() == "":
			return a.switchView(a.view), true
		}
	}
	return l.Update(msg)
}

// switchView shows v, or the clients when v is shown already, and loads
// it.
func (a *Activity) switchView(v actView) tea.Cmd {
	if a.view == v {
		v = viewClients
	}
	a.view = v
	return a.withSpinner(a.load())
}

// nextNode cycles the node selector: every node, then each node.
func (a *Activity) nextNode() tea.Cmd {
	if len(a.nodes) == 0 {
		a.setNote("the cluster's nodes are not known yet — r refreshes", false)
		return nil
	}
	i := slices.IndexFunc(a.nodes, func(n redis.Node) bool { return n.Addr == a.node })
	switch {
	case a.node == "":
		a.node = a.nodes[0].Addr
	case i < 0 || i == len(a.nodes)-1:
		a.node = ""
	default:
		a.node = a.nodes[i+1].Addr
	}
	a.buildLists()
	a.clients, a.slow, a.latency = map[string]redis.ClientEntry{}, map[string]redis.SlowEntry{}, map[string]redis.LatencyEvent{}
	a.state = [3]viewState{}
	return a.withSpinner(a.load())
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
		if !a.refresh.Due(msg) || !a.active || a.slot.Busy {
			return nil
		}
		return a.load()
	case activityMsg:
		return a.onLoad(msg)
	case killMsg:
		return a.onKill(msg)
	case tea.MouseMsg:
		if a.dialog != nil {
			return nil
		}
		cmd, _ := a.list().Update(msg)
		return cmd
	}
	if a.dialog != nil {
		_, cmd := a.dialog.Update(msg) // cursor blinks
		return cmd
	}
	cmd, _ := a.list().Update(msg)
	return cmd
}

// View implements workspace.Tab.
func (a *Activity) View(w, h int) string {
	l := a.list()
	l.SetSize(w, h)
	base := l.View(a.title(), a.side)
	if a.dialog != nil {
		return a.dialog.Over(base, w, h)
	}
	return base
}

// Status implements workspace.Tab.
func (a *Activity) Status() (string, bool) {
	st := a.state[a.view]
	switch {
	case a.killSlot.Busy:
		return fmt.Sprintf("%s killing client %d… %s", a.spin.View(), a.target.ID, a.killSlot.Elapsed().Round(100*time.Millisecond)), false
	case a.note != "":
		return a.note, a.noteErr
	case a.slot.Busy && !st.loaded:
		return fmt.Sprintf("%s loading %s… %s", a.spin.View(), a.view.noun(), a.slot.Elapsed().Round(100*time.Millisecond)), false
	case st.err != nil && errors.Is(st.err, redis.ErrUnsupported):
		return "", false // said in the list
	case st.err != nil && !st.loaded:
		return "could not load " + a.view.noun() + ": " + errText(st.err), true
	case st.err != nil:
		return "refresh failed: " + errText(st.err), true
	case st.partial != nil:
		return errText(st.partial), true
	}
	return "", false
}

// Hints implements workspace.Tab.
func (a *Activity) Hints() []components.Hint {
	switch {
	case a.dialog != nil:
		return nil
	case a.list().Filtering():
		return []components.Hint{{Key: "enter", Desc: "apply"}, {Key: "esc", Desc: "clear"}, {Key: "↑↓", Desc: "move"}}
	}
	var hs []components.Hint
	switch a.view {
	case viewClients:
		if !a.readOnly {
			hs = append(hs, components.Hint{Key: "x", Desc: "kill"})
		}
		idle := "hide idle"
		if a.hideIdle {
			idle = "show idle"
		}
		hs = append(hs, components.Hint{Key: "a", Desc: idle}, components.Hint{Key: "s", Desc: "slowlog"}, components.Hint{Key: "L", Desc: "latency"})
	case viewSlowLog:
		hs = append(hs, components.Hint{Key: "s", Desc: "clients"}, components.Hint{Key: "L", Desc: "latency"})
	case viewLatency:
		hs = append(hs, components.Hint{Key: "L", Desc: "clients"}, components.Hint{Key: "s", Desc: "slowlog"})
	}
	if a.cluster {
		hs = append(hs, components.Hint{Key: "n", Desc: "node"})
	}
	return append(hs, components.Hint{Key: "y", Desc: "copy"})
}

// Help implements workspace.Tab.
func (a *Activity) Help() []components.HelpSection {
	var ks []components.Hint
	title := "Activity · clients"
	switch a.view {
	case viewClients:
		if !a.readOnly {
			ks = append(ks, components.Hint{Key: "x", Desc: "kill the client (CLIENT KILL ID)"})
		}
		ks = append(ks,
			components.Hint{Key: "a", Desc: "hide / show clients idle > 60s"},
			components.Hint{Key: "s", Desc: "slowlog"},
			components.Hint{Key: "L", Desc: "latency events (LATENCY LATEST)"},
			components.Hint{Key: "y", Desc: "copy the client's address"},
		)
	case viewSlowLog:
		title = "Activity · slowlog"
		ks = append(ks,
			components.Hint{Key: "s / esc", Desc: "back to the clients"},
			components.Hint{Key: "L", Desc: "latency events"},
			components.Hint{Key: "y", Desc: "copy the command"},
		)
	case viewLatency:
		title = "Activity · latency"
		ks = append(ks,
			components.Hint{Key: "L / esc", Desc: "back to the clients"},
			components.Hint{Key: "s", Desc: "slowlog"},
			components.Hint{Key: "y", Desc: "copy the event name"},
		)
	}
	if a.cluster {
		ks = append(ks, components.Hint{Key: "n", Desc: "next node (all nodes, then each)"})
	}
	ks = append(ks,
		components.Hint{Key: "/", Desc: "filter (esc clears)"},
		components.Hint{Key: "< > / S", Desc: "sort column / direction"},
		components.Hint{Key: "v", Desc: "toggle side panel"},
		components.Hint{Key: "r", Desc: fmt.Sprintf("refresh now (auto every %s)", a.refresh.Interval())},
	)
	if a.view == viewClients {
		ks = append(ks, components.Hint{Key: "esc", Desc: "clear filter / back to connections"})
	}
	return []components.HelpSection{{Title: title, Keys: ks}}
}

// --- loading ---

func (a *Activity) busy() bool {
	return a.slot.Busy && !a.state[a.view].loaded || a.killSlot.Busy
}

func (a *Activity) withSpinner(cmd tea.Cmd) tea.Cmd {
	if a.spinning || !a.busy() {
		return cmd
	}
	a.spinning = true
	return tea.Batch(cmd, a.spin.Tick)
}

// load reads the shown view (and, in cluster mode, the node list); the
// next auto-refresh is scheduled when it finishes. The time measured for
// the back-off is the view's read only.
func (a *Activity) load() tea.Cmd {
	a.refresh.Stop()
	ctx, gen := a.slot.Start()
	sess, view, node, cluster := a.sess, a.view, a.node, a.cluster
	return func() tea.Msg {
		msg := activityMsg{gen: gen, view: view, node: node}
		msg.err = sess.Do(ctx, func(ctx context.Context, b redis.Redis) error {
			if cluster {
				nodes, err := b.Nodes(ctx)
				if err != nil {
					return err
				}
				msg.nodes = nodes
			}
			start := time.Now()
			var err error
			switch view {
			case viewClients:
				msg.clients, err = b.Clients(ctx, node)
			case viewSlowLog:
				msg.slow, err = b.SlowLog(ctx, node, redis.DefaultSlowLog)
			case viewLatency:
				msg.latency, err = b.Latency(ctx, node)
			}
			msg.took = time.Since(start)
			return err
		})
		return msg
	}
}

func (a *Activity) onLoad(msg activityMsg) tea.Cmd {
	if !a.slot.Finish(msg.gen) || msg.view != a.view || msg.node != a.node {
		return nil
	}
	if msg.nodes != nil {
		a.nodes = msg.nodes
	}
	st := &a.state[msg.view]
	var partial *redis.NodeErrors
	if errors.As(msg.err, &partial) {
		st.partial, msg.err = msg.err, nil
	} else {
		st.partial = nil
	}
	if msg.err != nil && !st.loaded {
		// Not connected yet, refused (NOPERM) or unsupported: no
		// auto-refresh, so a failing password source is not asked every
		// few seconds.
		a.log.Debug("redis activity load failed", "conn", a.conn.Name, "action", "load "+msg.view.noun())
		st.err = msg.err
		a.list().SetEmpty(emptyAfterError(msg.view, msg.err))
		a.list().SetRows(nil)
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
		if st.err == nil {
			a.log.Debug("redis activity refresh failed", "conn", a.conn.Name, "action", "refresh "+msg.view.noun())
		}
		st.err = msg.err
		return next
	}
	st.err = nil
	st.loaded = true
	switch msg.view {
	case viewClients:
		a.clients = make(map[string]redis.ClientEntry, len(msg.clients))
		for _, c := range msg.clients {
			a.clients[rowKey(c.Node, strconv.FormatInt(c.ID, 10))] = c
		}
	case viewSlowLog:
		a.slow = make(map[string]redis.SlowEntry, len(msg.slow))
		for _, e := range msg.slow {
			a.slow[rowKey(e.Node, strconv.FormatInt(e.ID, 10))] = e
		}
	case viewLatency:
		a.latency = make(map[string]redis.LatencyEvent, len(msg.latency))
		for _, e := range msg.latency {
			a.latency[rowKey(e.Node, e.Event)] = e
		}
	}
	a.setRows()
	return next
}

// emptyAfterError is the list's text when a view could not be read.
func emptyAfterError(v actView, err error) string {
	if errors.Is(err, redis.ErrUnsupported) || errors.Is(err, redis.ErrNoPerm) {
		return errText(err)
	}
	return "could not load " + v.noun() + " — r retries"
}

func rowKey(node, id string) string { return node + "\x00" + id }

// setRows fills the shown view's list.
func (a *Activity) setRows() {
	switch a.view {
	case viewClients:
		a.setClientRows()
	case viewSlowLog:
		a.setSlowRows()
	case viewLatency:
		a.setLatencyRows()
	}
}

// cells prepends the node cell when the lists have a node column.
func (a *Activity) cells(node string, cs ...splitlist.Cell) []splitlist.Cell {
	if !a.nodeColumn() {
		return cs
	}
	n := decode.SingleLine(node)
	return append([]splitlist.Cell{{Text: n, Sort: n}}, cs...)
}

func durSort(d time.Duration) any {
	if d < 0 {
		return nil
	}
	return int64(d)
}

func (a *Activity) setClientRows() {
	keys := slices.Collect(maps.Keys(a.clients))
	slices.SortFunc(keys, func(x, y string) int {
		cx, cy := a.clients[x], a.clients[y]
		if cx.Node != cy.Node {
			return strings.Compare(cx.Node, cy.Node)
		}
		return cmp.Compare(cx.ID, cy.ID)
	})
	rows := make([]splitlist.Row, 0, len(keys))
	a.hidden = 0
	for _, k := range keys {
		c := a.clients[k]
		if a.hideIdle && c.Idle > idleLimit {
			a.hidden++
			continue
		}
		name, lib := decode.SingleLine(c.Name), decode.SingleLine(strings.TrimSpace(c.LibName+" "+c.LibVer))
		addr, cmd := decode.SingleLine(hostOf(c.Addr)), decode.SingleLine(c.Cmd)
		cells := []splitlist.Cell{
			{Text: strconv.FormatInt(c.ID, 10), Sort: c.ID},
			{Text: addr, Sort: addr},
			{Text: orDash(name), Sort: name},
			{Text: orDash(lib), Sort: lib},
		}
		if !a.cluster {
			db := splitlist.Cell{Text: components.Unknown}
			if c.DB >= 0 {
				db = splitlist.Cell{Text: strconv.Itoa(c.DB), Sort: int64(c.DB)}
			}
			cells = append(cells, db)
		}
		cells = append(cells,
			splitlist.Cell{Text: secondsText(c.Age), Sort: durSort(c.Age)},
			splitlist.Cell{Text: secondsText(c.Idle), Sort: durSort(c.Idle)},
			splitlist.Cell{Text: cmd, Sort: cmd},
		)
		rows = append(rows, splitlist.Row{Key: k, Cells: a.cells(c.Node, cells...)})
	}
	empty := "no clients"
	if a.hidden > 0 {
		empty = "every client is idle > 60s — a shows them"
	}
	a.lists[viewClients].SetEmpty(empty)
	a.lists[viewClients].SetRows(rows)
}

func (a *Activity) setSlowRows() {
	rows := make([]splitlist.Row, 0, len(a.slow))
	for k, e := range a.slow {
		cmd := commandLine(e.Args, 256)
		client := clientText(e.ClientAddr, e.ClientName)
		rows = append(rows, splitlist.Row{Key: k, Cells: a.cells(e.Node,
			splitlist.Cell{Text: a.shortTime(e.Time), Sort: e.Time.UnixNano()},
			splitlist.Cell{Text: microText(e.Duration), Sort: int64(e.Duration)},
			splitlist.Cell{Text: cmd, Sort: cmd},
			splitlist.Cell{Text: orDash(client), Sort: client},
		)})
	}
	slices.SortFunc(rows, func(x, y splitlist.Row) int { return strings.Compare(x.Key, y.Key) })
	a.lists[viewSlowLog].SetEmpty("the slowlog is empty — it keeps commands slower than slowlog-log-slower-than (10 ms by default)")
	a.lists[viewSlowLog].SetRows(rows)
}

func (a *Activity) setLatencyRows() {
	rows := make([]splitlist.Row, 0, len(a.latency))
	for k, e := range a.latency {
		ev := decode.SingleLine(e.Event)
		rows = append(rows, splitlist.Row{Key: k, Cells: a.cells(e.Node,
			splitlist.Cell{Text: ev, Sort: ev},
			splitlist.Cell{Text: a.shortTime(e.Time), Sort: e.Time.UnixNano()},
			splitlist.Cell{Text: msText(e.Latest), Sort: int64(e.Latest)},
			splitlist.Cell{Text: msText(e.Max), Sort: int64(e.Max)},
		)})
	}
	slices.SortFunc(rows, func(x, y splitlist.Row) int { return strings.Compare(x.Key, y.Key) })
	a.lists[viewLatency].SetEmpty("no latency events — the latency monitor records them only when latency-monitor-threshold is set")
	a.lists[viewLatency].SetRows(rows)
}

// hostOf drops the port of "host:port" (the side panel shows it).
func hostOf(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		return addr
	}
	return host
}

func orDash(s string) string {
	if s == "" {
		return components.Unknown
	}
	return s
}

// clientText is "addr (name)" of a slowlog entry.
func clientText(addr, name string) string {
	s := decode.SingleLine(addr)
	if name != "" {
		s += " (" + decode.SingleLine(name) + ")"
	}
	return s
}

// commandLine renders a command on one line, quoting arguments that need
// it like redis-cli; max > 0 cuts it to that many runes.
func commandLine(args []string, max int) string {
	parts := make([]string, len(args))
	for i, s := range args {
		if s == "" || strings.ContainsAny(s, " \"'\\") || decode.SingleLine(s) != s {
			s = quote(s)
		}
		parts[i] = s
	}
	out := strings.Join(parts, " ")
	if r := []rune(out); max > 0 && len(r) > max {
		out = string(r[:max]) + "…"
	}
	return decode.SingleLine(out)
}

// secondsText formats whole seconds: 0s, 42s, 4m12s, 2h05m, 3d4h; negative
// is unknown.
func secondsText(d time.Duration) string {
	switch {
	case d < 0:
		return components.Unknown
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d/time.Second))
	case d < time.Hour:
		return fmt.Sprintf("%dm%02ds", int(d/time.Minute), int(d%time.Minute/time.Second))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d/time.Hour), int(d%time.Hour/time.Minute))
	}
	return fmt.Sprintf("%dd%dh", int(d/(24*time.Hour)), int(d%(24*time.Hour)/time.Hour))
}

// microText formats a slowlog duration: 850µs, 15.2ms, 1.03s.
func microText(d time.Duration) string {
	switch {
	case d < time.Millisecond:
		return fmt.Sprintf("%dµs", d.Microseconds())
	case d < time.Second:
		return trimZero(strconv.FormatFloat(float64(d)/float64(time.Millisecond), 'f', 1, 64)) + "ms"
	}
	return trimZero(strconv.FormatFloat(d.Seconds(), 'f', 2, 64)) + "s"
}

// msText formats a latency in milliseconds: 250ms, 1,020ms.
func msText(d time.Duration) string { return commas(d.Milliseconds()) + "ms" }

func trimZero(s string) string {
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	return s
}

// shortTime is a time for a list: 18:24:51 today, Nov 29 18:24 before.
func (a *Activity) shortTime(t time.Time) string {
	if t.IsZero() {
		return components.Unknown
	}
	t = t.Local()
	now := a.now().Local()
	if y, m, d := t.Date(); y == now.Year() && m == now.Month() && d == now.Day() {
		return t.Format(time.TimeOnly)
	}
	return t.Format("Jan 02 15:04")
}

func (a *Activity) title() string {
	t := a.view.noun()
	if a.view == viewLatency {
		t = "latency"
	}
	if a.cluster {
		if a.node == "" {
			t += " · all nodes"
		} else {
			t += " · " + decode.SingleLine(a.node)
			if i := slices.IndexFunc(a.nodes, func(n redis.Node) bool { return n.Addr == a.node }); i >= 0 && a.nodes[i].Role != "" {
				t += " (" + a.nodes[i].Role + ")"
			}
		}
	}
	if !a.state[a.view].loaded {
		return t
	}
	l := a.list()
	n := l.Total()
	if l.Len() != n {
		t += fmt.Sprintf(" · %d of %d", l.Len(), n)
	} else {
		t += fmt.Sprintf(" · %d", n)
	}
	if a.view == viewClients && a.hideIdle {
		t += fmt.Sprintf(" · %d idle hidden", a.hidden)
	}
	if a.refresh.BackedOff() {
		t += fmt.Sprintf(" · every %s (slow)", a.refresh.Interval())
	}
	return t
}

func (a *Activity) copySelected() tea.Cmd {
	k := a.list().SelectedKey()
	switch a.view {
	case viewClients:
		if c, ok := a.clients[k]; ok && c.Addr != "" {
			return copyCmd(c.Addr)
		}
	case viewSlowLog:
		if e, ok := a.slow[k]; ok {
			return copyCmd(commandLine(e.Args, 0))
		}
	case viewLatency:
		if e, ok := a.latency[k]; ok {
			return copyCmd(e.Event)
		}
	}
	return nil
}

// --- side panel ---

// sideLabel is the label width of the side panels.
const sideLabel = 12

func (a *Activity) side(w, h int) (string, []string) {
	th := a.theme
	var lines []string
	add := func(l, v string) {
		vw := max(w-sideLabel, 1)
		for i, part := range components.Wrap(decode.SingleLine(v), vw) {
			if i == 0 {
				lines = append(lines, th.Dim.Render(components.PadRight(components.Fit(decode.SingleLine(l), sideLabel-1), sideLabel))+part)
			} else {
				lines = append(lines, strings.Repeat(" ", sideLabel)+part)
			}
		}
	}
	k := a.list().SelectedKey()
	title := a.view.noun()
	switch a.view {
	case viewClients:
		c, ok := a.clients[k]
		if !ok {
			return "client", nil
		}
		title = "client " + strconv.FormatInt(c.ID, 10)
		if c.Name != "" {
			title += " · " + decode.SingleLine(c.Name)
		}
		if a.cluster {
			add("node", c.Node)
		}
		for _, f := range c.Fields {
			add(f.Name, f.Value)
		}
	case viewSlowLog:
		e, ok := a.slow[k]
		if !ok {
			return "slowlog", nil
		}
		title = fmt.Sprintf("slowlog %d · %s", e.ID, microText(e.Duration))
		add("time", e.Time.Local().Format(time.DateTime))
		add("duration", microText(e.Duration))
		add("client", e.ClientAddr)
		add("name", e.ClientName)
		if a.cluster {
			add("node", e.Node)
		}
		// One argument per line; a multi-line argument's further lines
		// are indented.
		lines = append(lines, th.Group.Render("COMMAND"))
		for _, arg := range e.Args {
			for i, l := range decode.Lines(arg) {
				pad := ""
				if i > 0 {
					pad = "  "
				}
				if l == "" {
					lines = append(lines, "")
					continue
				}
				for _, part := range components.Wrap(l, max(w-len(pad), 1)) {
					lines = append(lines, pad+part)
				}
			}
		}
	case viewLatency:
		e, ok := a.latency[k]
		if !ok {
			return "latency", nil
		}
		title = decode.SingleLine(e.Event)
		add("latest", msText(e.Latest))
		add("max", msText(e.Max))
		add("time", e.Time.Local().Format(time.DateTime))
		if a.cluster {
			add("node", e.Node)
		}
		lines = append(lines, "")
		for _, l := range components.Wrap("LATENCY HISTORY "+decode.SingleLine(e.Event)+" in the Console shows its samples.", w) {
			lines = append(lines, th.Dim.Render(l))
		}
	}
	if len(lines) > h {
		more := len(lines) - h + 1
		lines = append(lines[:h-1], th.Dim.Render(fmt.Sprintf("… %d more lines", more)))
	}
	return title, lines
}

// --- kill ---

// openKill asks before killing the selected client; refused on read-only
// connections (SPEC §7.1). On prod connections (only reachable with
// readonly: false) the client id must be typed (SPEC §7.2).
func (a *Activity) openKill() tea.Cmd {
	if a.readOnly {
		a.setNote(readOnlyNote("killing clients"), true)
		return nil
	}
	c, ok := a.clients[a.list().SelectedKey()]
	if !ok {
		return nil
	}
	if a.killSlot.Busy {
		a.setNote("waiting for the previous kill — ctrl+c stops waiting", false)
		return nil
	}
	id := strconv.FormatInt(c.ID, 10)
	who := []string{"addr " + c.Addr}
	if c.Name != "" {
		who = append(who, "name "+c.Name)
	}
	if c.User != "" {
		who = append(who, "user "+c.User)
	}
	o := confirm.Options{
		Title:  "Kill client " + id + "?",
		Verb:   "kill",
		Danger: true,
		Body:   []string{strings.Join(who, " · ")},
	}
	if a.cluster {
		o.Body = append(o.Body, "node "+c.Node)
	}
	o.Body = append(o.Body, "last command "+orDash(c.Cmd)+" · idle "+secondsText(c.Idle),
		"", "The connection is closed (CLIENT KILL ID); the client may reconnect.")
	if a.conn.Env == config.EnvProd {
		o.Kind, o.Expect = confirm.Typed, id
	}
	d := confirm.New(a.theme, o)
	a.dialog, a.target = &d, c
	return d.Focus()
}

func (a *Activity) dialogKey(msg tea.KeyMsg) tea.Cmd {
	res, cmd := a.dialog.Update(msg)
	switch res {
	case confirm.Confirmed:
		a.dialog = nil
		return a.withSpinner(a.kill(a.target))
	case confirm.Cancelled:
		a.dialog = nil
		a.setNote("nothing was sent", false)
		return nil
	}
	return cmd
}

// kill sends CLIENT KILL ID to the client's node.
func (a *Activity) kill(c redis.ClientEntry) tea.Cmd {
	ctx, gen := a.killSlot.Start()
	a.log.Debug("redis kill client", "conn", a.conn.Name, "action", "kill")
	sess := a.sess
	return func() tea.Msg {
		msg := killMsg{gen: gen, id: c.ID}
		msg.err = sess.Do(ctx, func(ctx context.Context, b redis.Redis) error {
			return b.KillClient(ctx, c.Node, c.ID)
		})
		return msg
	}
}

func (a *Activity) onKill(msg killMsg) tea.Cmd {
	if !a.killSlot.Finish(msg.gen) {
		return nil
	}
	switch {
	case errors.Is(msg.err, redis.ErrReadOnly):
		a.setNote(readOnlyNote("killing clients"), true)
	case msg.err != nil:
		a.log.Debug("redis kill client failed", "conn", a.conn.Name, "action", "kill")
		a.setNote(fmt.Sprintf("could not kill client %d: %s", msg.id, errText(msg.err)), true)
	default:
		a.setNote(fmt.Sprintf("killed client %d", msg.id), false)
	}
	// Show the outcome: refresh now (showing the tab refreshes anyway).
	if a.active && a.view == viewClients {
		return a.load()
	}
	return nil
}
