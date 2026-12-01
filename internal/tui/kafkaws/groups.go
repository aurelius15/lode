package kafkaws

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/backend/kafka"
	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/components/splitlist"
	"github.com/aurelius15/lode/internal/tui/keys"
	"github.com/aurelius15/lode/internal/tui/session"
	"github.com/aurelius15/lode/internal/tui/theme"
	"github.com/aurelius15/lode/internal/tui/workspace"
)

// Groups tab keys (SPEC §6.6).
var (
	keyIdle  = key.NewBinding(key.WithKeys("a"))
	keyReset = key.NewBinding(key.WithKeys("o"))
)

// readOnlyResetNote explains why offset resets are refused (SPEC §7.1).
const readOnlyResetNote = "read-only connection: offset reset is disabled (set readonly: false to allow it)"

// Messages of the Groups tab's requests.
type (
	groupsMsg struct {
		gen    int
		groups []kafka.GroupSummary
		// The detail of the shown group, loaded with the list.
		id     string
		det    *kafka.GroupDetail
		detErr error
		took   time.Duration
		err    error
	}
	groupDetailMsg struct {
		gen int
		id  string
		det *kafka.GroupDetail
		err error
	}
	groupDetailTick struct{ seq int }
)

type groupDetail struct {
	det *kafka.GroupDetail // the last one loaded (kept when a reload fails)
	err error
}

// Groups is the Kafka Groups tab (SPEC §6.6): consumer groups with their
// lag, refreshed every defaults.refresh, a details view and the offset
// reset wizard.
type Groups struct {
	theme    *theme.Theme
	sess     *Session
	opts     Options
	readOnly bool

	showIdle bool
	loaded   bool
	groups   map[string]kafka.GroupSummary
	prevLag  map[string]int64
	trend    map[string]string
	hidden   int
	// notDescribed counts the groups beyond the backend's lag limit
	// (listed only: no members, topics or lag).
	notDescribed int
	list         splitlist.Model
	listSlot     session.Slot
	refresh      session.Refresh
	refreshErr   error

	details  map[string]groupDetail
	descSlot session.Slot
	descSeq  int
	descID   string

	view *groupView   // details view (enter); nil on the list
	wiz  *resetWizard // offset reset wizard (o); nil when closed

	spin     spinner.Model
	spinning bool
	note     string
	noteErr  bool
	active   bool
}

var _ workspace.Tab = (*Groups)(nil)

// Columns of the groups list.
const (
	colGroup = iota
	colState
	colMembers
	colTopics
	colLag
)

// NewGroups returns the Groups tab.
func NewGroups(o Options, sess *Session) *Groups {
	t := o.Theme
	list := splitlist.New(t, []splitlist.Column{
		{Title: "group", Flex: true},
		{Title: "state", Max: 20},
		{Title: "members", Right: true},
		{Title: "topics", Right: true},
		{Title: "lag", Right: true},
	})
	list.SetSort(colLag, true)
	list.SetEmpty("connecting…")
	sp := spinner.New(spinner.WithSpinner(spinner.MiniDot))
	sp.Style = t.Accent
	return &Groups{
		theme:    t,
		sess:     sess,
		opts:     o,
		readOnly: o.Conn.IsReadOnly(),
		groups:   map[string]kafka.GroupSummary{},
		prevLag:  map[string]int64{},
		trend:    map[string]string{},
		details:  map[string]groupDetail{},
		list:     list,
		refresh:  session.NewRefresh(o.Refresh),
		spin:     sp,
	}
}

func (g *Groups) setNote(s string, isErr bool) { g.note, g.noteErr = s, isErr }

// --- workspace.Tab ---

// Activate implements workspace.Tab: it refreshes now and starts the
// auto-refresh.
func (g *Groups) Activate() tea.Cmd {
	g.active = true
	var cmds []tea.Cmd
	if !g.listSlot.Busy {
		cmds = append(cmds, g.load())
	}
	if g.wiz != nil {
		cmds = append(cmds, g.wiz.resume())
	}
	return g.withSpinner(tea.Batch(cmds...))
}

