package kafkaws

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/backend/kafka"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/components/splitlist"
	"github.com/aurelius15/lode/internal/tui/keys"
	"github.com/aurelius15/lode/internal/tui/session"
	"github.com/aurelius15/lode/internal/tui/theme"
	"github.com/aurelius15/lode/internal/tui/workspace"
)

// controllerMark follows the controller's id in the list.
const controllerMark = " *"

// clusterMsg is the result of a Brokers refresh.
type clusterMsg struct {
	gen  int
	info *kafka.ClusterInfo
	took time.Duration
	err  error
}

// Brokers is the Kafka Brokers tab (SPEC §6.6 Tab 4): the cluster's
// brokers with their partition counts, the controller and the
// cluster-wide replication health, refreshed every defaults.refresh.
type Brokers struct {
	theme *theme.Theme
	conn  config.Connection
	sess  *Session
	log   *slog.Logger

	loaded     bool
	info       *kafka.ClusterInfo
	brokers    map[string]kafka.Broker
	list       splitlist.Model
	listSlot   session.Slot
	refresh    session.Refresh
	refreshErr error

	spin     spinner.Model
	spinning bool
	note     string
	noteErr  bool
	active   bool
}

var _ workspace.Tab = (*Brokers)(nil)

// NewBrokers returns the Brokers tab.
func NewBrokers(o Options, sess *Session) *Brokers {
	t := o.Theme
	list := splitlist.New(t, []splitlist.Column{
		{Title: "id"},
		{Title: "host:port", Flex: true},
		{Title: "rack", Max: 16, Shrink: true},
		{Title: "version", Max: 12, Shrink: true},
		{Title: "leaders", Right: true},
		{Title: "replicas", Right: true},
	})
	list.SetSort(0, false)
	list.SetEmpty("connecting…")
	sp := spinner.New(spinner.WithSpinner(spinner.MiniDot))
	sp.Style = t.Accent
	log := o.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Brokers{
		theme:   t,
		conn:    o.Conn,
		sess:    sess,
		log:     log,
		brokers: map[string]kafka.Broker{},
		list:    list,
		refresh: session.NewRefresh(o.Refresh),
		spin:    sp,
	}
}

func (b *Brokers) setNote(s string, isErr bool) { b.note, b.noteErr = s, isErr }

// --- workspace.Tab ---

// Activate implements workspace.Tab: it refreshes now and starts the
// auto-refresh.
func (b *Brokers) Activate() tea.Cmd {
	b.active = true
	if b.listSlot.Busy {
		return nil
	}
	return b.withSpinner(b.load())
}

// Deactivate implements workspace.Tab: it stops the auto-refresh and the
// running refresh (SPEC §8).
func (b *Brokers) Deactivate() {
	b.active = false
	b.refresh.Stop()
	b.listSlot.Interrupt()
}

// Cancel implements workspace.Tab: ctrl+c cancels the first load. A
// background refresh is not the user's operation: it keeps running, and
// ctrl+c quits.
func (b *Brokers) Cancel() bool {
	if !b.loaded && b.listSlot.Stop() {
		b.list.SetEmpty("cancelled — r retries")
		b.setNote("cancelled — r retries", false)
		return true
	}
	return false
}

// Capturing implements workspace.Tab: the filter takes plain keys.
func (b *Brokers) Capturing() bool { return b.list.Filtering() }

// Key implements workspace.Tab.
func (b *Brokers) Key(msg tea.KeyMsg) (tea.Cmd, bool) {
	b.note = ""
	if !b.list.Filtering() {
		switch {
		case key.Matches(msg, keys.Refresh):
			if b.listSlot.Busy {
				return nil, true
			}
			return b.withSpinner(b.load()), true
		case key.Matches(msg, keys.Copy):
			return b.copyAddr(), true
		}
	}
	return b.list.Update(msg)
}

// Update implements workspace.Tab.
func (b *Brokers) Update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case spinner.TickMsg:
		if !b.busy() {
			b.spinning = false
			return nil
		}
		var cmd tea.Cmd
		b.spin, cmd = b.spin.Update(msg)
		return cmd
	case session.RefreshTick:
		if !b.refresh.Due(msg) || !b.active || b.listSlot.Busy {
			return nil
		}
		return b.load()
	case clusterMsg:
		return b.onCluster(msg)
	}
	cmd, _ := b.list.Update(msg)
	return cmd
}

// View implements workspace.Tab.
func (b *Brokers) View(w, h int) string {
	b.list.SetSize(w, h)
	return b.list.View(b.listTitle(), b.side)
}