// Deactivate implements workspace.Tab: it stops the auto-refresh and the
// loads (SPEC §8). A reset being applied is not cancelled.
func (g *Groups) Deactivate() {
	g.active = false
	g.refresh.Stop()
	g.listSlot.Interrupt()
	g.descSlot.Interrupt()
	if g.wiz != nil {
		g.wiz.interrupt()
	}
}

// Cancel implements workspace.Tab: ctrl+c cancels the wizard's request,
// the first load or a detail load. A background auto-refresh is not the
// user's operation: it keeps running, and ctrl+c quits.
func (g *Groups) Cancel() bool {
	if g.wiz != nil && g.wiz.cancel() {
		return true
	}
	cancelled := false
	if !g.loaded && g.listSlot.Stop() {
		cancelled = true
		g.list.SetEmpty("cancelled — r retries")
	}
	if g.descSlot.Stop() {
		cancelled = true
	}
	if cancelled {
		g.setNote("cancelled — r refreshes", false)
	}
	return cancelled
}

// Capturing implements workspace.Tab.
func (g *Groups) Capturing() bool {
	if g.wiz != nil {
		return g.wiz.capturing()
	}
	if g.view != nil {
		return g.view.list.Filtering()
	}
	return g.list.Filtering()
}

// Key implements workspace.Tab.
func (g *Groups) Key(msg tea.KeyMsg) (tea.Cmd, bool) {
	g.note = ""
	if g.wiz != nil {
		cmd, closed := g.wiz.key(msg)
		if closed {
			g.wiz = nil
		}
		return g.withSpinner(cmd), true
	}
	list := &g.list
	if g.view != nil {
		list = &g.view.list
	}
	if !list.Filtering() {
		switch {
		case key.Matches(msg, keyReset):
			return g.withSpinner(g.openWizard()), true
		case key.Matches(msg, keys.Refresh):
			if g.listSlot.Busy {
				return nil, true
			}
			return g.withSpinner(g.load()), true
		case key.Matches(msg, keys.Copy):
			if id := g.current(); id != "" {
				return copyCmd(id), true
			}
			return nil, true
		case g.view != nil && key.Matches(msg, keys.Esc):
			g.view = nil
			return g.scheduleDetail(), true
		case g.view == nil && key.Matches(msg, keys.Enter):
			if id := g.list.SelectedKey(); id != "" {
				g.openView(id)
				return g.loadDetail(), true
			}
			return nil, true
		case g.view == nil && key.Matches(msg, keyIdle):
			g.showIdle = !g.showIdle
			g.setRows()
			return g.selectionMoved(""), true
		}
	}
	if g.view != nil {
		cmd, ok := g.view.list.Update(msg)
		return cmd, ok
	}
	prev := g.list.SelectedKey()
	cmd, ok := g.list.Update(msg)
	return tea.Batch(cmd, g.selectionMoved(prev)), ok
}

// Update implements workspace.Tab.
func (g *Groups) Update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case spinner.TickMsg:
		if !g.busy() {
			g.spinning = false
			return nil
		}
		var cmd tea.Cmd
		g.spin, cmd = g.spin.Update(msg)
		return cmd
	case session.RefreshTick:
		if !g.refresh.Due(msg) || !g.active || g.listSlot.Busy {
			return nil
		}
		return g.load()
	case groupsMsg:
		return g.onGroups(msg)
	case groupDetailTick:
		if msg.seq != g.descSeq {
			return nil
		}
		return g.loadDetail()
	case groupDetailMsg:
		if !g.descSlot.Finish(msg.gen) {
			return nil
		}
		g.setDetail(msg.id, msg.det, msg.err)
		return nil
	case planMsg, appliedMsg:
		if g.wiz == nil {
			return nil
		}
		if g.wiz.result(msg) {
			// Offsets changed: refresh now (when shown; showing the tab
			// refreshes anyway).
			if g.active && !g.listSlot.Busy {
				return g.load()
			}
		}
		return nil
	case tea.MouseMsg:
		switch {
		case g.wiz != nil:
			return nil
		case g.view != nil:
			cmd, _ := g.view.list.Update(msg)
			return cmd
		}
		prev := g.list.SelectedKey()
		cmd, _ := g.list.Update(msg)
		return tea.Batch(cmd, g.selectionMoved(prev))
	}
	if g.wiz != nil {
		return g.wiz.update(msg) // cursor blinks
	}
	if g.view != nil {
		cmd, _ := g.view.list.Update(msg)
		return cmd
	}
	cmd, _ := g.list.Update(msg)
	return cmd
}

// View implements workspace.Tab.
func (g *Groups) View(w, h int) string {
	var base string
	if g.view != nil {
		g.view.list.SetSize(w, h)
		base = g.view.list.View(g.viewTitle(), g.partitionSide)
	} else {
		g.list.SetSize(w, h)
		base = g.list.View(g.listTitle(), g.side)
	}
	if g.wiz != nil {
		return g.wiz.view(base, w, h)
	}
	return base
}

// Status implements workspace.Tab.
func (g *Groups) Status() (string, bool) {
	if g.wiz != nil {
		if s, isErr := g.wiz.status(g.spin.View()); s != "" {
			return s, isErr
		}
	}
	switch {
	case g.note != "":
		return g.note, g.noteErr
	case g.listSlot.Busy && !g.loaded:
		return fmt.Sprintf("%s connecting… %s", g.spin.View(), g.listSlot.Elapsed().Round(100*time.Millisecond)), false
	case g.refreshErr != nil:
		return "refresh failed: " + errText(g.refreshErr), true
	case g.view != nil && g.details[g.view.id].err != nil:
		return errText(g.details[g.view.id].err), true
	}
	return "", false
}

// Hints implements workspace.Tab.
func (g *Groups) Hints() []components.Hint {
	if g.wiz != nil {
		return g.wiz.hints()
	}
	list := &g.list
	if g.view != nil {
		list = &g.view.list
	}
	if list.Filtering() {
		return []components.Hint{{Key: "enter", Desc: "apply"}, {Key: "esc", Desc: "clear"}, {Key: "↑↓", Desc: "move"}}
	}
	var hs []components.Hint
	if g.view == nil {
		hs = append(hs, components.Hint{Key: "enter", Desc: "details"})
	}
	if !g.readOnly {
		hs = append(hs, components.Hint{Key: "o", Desc: "reset offsets"})
	}
	if g.view != nil {
		return append(hs, components.Hint{Key: "esc", Desc: "back"}, components.Hint{Key: "y", Desc: "copy name"})
	}
	idle := "show idle"
	if g.showIdle {
		idle = "hide idle"
	}
	return append(hs, components.Hint{Key: "a", Desc: idle}, components.Hint{Key: "y", Desc: "copy name"})
}

// Help implements workspace.Tab.
func (g *Groups) Help() []components.HelpSection {
	if g.wiz != nil {
		return []components.HelpSection{resetHelp()}
	}
	var ks []components.Hint
	title := "Groups"
	if g.view == nil {
		ks = append(ks, components.Hint{Key: "enter", Desc: "group details (per partition)"})
	} else {
		title = "Group"
	}
	if !g.readOnly {
		ks = append(ks, components.Hint{Key: "o", Desc: "reset offsets (Empty groups)"})
	}
	if g.view == nil {
		ks = append(ks, components.Hint{Key: "a", Desc: "show / hide idle groups"})
	}
	ks = append(ks,
		components.Hint{Key: "/", Desc: "filter (esc clears)"},
		components.Hint{Key: "< > / S", Desc: "sort column / direction"},
		components.Hint{Key: "v", Desc: "toggle side panel"},
		components.Hint{Key: "y", Desc: "copy group name"},
		components.Hint{Key: "r", Desc: fmt.Sprintf("refresh now (auto every %s)", g.refresh.Interval())},
	)
	if g.view != nil {
		ks = append(ks, components.Hint{Key: "esc", Desc: "back to the groups"})
	}
	return []components.HelpSection{{Title: title, Keys: ks}}
}

// --- loading ---

func (g *Groups) busy() bool {
	return g.listSlot.Busy && !g.loaded || g.wiz != nil && g.wiz.slot.Busy
}