// Status implements workspace.Tab.
func (b *Brokers) Status() (string, bool) {
	switch {
	case b.note != "":
		return b.note, b.noteErr
	case b.listSlot.Busy && !b.loaded:
		return fmt.Sprintf("%s loading brokers… %s", b.spin.View(), b.listSlot.Elapsed().Round(100*time.Millisecond)), false
	case b.refreshErr != nil && !b.loaded:
		return "could not load brokers: " + errText(b.refreshErr), true
	case b.refreshErr != nil:
		return "refresh failed: " + errText(b.refreshErr), true
	}
	return "", false
}

// Hints implements workspace.Tab.
func (b *Brokers) Hints() []components.Hint {
	if b.list.Filtering() {
		return []components.Hint{{Key: "enter", Desc: "apply"}, {Key: "esc", Desc: "clear"}, {Key: "↑↓", Desc: "move"}}
	}
	return []components.Hint{{Key: "r", Desc: "refresh"}, {Key: "y", Desc: "copy host:port"}}
}

// Help implements workspace.Tab.
func (b *Brokers) Help() []components.HelpSection {
	return []components.HelpSection{{Title: "Brokers", Keys: []components.Hint{
		{Key: "*", Desc: "marks the controller"},
		{Key: "/", Desc: "filter (esc clears)"},
		{Key: "< > / S", Desc: "sort column / direction"},
		{Key: "v", Desc: "toggle side panel"},
		{Key: "y", Desc: "copy the broker's host:port"},
		{Key: "r", Desc: fmt.Sprintf("refresh now (auto every %s)", b.refresh.Interval())},
		{Key: "esc", Desc: "clear filter / back to connections"},
	}}}
}

// --- loading ---

func (b *Brokers) busy() bool { return b.listSlot.Busy && !b.loaded }

func (b *Brokers) withSpinner(cmd tea.Cmd) tea.Cmd {
	if b.spinning || !b.busy() {
		return cmd
	}
	b.spinning = true
	return tea.Batch(cmd, b.spin.Tick)
}

// load refreshes the cluster overview; the next auto-refresh is scheduled
// when it finishes. The time measured for the back-off is the Cluster
// call only, not connecting.
func (b *Brokers) load() tea.Cmd {
	b.refresh.Stop()
	ctx, gen := b.listSlot.Start()
	sess := b.sess
	return func() tea.Msg {
		msg := clusterMsg{gen: gen}
		msg.err = sess.Do(ctx, func(ctx context.Context, k kafka.Kafka) error {
			start := time.Now()
			var err error
			msg.info, err = k.Cluster(ctx)
			msg.took = time.Since(start)
			return err
		})
		return msg
	}
}

func (b *Brokers) onCluster(msg clusterMsg) tea.Cmd {
	if !b.listSlot.Finish(msg.gen) {
		return nil
	}
	if msg.err != nil && !b.loaded {
		// Not connected yet (or the first read failed): no auto-refresh,
		// so a failing password source is not asked every few seconds.
		b.log.Debug("kafka brokers load failed", "conn", b.conn.Name, "err", msg.err)
		b.refreshErr = msg.err
		b.list.SetEmpty("could not load brokers — r retries")
		return nil
	}
	var next tea.Cmd
	if b.active {
		wasBackedOff := b.refresh.BackedOff()
		next = b.refresh.Done(msg.took)
		if b.refresh.BackedOff() && !wasBackedOff {
			b.setNote(fmt.Sprintf("refresh took %s: refreshing every %s", msg.took.Round(100*time.Millisecond), b.refresh.Interval()), false)
		}
	}
	if msg.err != nil {
		if b.refreshErr == nil {
			b.log.Debug("kafka brokers refresh failed", "conn", b.conn.Name, "err", msg.err)
		}
		b.refreshErr = msg.err
		return next
	}
	b.refreshErr = nil
	b.loaded = true
	b.info = msg.info
	b.setRows()
	return next
}

// brokerKey is a broker's row key.
func brokerKey(id int32) string { return strconv.Itoa(int(id)) }

func (b *Brokers) setRows() {
	b.brokers = make(map[string]kafka.Broker, len(b.info.Brokers))
	rows := make([]splitlist.Row, 0, len(b.info.Brokers))
	for _, br := range b.info.Brokers {
		k := brokerKey(br.ID)
		b.brokers[k] = br
		id := k
		if br.ID == b.info.Controller {
			id += controllerMark
		}
		dim := br.Unavailable
		cell := func(text string, sort any) splitlist.Cell { return splitlist.Cell{Text: text, Sort: sort, Dim: dim} }
		unknown := splitlist.Cell{Text: components.Unknown, Dim: true}
		addr, version := cell(br.Addr(), br.Addr()), cell(br.Version, br.Version)
		if br.Unavailable {
			addr = splitlist.Cell{Text: "unavailable", Dim: true} // sorts last
		}
		if br.Version == "" {
			version = unknown
		}
		rack := cell(br.Rack, br.Rack)
		if br.Rack == "" {
			rack = unknown
		}
		rows = append(rows, splitlist.Row{Key: k, Cells: []splitlist.Cell{
			cell(id, int64(br.ID)),
			addr,
			rack,
			version,
			cell(strconv.Itoa(br.Leaders), int64(br.Leaders)),
			cell(strconv.Itoa(br.Replicas), int64(br.Replicas)),
		}})
	}
	b.list.SetEmpty("no brokers")
	b.list.SetRows(rows)
}