func (g *Groups) withSpinner(cmd tea.Cmd) tea.Cmd {
	if g.spinning || !g.busy() {
		return cmd
	}
	g.spinning = true
	return tea.Batch(cmd, g.spin.Tick)
}

// current is the group shown: the details view's or the highlighted one.
func (g *Groups) current() string {
	if g.view != nil {
		return g.view.id
	}
	return g.list.SelectedKey()
}

// load refreshes the list and the shown group's detail in one request
// slot; the next auto-refresh is scheduled when it finishes. The back-off
// times the list alone: the detail's cost depends on the group shown, not
// on how often the list can be refreshed.
func (g *Groups) load() tea.Cmd {
	g.refresh.Stop()
	ctx, gen := g.listSlot.Start()
	sess, id := g.sess, g.current()
	return func() tea.Msg {
		msg := groupsMsg{gen: gen}
		msg.err = sess.Do(ctx, func(ctx context.Context, b kafka.Kafka) error {
			start := time.Now()
			var err error
			msg.groups, err = b.Groups(ctx)
			msg.took = time.Since(start)
			return err
		})
		if msg.err == nil && id != "" {
			msg.id = id
			msg.detErr = sess.Do(ctx, func(ctx context.Context, b kafka.Kafka) error {
				var err error
				msg.det, err = b.GroupDetail(ctx, id)
				return err
			})
		}
		return msg
	}
}

func (g *Groups) onGroups(msg groupsMsg) tea.Cmd {
	if !g.listSlot.Finish(msg.gen) {
		return nil
	}
	var next tea.Cmd
	if g.active {
		wasBackedOff := g.refresh.BackedOff()
		next = g.refresh.Done(msg.took)
		if g.refresh.BackedOff() && !wasBackedOff {
			g.setNote(fmt.Sprintf("refresh took %s: refreshing every %s", msg.took.Round(100*time.Millisecond), g.refresh.Interval()), false)
		}
	}
	if msg.err != nil {
		g.refreshErr = msg.err
		if !g.loaded {
			g.list.SetEmpty("could not load groups — r retries")
		}
		return next
	}
	g.refreshErr = nil
	first := !g.loaded
	g.loaded = true
	g.groups = make(map[string]kafka.GroupSummary, len(msg.groups))
	trend := make(map[string]string, len(msg.groups))
	for _, s := range msg.groups {
		g.groups[s.ID] = s
		if prev, ok := g.prevLag[s.ID]; ok && prev >= 0 && s.Lag >= 0 {
			switch {
			case s.Lag > prev:
				trend[s.ID] = "↑"
			case s.Lag < prev:
				trend[s.ID] = "↓"
			default:
				trend[s.ID] = "="
			}
		}
	}
	g.trend = trend
	g.prevLag = make(map[string]int64, len(msg.groups))
	for _, s := range msg.groups {
		g.prevLag[s.ID] = s.Lag
	}
	// Details of other groups are from an older refresh: reload them when
	// shown.
	for id := range g.details {
		if id != msg.id {
			delete(g.details, id)
		}
	}
	if msg.id != "" {
		g.setDetail(msg.id, msg.det, msg.detErr)
	}
	g.list.SetEmpty("no consumer groups")
	g.setRows()
	if g.view != nil {
		g.view.show(g.details[g.view.id])
	}
	if first || g.list.SelectedKey() != msg.id && g.view == nil {
		return tea.Batch(next, g.scheduleDetail())
	}
	return next
}

// setDetail stores a loaded detail; a failed reload keeps the last one.
func (g *Groups) setDetail(id string, det *kafka.GroupDetail, err error) {
	d := groupDetail{det: det, err: err}
	if err != nil {
		d.det = g.details[id].det
	}
	g.details[id] = d
	if g.view != nil && g.view.id == id {
		g.view.show(d)
	}
}

// idle reports whether a group is hidden by default (`a` shows it): Dead,
// or Empty without lag. Empty groups with lag stay visible: they are
// stopped consumers falling behind (SPEC §6.6).
//
// An Empty group beyond the lag limit (NotDescribed) is not idle: its lag
// was never read, and it may be a stopped consumer far behind.
func idle(s kafka.GroupSummary) bool {
	if s.Err != nil {
		return false
	}
	return s.State == kafka.StateDead || s.State == kafka.StateEmpty && s.Lag <= 0 && !s.NotDescribed
}

func (g *Groups) setRows() {
	rows := make([]splitlist.Row, 0, len(g.groups))
	g.hidden, g.notDescribed = 0, 0
	for _, id := range slices.Sorted(maps.Keys(g.groups)) {
		s := g.groups[id]
		if s.NotDescribed {
			g.notDescribed++
		}
		dim := idle(s)
		if dim && !g.showIdle {
			g.hidden++
			continue
		}
		state := splitlist.Cell{Text: s.State, Sort: s.State, Dim: dim}
		switch {
		case s.Err != nil:
			state = splitlist.Cell{Text: "error", Sort: "error"}
		case s.State == "":
			state = splitlist.Cell{Text: components.Unknown, Dim: true}
		}
		members := intCell(int64(s.Members), s.Err == nil && s.Members >= 0 || s.Members > 0)
		topics := intCell(int64(len(s.Topics)), !s.NotDescribed)
		rows = append(rows, splitlist.Row{Key: id, Cells: []splitlist.Cell{
			{Text: id, Sort: id, Dim: dim},
			state,
			members,
			topics,
			lagCell(s.Lag, g.trend[id]),
		}})
	}
	g.list.SetRows(rows)
}

// lagCell is the lag column: "182,331 ↑", trend blank on the first
// refresh; unknown lag is "–".
func lagCell(lag int64, trend string) splitlist.Cell {
	if trend == "" {
		trend = " "
	}
	if lag < 0 {
		return splitlist.Cell{Text: components.Unknown + " " + trend, Dim: true}
	}
	return splitlist.Cell{Text: commas64(lag) + " " + trend, Sort: lag}
}