// listTitle is "brokers · 3 · cluster <id> · 1 under-replicated", the
// replication counts in the error colour when not 0 (last, so the title's
// own style is not cut by theirs).
func (b *Brokers) listTitle() string {
	if !b.loaded {
		return "brokers"
	}
	n := b.list.Total()
	title := fmt.Sprintf("brokers · %d", n)
	if b.list.Len() != n {
		title = fmt.Sprintf("brokers · %d of %d", b.list.Len(), n)
	}
	if id := decode.SingleLine(b.info.ID); id != "" {
		title += " · cluster " + id
	}
	if b.refresh.BackedOff() {
		title += fmt.Sprintf(" · every %s (slow)", b.refresh.Interval())
	}
	ur := fmt.Sprintf("%d under-replicated", b.info.UnderReplicated)
	if b.info.UnderReplicated > 0 {
		ur = b.theme.Error.Render(ur)
	}
	title += " · " + ur
	if b.info.Offline > 0 {
		title += " · " + b.theme.Error.Render(fmt.Sprintf("%d offline", b.info.Offline))
	}
	return title
}

func (b *Brokers) selected() (kafka.Broker, bool) {
	br, ok := b.brokers[b.list.SelectedKey()]
	return br, ok
}

func (b *Brokers) copyAddr() tea.Cmd {
	br, ok := b.selected()
	switch {
	case !ok:
		return nil
	case br.Addr() == "":
		b.setNote(fmt.Sprintf("broker %d has no known address", br.ID), false)
		return nil
	}
	return copyCmd(br.Addr())
}

// --- side panel ---

// sideLabel is the width of the side panel's labels.
const sideLabel = 18

func (b *Brokers) side(w, h int) (string, []string) {
	th := b.theme
	br, ok := b.selected()
	if !ok {
		return "broker", nil
	}
	title := "broker " + brokerKey(br.ID)
	if br.ID == b.info.Controller {
		title += " · controller"
	}
	var lines []string
	add := func(l, v string, isErr bool) {
		if isErr {
			v = th.Error.Render(v)
		}
		lines = append(lines, components.Fit(th.Dim.Render(components.PadRight(l, sideLabel))+v, w))
	}
	errLines := func(s string) {
		for _, l := range components.Wrap(s, w) {
			lines = append(lines, th.Error.Render(l))
		}
	}
	or := func(s string) string {
		if s = decode.SingleLine(s); s == "" {
			return components.Unknown
		}
		return s
	}

	if br.Unavailable {
		errLines("not in the cluster metadata: the broker is down or was removed")
	} else {
		add("host", or(br.Host), false)
		add("port", strconv.Itoa(int(br.Port)), false)
		add("rack", or(br.Rack), false)
		add("version", or(br.Version), false)
		if br.VersionErr != nil {
			errLines("version: " + errText(br.VersionErr))
		}
	}
	add("leaders", strconv.Itoa(br.Leaders), false)
	add("replicas", strconv.Itoa(br.Replicas), false)
	add("out of sync", strconv.Itoa(br.OutOfSync), br.OutOfSync > 0)

	in := b.info
	lines = append(lines, th.Group.Render("CLUSTER"))
	add("id", or(in.ID), false)
	controller := components.Unknown
	if in.Controller != kafka.NoBroker {
		controller = "broker " + brokerKey(in.Controller)
	}
	add("controller", controller, false)
	add("version", or(in.Version), false)
	if in.Version == "" && in.VersionErr != nil {
		errLines("version: " + errText(in.VersionErr))
	}
	add("brokers", strconv.Itoa(len(in.Brokers)), false)
	add("topics", strconv.Itoa(in.Topics), false)
	add("partitions", strconv.Itoa(in.Partitions), false)
	add("under-replicated", strconv.Itoa(in.UnderReplicated), in.UnderReplicated > 0)
	add("offline", strconv.Itoa(in.Offline), in.Offline > 0)

	if len(lines) > h {
		more := len(lines) - h + 1
		lines = append(lines[:h-1], th.Dim.Render(fmt.Sprintf("… %s", plural(more, "more line"))))
	}
	return title, lines
}