// commas64 formats n with thousands separators; negative is unknown.
func commas64(n int64) string {
	if n < 0 {
		return components.Unknown
	}
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// sigCount formats a count in three significant digits: 9,999, 60.1K,
// 1.02M, 368K; negative is unknown.
func sigCount(n int64) string {
	if n < 10_000 {
		return commas64(n)
	}
	v, units := float64(n), []string{"K", "M", "B", "T"}
	for i, u := range units {
		v /= 1000
		if v >= 999.5 && i < len(units)-1 {
			continue
		}
		switch {
		case v < 9.995:
			return strconv.FormatFloat(v, 'f', 2, 64) + u
		case v < 99.95:
			return strconv.FormatFloat(v, 'f', 1, 64) + u
		default:
			return strconv.FormatFloat(v, 'f', 0, 64) + u
		}
	}
	return commas64(n)
}

func (g *Groups) listTitle() string {
	if !g.loaded {
		return "consumer groups"
	}
	n := g.list.Total()
	title := fmt.Sprintf("consumer groups · %d", n)
	if g.list.Len() != n {
		title = fmt.Sprintf("consumer groups · %d of %d", g.list.Len(), n)
	}
	switch {
	case g.showIdle:
		title += " · idle shown"
	case g.hidden > 0:
		title += fmt.Sprintf(" · %d idle hidden", g.hidden)
	}
	if g.notDescribed > 0 {
		// Large clusters: only the backend's lag limit is described.
		all := len(g.groups)
		title += fmt.Sprintf(" · lag of %s of %s", commas64(int64(all-g.notDescribed)), commas64(int64(all)))
	}
	if g.refresh.BackedOff() {
		title += fmt.Sprintf(" · every %s (slow)", g.refresh.Interval())
	}
	return title
}

func (g *Groups) selected() (kafka.GroupSummary, bool) {
	s, ok := g.groups[g.list.SelectedKey()]
	return s, ok
}

func (g *Groups) selectionMoved(prev string) tea.Cmd {
	if g.list.SelectedKey() == prev {
		return nil
	}
	return g.scheduleDetail()
}

func (g *Groups) scheduleDetail() tea.Cmd {
	g.descSeq++
	seq := g.descSeq
	return tea.Tick(DetailDelay, func(time.Time) tea.Msg { return groupDetailTick{seq: seq} })
}

// loadDetail loads the shown group's detail (the highlighted row's, or
// the details view's) unless it is cached.
func (g *Groups) loadDetail() tea.Cmd {
	id := g.current()
	if id == "" || !g.active {
		return nil
	}
	if d, ok := g.details[id]; ok && d.err == nil {
		return nil
	}
	ctx, gen := g.descSlot.Start()
	g.descID = id
	sess := g.sess
	return func() tea.Msg {
		msg := groupDetailMsg{gen: gen, id: id}
		msg.err = sess.Do(ctx, func(ctx context.Context, b kafka.Kafka) error {
			var err error
			msg.det, err = b.GroupDetail(ctx, id)
			return err
		})
		return msg
	}
}

// --- side panel ---

func (g *Groups) side(w, h int) (string, []string) {
	th := g.theme
	s, ok := g.selected()
	if !ok {
		return "group", nil
	}
	title := decode.SingleLine(s.ID)
	d, ok := g.details[s.ID]
	var lines []string
	if ok && d.err != nil {
		for _, l := range components.Wrap(errText(d.err), w) {
			lines = append(lines, th.Error.Render(l))
		}
	}
	switch {
	case !ok:
		return title, []string{th.Dim.Render("loading…")}
	case d.det == nil:
		return title, lines
	}
	lines = append(lines, groupLines(th, d.det, w)...)
	if len(lines) > h {
		more := len(lines) - h + 1
		lines = append(lines[:h-1], th.Dim.Render(fmt.Sprintf("… %d more lines · enter shows all", more)))
	}
	return title, lines
}

// stateLine is "state Stable · 3 members · range".
func stateLine(d *kafka.GroupDetail) string {
	s := fmt.Sprintf("state %s · %d member", decode.SingleLine(d.State), d.Members)
	if d.Members != 1 {
		s += "s"
	}
	if d.Protocol != "" {
		s += " · " + decode.SingleLine(d.Protocol)
	}
	return s
}

// lagLine is "lag 367,500 · 1 topic · 6 partitions".
func lagLine(d *kafka.GroupDetail) string {
	plural := func(n int, word string) string {
		if n == 1 {
			return "1 " + word
		}
		return fmt.Sprintf("%d %ss", n, word)
	}
	return fmt.Sprintf("lag %s · %s · %s", commas64(d.Lag), plural(len(d.Topics), "topic"), plural(len(d.Partitions), "partition"))
}

// groupLines renders a group for the side panel: state, lag, the
// per-partition table (committed, end, lag, assigned client) and members.
func groupLines(th *theme.Theme, d *kafka.GroupDetail, w int) []string {
	lines := []string{stateLine(d), lagLine(d)}
	if d.Err != nil {
		lines = append(lines, th.Error.Render(components.Fit(errText(d.Err), w)))
	}
	if len(d.Partitions) > 0 {
		assigned := slices.ContainsFunc(d.Partitions, func(p kafka.GroupPartition) bool { return p.ClientID != "" })
		header := []string{"topic", "p", "committed", "end", "lag"}
		if assigned {
			header = append(header, "client")
		}
		rows := [][]string{header}
		for _, p := range d.Partitions {
			r := []string{decode.SingleLine(p.Topic), strconv.Itoa(int(p.Partition)), sigCount(p.Committed), sigCount(p.End), sigCount(p.Lag)}
			if assigned {
				c := decode.SingleLine(p.ClientID)
				if c == "" {
					c = components.Unknown
				}
				r = append(r, c)
			}
			rows = append(rows, r)
		}
		lines = append(lines, table(th, rows, w, map[int]bool{1: true, 2: true, 3: true, 4: true}, func(i int) bool {
			return i > 0 && d.Partitions[i-1].Err != nil
		})...)
	}
	if len(d.MemberList) > 0 {
		lines = append(lines, th.Group.Render("MEMBERS"))
		for _, m := range d.MemberList {
			var as []string
			for _, t := range slices.Sorted(maps.Keys(m.Assigned)) {
				as = append(as, decode.SingleLine(t)+" "+joinInts(m.Assigned[t]))
			}
			line := decode.SingleLine(m.ClientID) + "  " + decode.SingleLine(m.Host)
			if len(as) > 0 {
				line += th.Dim.Render("  " + strings.Join(as, "; "))
			}
			lines = append(lines, components.Fit(line, w))
		}
	}
	return lines
}

// table lays rows out in columns (the first row is the header), dropping
// trailing columns that do not fit and then shrinking the first one.
// right marks right-aligned columns; bad rows are drawn as errors.
func table(th *theme.Theme, rows [][]string, w int, right map[int]bool, bad func(int) bool) []string {
	if len(rows) == 0 {
		return nil
	}
	cols := len(rows[0])
	widths := make([]int, cols)
	for _, r := range rows {
		for i, c := range r {
			widths[i] = max(widths[i], len([]rune(c)))
		}
	}
	total := func(n int) int {
		t := 0
		for i := range n {
			t += widths[i]
		}
		return t + 2*(n-1)
	}
	// Drop trailing columns rather than cut the first one below 16 cells.
	keep := min(widths[0], 16)
	for cols > 2 && total(cols)-widths[0]+keep > w {
		cols--
	}
	if over := total(cols) - w; over > 0 {
		widths[0] = max(widths[0]-over, 1)
	}
	out := make([]string, 0, len(rows))
	for i, r := range rows {
		var b strings.Builder
		for j := range cols {
			if j > 0 {
				b.WriteString("  ")
			}
			c := r[j]
			if j == 0 {
				c = components.Fit(c, widths[0])
			}
			b.WriteString(components.Align(c, widths[j], right[j]))
		}
		line := components.Fit(b.String(), w)
		switch {
		case i == 0:
			line = th.Group.Render(line)
		case bad != nil && bad(i):
			line = th.Error.Render(line)
		}
		out = append(out, line)
	}
	return out
}

func joinInts(ps []int32) string {
	s := make([]string, len(ps))
	for i, p := range ps {
		s[i] = strconv.Itoa(int(p))
	}
	return strings.Join(s, ",")
}

// --- details view ---

// groupView is the details view of one group (enter): its partitions with
// committed / end / lag and the assigned client; the side panel shows the
// partition's member, client id and host.
type groupView struct {
	id   string
	list splitlist.Model
	det  *kafka.GroupDetail
	byID map[string]kafka.GroupPartition
}

func (g *Groups) openView(id string) {
	list := splitlist.New(g.theme, []splitlist.Column{
		{Title: "topic", Flex: true},
		{Title: "p", Right: true},
		{Title: "committed", Right: true},
		{Title: "end", Right: true},
		{Title: "lag", Right: true},
		{Title: "client", Max: 24},
	})
	list.SetEmpty("loading…")
	g.view = &groupView{id: id, list: list}
	if d, ok := g.details[id]; ok {
		g.view.show(d)
	}
}

// show renders a loaded detail, or why it could not be loaded.
func (v *groupView) show(d groupDetail) {
	if d.det == nil && d.err != nil {
		v.list.SetEmpty("could not load the group: " + errText(d.err) + " — r retries")
		return
	}
	v.setRows(d.det)
}

func (v *groupView) setRows(d *kafka.GroupDetail) {
	if d == nil {
		return
	}
	v.det = d
	v.byID = make(map[string]kafka.GroupPartition, len(d.Partitions))
	rows := make([]splitlist.Row, 0, len(d.Partitions))
	for _, p := range d.Partitions {
		k := fmt.Sprintf("%s\x00%d", p.Topic, p.Partition)
		v.byID[k] = p
		offset := func(n int64) splitlist.Cell {
			if n < 0 {
				return splitlist.Cell{Text: components.Unknown, Dim: true}
			}
			return splitlist.Cell{Text: commas64(n), Sort: n}
		}
		client := splitlist.Cell{Text: components.Unknown, Dim: true}
		if p.ClientID != "" {
			client = splitlist.TextCell(p.ClientID)
		}
		rows = append(rows, splitlist.Row{Key: k, Cells: []splitlist.Cell{
			{Text: p.Topic, Sort: fmt.Sprintf("%s\x00%010d", p.Topic, p.Partition)},
			{Text: strconv.Itoa(int(p.Partition)), Sort: int64(p.Partition)},
			offset(p.Committed), offset(p.End), offset(p.Lag), client,
		}})
	}
	v.list.SetEmpty("no partitions: the group has no commits or assignments")
	v.list.SetRows(rows)
}

func (g *Groups) viewTitle() string {
	v := g.view
	title := decode.SingleLine(v.id)
	if v.det != nil {
		title += fmt.Sprintf(" · %s · %d members · lag %s", decode.SingleLine(v.det.State), v.det.Members, commas64(v.det.Lag))
	}
	return title
}

func (g *Groups) partitionSide(w, h int) (string, []string) {
	th := g.theme
	v := g.view
	p, ok := v.byID[v.list.SelectedKey()]
	if !ok {
		return "partition", nil
	}
	title := fmt.Sprintf("%s p%d", decode.SingleLine(p.Topic), p.Partition)
	label := func(s string) string { return th.Dim.Render(components.PadRight(s, 10)) }
	lines := []string{
		label("committed") + commas64(p.Committed),
		label("end") + commas64(p.End),
		label("lag") + commas64(p.Lag),
	}
	if p.Committed < 0 {
		lines = append(lines, th.Dim.Render("no committed offset: lag is unknown"))
	}
	if p.Err != nil {
		lines = append(lines, th.Error.Render(components.Fit(errText(p.Err), w)))
	}
	if p.Member != "" {
		lines = append(lines, th.Group.Render("ASSIGNED TO"))
		lines = append(lines, label("client")+decode.SingleLine(p.ClientID), label("host")+decode.SingleLine(p.Host))
		for _, l := range components.Wrap("member "+decode.SingleLine(p.Member), w) {
			lines = append(lines, th.Dim.Render(l))
		}
		if v.det != nil {
			for _, m := range v.det.MemberList {
				if m.ID == p.Member && m.InstanceID != "" {
					lines = append(lines, label("instance")+decode.SingleLine(m.InstanceID))
				}
			}
		}
	} else if v.det != nil && v.det.Members > 0 {
		lines = append(lines, th.Dim.Render("not assigned to a member"))
	}
	if len(lines) > h {
		lines = lines[:h]
	}
	for i, l := range lines {
		lines[i] = components.Fit(l, w)
	}
	return title, lines
}

// --- reset wizard ---

// openWizard starts the offset reset wizard for the shown group, or says
// why it cannot (read-only, not Empty).
func (g *Groups) openWizard() tea.Cmd {
	if g.readOnly {
		g.setNote(readOnlyResetNote, true)
		return nil
	}
	id := g.current()
	s, ok := g.groups[id]
	if !ok {
		return nil
	}
	if d := g.details[id].det; d != nil && s.NotDescribed {
		// Beyond the list's lag limit: the shown detail knows more.
		s = d.GroupSummary
	}
	if s.State != kafka.StateEmpty {
		state := decode.SingleLine(s.State)
		switch {
		case state == "":
			state = "in an unknown state"
		case s.Members >= 0:
			state += " with " + plural(s.Members, "member")
		}
		// Short enough for the status bar at 120 columns.
		g.setNote(fmt.Sprintf("%s is %s: Kafka resets only Empty groups — stop its consumers first",
			decode.SingleLine(id), state), true)
		return nil
	}
	topics := s.Topics
	if d := g.details[id].det; d != nil && len(d.Topics) > 0 {
		topics = d.Topics
	} else if s.NotDescribed {
		// Listed only (beyond the lag limit): its topics come with the
		// detail, which loads when the group is selected.
		g.setNote("loading "+decode.SingleLine(id)+"'s details — press o again when they are shown", false)
		return g.loadDetail()
	}
	g.wiz = newResetWizard(g.theme, g.sess, g.opts.Now, id, topics)
	return g.wiz.openScope()
}
