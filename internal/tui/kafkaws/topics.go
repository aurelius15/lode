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

// Kafka workspace keys (SPEC §6.6).
var (
	keyInternal = key.NewBinding(key.WithKeys("a"))
	keyProduce  = key.NewBinding(key.WithKeys("p"))
)

// Messages of the Topics tab's requests.
type (
	topicsMsg struct {
		gen    int
		topics []kafka.Topic
		err    error
	}
	detailMsg struct {
		gen  int
		name string
		det  *kafka.TopicDetail
		err  error
	}
	detailTick struct{ seq int }
	// topicsStaleMsg comes from the Messages tab after it produced a
	// record (see produced): a shown Topics tab reloads at once.
	topicsStaleMsg struct{}
)

// topicsTab is the index of the Topics tab.
const topicsTab = 0

type topicDetail struct {
	det *kafka.TopicDetail
	err error
}

// Topics is the Kafka Topics tab (SPEC §6.6).
type Topics struct {
	theme *theme.Theme
	sess  *Session
	msgs  *Messages
	prod  *producer

	showInternal bool
	loaded       bool
	stale        bool // a record was produced elsewhere: reload when shown
	topics       map[string]kafka.Topic
	list         splitlist.Model
	listSlot     session.Slot

	details  map[string]topicDetail
	descSlot session.Slot
	descSeq  int
	descName string

	spin     spinner.Model
	spinning bool
	note     string
	noteErr  bool
	active   bool
}

var _ workspace.Tab = (*Topics)(nil)

// Columns of the list.
const (
	colName = iota
	colParts
	colRF
	colMessages
	colRetention
)

// NewTopics returns the Topics tab; enter opens a topic in msgs.
func NewTopics(o Options, sess *Session, msgs *Messages) *Topics {
	t := o.Theme
	list := splitlist.New(t, []splitlist.Column{
		{Title: "name"},
		{Title: "parts", Right: true},
		{Title: "RF", Right: true},
		{Title: "messages≈", Right: true},
		{Title: "retention", Max: 14},
	})
	list.SetSort(colName, false)
	list.SetEmpty("connecting…")
	sp := spinner.New(spinner.WithSpinner(spinner.MiniDot))
	sp.Style = t.Accent
	tt := &Topics{
		theme:   t,
		sess:    sess,
		msgs:    msgs,
		prod:    newProducer(t, sess, o.Conn.IsReadOnly()),
		topics:  map[string]kafka.Topic{},
		details: map[string]topicDetail{},
		list:    list,
		spin:    sp,
	}
	if msgs != nil {
		msgs.knownTopics = tt.knownTopics
	}
	return tt
}

// knownTopics returns the loaded list (as shown, internal topics only
// when `a` shows them) for the Messages tab's topic picker.
func (t *Topics) knownTopics() ([]kafka.Topic, bool) {
	if !t.loaded {
		return nil, false
	}
	return slices.Collect(maps.Values(t.topics)), true
}

func (t *Topics) setNote(s string, isErr bool) { t.note, t.noteErr = s, isErr }

// --- workspace.Tab ---

// Activate implements workspace.Tab: the first activation loads the list;
// later ones resume requests interrupted by Deactivate.
func (t *Topics) Activate() tea.Cmd {
	t.active = true
	var cmds []tea.Cmd
	if !t.loaded && !t.listSlot.Busy || t.listSlot.Interrupted || t.stale {
		cmds = append(cmds, t.loadList())
	}
	t.descSlot.Interrupted = false
	if n := t.list.SelectedKey(); t.loaded && n != "" && !t.descSlot.Busy {
		if _, ok := t.details[n]; !ok {
			cmds = append(cmds, t.scheduleDetail())
		}
	}
	return t.withSpinner(tea.Batch(cmds...))
}

// Deactivate implements workspace.Tab.
func (t *Topics) Deactivate() {
	t.active = false
	t.listSlot.Interrupt()
	t.descSlot.Interrupt()
}

// Cancel implements workspace.Tab: ctrl+c cancels a send, else the loads.
func (t *Topics) Cancel() bool {
	if t.prod.stop() {
		return true
	}
	cancelled := false
	if t.listSlot.Stop() {
		cancelled = true
		if !t.loaded {
			t.list.SetEmpty("cancelled")
		}
	}
	if t.descSlot.Stop() && t.descName != "" {
		cancelled = true
		t.details[t.descName] = topicDetail{err: errCancelled}
	}
	if cancelled {
		t.setNote("cancelled — r retries", false)
	}
	return cancelled
}

// Capturing implements workspace.Tab.
func (t *Topics) Capturing() bool { return t.prod.isOpen() || t.list.Filtering() }

// Key implements workspace.Tab.
func (t *Topics) Key(msg tea.KeyMsg) (tea.Cmd, bool) {
	t.note = ""
	if t.prod.isOpen() {
		return t.prod.key(msg), true
	}
	if !t.list.Filtering() {
		switch {
		case key.Matches(msg, keys.Enter):
			tp, ok := t.selected()
			if !ok {
				return nil, true
			}
			cmd := t.msgs.SetTopic(tp)
			return tea.Batch(cmd, func() tea.Msg { return workspace.SwitchTabMsg{Tab: messagesTab} }), true
		case key.Matches(msg, keyProduce):
			tp, ok := t.selected()
			if !ok {
				return nil, true
			}
			cmd, err := t.prod.open(tp.Name, tp.Partitions)
			if err != nil {
				t.setNote(err.Error(), true)
			}
			return cmd, true
		case key.Matches(msg, keys.Kcat):
			// k opens kcat here (SPEC §6.6), not "up"; ↑ still moves.
			if tp, ok := t.selected(); ok {
				return kcatCmd(tp.Name, kafka.AllPartitions, kafka.Newest), true
			}
			return nil, true
		case key.Matches(msg, keyInternal):
			t.showInternal = !t.showInternal
			return t.withSpinner(t.loadList()), true
		case key.Matches(msg, keys.Refresh):
			t.descSlot.Stop()
			t.details = map[string]topicDetail{}
			return t.withSpinner(t.loadList()), true
		case key.Matches(msg, keys.Copy):
			if tp, ok := t.selected(); ok {
				return copyCmd(tp.Name), true
			}
			return nil, true
		}
	}
	prev := t.list.SelectedKey()
	cmd, ok := t.list.Update(msg)
	return tea.Batch(cmd, t.selectionMoved(prev)), ok
}

// Update implements workspace.Tab.
func (t *Topics) Update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case spinner.TickMsg:
		if !t.busy() {
			t.spinning = false
			return nil
		}
		var cmd tea.Cmd
		t.spin, cmd = t.spin.Update(msg)
		return cmd
	case topicsMsg:
		return t.onList(msg)
	case topicsStaleMsg:
		if !t.active || !t.stale {
			return nil // reloads when shown (Activate)
		}
		return t.withSpinner(t.loadList())
	case detailTick:
		if msg.seq != t.descSeq {
			return nil
		}
		return t.withSpinner(t.loadDetail())
	case detailMsg:
		if !t.descSlot.Finish(msg.gen) {
			return nil
		}
		t.details[msg.name] = topicDetail{det: msg.det, err: msg.err}
		if msg.err != nil {
			t.setNote(errText(msg.err), true)
		}
		return nil
	case producedMsg:
		text, isErr := t.prod.done(msg)
		if text == "" {
			return nil
		}
		t.setNote(text, isErr)
		if isErr {
			return nil
		}
		// Watermarks changed: reload the list (messages≈); its result
		// reloads the selected topic's details.
		delete(t.details, msg.rec.Topic)
		return t.withSpinner(t.loadList())
	case tea.MouseMsg:
		if t.prod.isOpen() {
			return nil
		}
		prev := t.list.SelectedKey()
		cmd, _ := t.list.Update(msg)
		return tea.Batch(cmd, t.selectionMoved(prev))
	}
	if t.prod.isOpen() {
		return t.prod.update(msg)
	}
	cmd, _ := t.list.Update(msg) // filter cursor blinks
	return cmd
}

// View implements workspace.Tab.
func (t *Topics) View(w, h int) string {
	t.list.SetSize(w, h)
	base := t.list.View(t.listTitle(), t.side)
	if t.prod.isOpen() {
		return t.prod.over(base, w, h)
	}
	return base
}

// Status implements workspace.Tab.
func (t *Topics) Status() (string, bool) {
	if t.note != "" && !t.listSlot.Busy {
		return t.note, t.noteErr
	}
	if t.listSlot.Busy {
		what := "loading topics"
		if !t.loaded {
			what = "connecting"
		}
		return fmt.Sprintf("%s %s… %s", t.spin.View(), what, t.listSlot.Elapsed().Round(100*time.Millisecond)), false
	}
	return "", false
}

// Hints implements workspace.Tab.
func (t *Topics) Hints() []components.Hint {
	if t.prod.isOpen() {
		return []components.Hint{{Key: "ctrl+s", Desc: "send"}, {Key: "tab", Desc: "next field"}, {Key: "esc", Desc: "close"}}
	}
	if t.list.Filtering() {
		return []components.Hint{{Key: "enter", Desc: "apply"}, {Key: "esc", Desc: "clear"}, {Key: "↑↓", Desc: "move"}}
	}
	hs := []components.Hint{{Key: "enter", Desc: "messages"}}
	if !t.prod.readOnly {
		hs = append(hs, components.Hint{Key: "p", Desc: "produce"})
	}
	return append(hs, components.Hint{Key: "k", Desc: "kcat"}, components.Hint{Key: "a", Desc: "internal topics"}, components.Hint{Key: "y", Desc: "copy name"})
}

// Help implements workspace.Tab.
func (t *Topics) Help() []components.HelpSection {
	if t.prod.isOpen() {
		return []components.HelpSection{produceHelp()}
	}
	ks := []components.Hint{{Key: "enter", Desc: "read the topic's messages"}}
	if !t.prod.readOnly {
		ks = append(ks, components.Hint{Key: "p", Desc: "produce a message"})
	}
	ks = append(ks,
		components.Hint{Key: "k", Desc: "open kcat on the topic (from newest)"},
		components.Hint{Key: "a", Desc: "show / hide internal topics"},
		components.Hint{Key: "/", Desc: "filter (esc clears)"},
		components.Hint{Key: "< > / S", Desc: "sort column / direction"},
		components.Hint{Key: "↑↓ j pgup pgdn g G", Desc: "move (k is kcat here)"},
		components.Hint{Key: "v", Desc: "toggle side panel"},
		components.Hint{Key: "y", Desc: "copy topic name"},
		components.Hint{Key: "r", Desc: "refresh"},
		components.Hint{Key: "esc", Desc: "clear filter / back to connections"},
	)
	return []components.HelpSection{{Title: "Topics", Keys: ks}}
}

func produceHelp() components.HelpSection {
	return components.HelpSection{Title: "Produce", Keys: []components.Hint{
		{Key: "tab / shift+tab", Desc: "next / previous field"},
		{Key: "enter", Desc: "line break (value, headers)"},
		{Key: "ctrl+s", Desc: "send (the form stays open)"},
		{Key: "esc", Desc: "close"},
	}}
}

// --- list ---

func (t *Topics) busy() bool { return t.listSlot.Busy || t.descSlot.Busy }

func (t *Topics) withSpinner(cmd tea.Cmd) tea.Cmd {
	if t.spinning || !t.busy() {
		return cmd
	}
	t.spinning = true
	return tea.Batch(cmd, t.spin.Tick)
}

// produced marks the list stale after a record was produced from another
// tab: it reloads when the tab is shown again, or at once when it is
// shown already (topicsStaleMsg).
func (t *Topics) produced(topic string) {
	t.stale = true
	delete(t.details, topic)
}

func (t *Topics) loadList() tea.Cmd {
	t.stale = false
	ctx, gen := t.listSlot.Start()
	sess, internal := t.sess, t.showInternal
	return t.withSpinner(func() tea.Msg {
		msg := topicsMsg{gen: gen}
		msg.err = sess.Do(ctx, func(ctx context.Context, b kafka.Kafka) error {
			var err error
			msg.topics, err = b.Topics(ctx, internal)
			return err
		})
		return msg
	})
}

func (t *Topics) onList(msg topicsMsg) tea.Cmd {
	if !t.listSlot.Finish(msg.gen) {
		return nil
	}
	if msg.err != nil {
		t.setNote(errText(msg.err), true)
		if !t.loaded {
			t.list.SetEmpty("could not load topics — r retries")
		}
		return nil
	}
	t.loaded = true
	t.topics = make(map[string]kafka.Topic, len(msg.topics))
	rows := make([]splitlist.Row, 0, len(msg.topics))
	for _, tp := range msg.topics {
		t.topics[tp.Name] = tp
		rows = append(rows, splitlist.Row{Key: tp.Name, Cells: []splitlist.Cell{
			{Text: tp.Name, Sort: tp.Name, Dim: tp.Internal || tp.Err != nil},
			intCell(int64(tp.Partitions), tp.Err == nil),
			intCell(int64(tp.Replication), tp.Err == nil),
			countCell(tp.Messages),
			retentionCell(tp),
		}})
	}
	t.list.SetEmpty("no topics")
	t.list.SetRows(rows)
	return t.scheduleDetail()
}

func intCell(n int64, known bool) splitlist.Cell {
	if !known {
		return splitlist.Cell{Text: components.Unknown, Dim: true}
	}
	return splitlist.Cell{Text: strconv.FormatInt(n, 10), Sort: n}
}

func countCell(n int64) splitlist.Cell {
	if n < 0 {
		return splitlist.Cell{Text: components.Unknown, Dim: true}
	}
	return splitlist.Cell{Text: components.HumanCount(n), Sort: n}
}

func retentionCell(tp kafka.Topic) splitlist.Cell {
	text := retentionText(tp)
	var sortKey any
	switch {
	case !tp.RetentionKnown:
	case tp.RetentionMs < 0:
		sortKey = int64(1 << 62)
	default:
		sortKey = tp.RetentionMs
	}
	return splitlist.Cell{Text: text, Sort: sortKey, Dim: text == components.Unknown}
}

// retentionText is the retention column: "7d", "∞", "compact", or
// "7d+compact" for compact,delete.
func retentionText(tp kafka.Topic) string {
	compact := strings.Contains(tp.Cleanup, "compact")
	del := strings.Contains(tp.Cleanup, "delete")
	ret := components.Unknown
	if tp.RetentionKnown {
		ret = humanMillis(tp.RetentionMs)
	}
	switch {
	case compact && del:
		return ret + "+compact"
	case compact:
		return "compact"
	}
	return ret
}

// humanMillis formats a duration in milliseconds in its largest whole
// unit: 7d, 36h, 90m, 30s, 250ms; negative is ∞.
func humanMillis(ms int64) string {
	if ms < 0 {
		return "∞"
	}
	units := []struct {
		ms   int64
		name string
	}{{86_400_000, "d"}, {3_600_000, "h"}, {60_000, "m"}, {1000, "s"}}
	for _, u := range units {
		if ms >= u.ms && ms%u.ms == 0 {
			return strconv.FormatInt(ms/u.ms, 10) + u.name
		}
	}
	return strconv.FormatInt(ms, 10) + "ms"
}

func (t *Topics) listTitle() string {
	if !t.loaded {
		return "topics"
	}
	n := t.list.Total()
	title := fmt.Sprintf("topics · %d", n)
	if t.list.Len() != n {
		title = fmt.Sprintf("topics · %d of %d", t.list.Len(), n)
	}
	if t.showInternal {
		title += " · internal shown"
	}
	return title
}

func (t *Topics) selected() (kafka.Topic, bool) {
	tp, ok := t.topics[t.list.SelectedKey()]
	return tp, ok
}

func (t *Topics) selectionMoved(prev string) tea.Cmd {
	if t.list.SelectedKey() == prev {
		return nil
	}
	return t.scheduleDetail()
}

func (t *Topics) scheduleDetail() tea.Cmd {
	t.descSeq++
	seq := t.descSeq
	return tea.Tick(DetailDelay, func(time.Time) tea.Msg { return detailTick{seq: seq} })
}

func (t *Topics) loadDetail() tea.Cmd {
	name := t.list.SelectedKey()
	if name == "" || !t.active {
		return nil
	}
	if d, ok := t.details[name]; ok && d.err == nil {
		return nil
	}
	ctx, gen := t.descSlot.Start()
	t.descName = name
	sess := t.sess
	return func() tea.Msg {
		msg := detailMsg{gen: gen, name: name}
		msg.err = sess.Do(ctx, func(ctx context.Context, b kafka.Kafka) error {
			var err error
			msg.det, err = b.TopicDetail(ctx, name)
			return err
		})
		return msg
	}
}

// --- side panel ---

func (t *Topics) side(w, h int) (string, []string) {
	th := t.theme
	tp, ok := t.selected()
	if !ok {
		return "topic", nil
	}
	title := decode.SingleLine(tp.Name)
	d, ok := t.details[tp.Name]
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
		lines = append(lines[:h-1], th.Dim.Render(fmt.Sprintf("… %d more lines", more)))
	}
	return title, lines
}

// detailLines renders a topic's partitions and configs for the side panel.
func detailLines(th *theme.Theme, d *kafka.TopicDetail, w int) []string {
	cleanup := d.Cleanup
	if cleanup == "" {
		cleanup = components.Unknown
	}
	lines := []string{fmt.Sprintf("partitions %d · RF %d · cleanup %s", len(d.Partitions), d.Replication, decode.SingleLine(cleanup))}
	switch {
	case !d.RetentionKnown:
		lines = append(lines, "retention.ms "+components.Unknown)
	case d.RetentionMs < 0:
		lines = append(lines, "retention.ms -1 (∞)")
	default:
		lines = append(lines, fmt.Sprintf("retention.ms %d (%s)", d.RetentionMs, humanMillis(d.RetentionMs)))
	}
	if d.Messages >= 0 {
		word := " messages"
		if d.Messages == 1 {
			word = " message"
		}
		lines = append(lines, th.Dim.Render("≈ "+components.HumanCount(d.Messages)+word))
	}
	if n := d.UnderReplicated(); n > 0 {
		lines = append(lines, th.Error.Render(fmt.Sprintf("%d under-replicated partition(s)", n)))
	}

	// Partition table.
	header := []string{"p", "leader", "replicas", "isr", "low", "high"}
	rows := [][]string{header}
	for _, p := range d.Partitions {
		leader := strconv.Itoa(int(p.Leader))
		if p.Leader < 0 {
			leader = "none"
		}
		rows = append(rows, []string{
			strconv.Itoa(int(p.ID)), leader, ids(p.Replicas), ids(p.ISR), offsetText(p.Low), offsetText(p.High),
		})
	}
	widths := make([]int, len(header))
	for _, r := range rows {
		for i, c := range r {
			widths[i] = max(widths[i], len([]rune(c)))
		}
	}
	for i, r := range rows {
		var b strings.Builder
		for j, c := range r {
			if j > 0 {
				b.WriteString("  ")
			}
			b.WriteString(components.Align(c, widths[j], j == 0 || j >= 4))
		}
		line := b.String()
		switch {
		case i == 0:
			line = th.Group.Render(line)
		case d.Partitions[i-1].UnderReplicated() || d.Partitions[i-1].Leader < 0:
			line = th.Error.Render(line + "  !")
		}
		lines = append(lines, line)
	}

	if d.ConfigErr != nil {
		lines = append(lines, th.Group.Render("CONFIGS"), th.Error.Render(components.Fit(errText(d.ConfigErr), w)))
	} else if len(d.Configs) > 0 {
		lines = append(lines, th.Group.Render("CONFIGS"))
		nameW := 0
		for _, c := range d.Configs {
			nameW = max(nameW, len(c.Name))
		}
		nameW = min(nameW, max(w/2, 10))
		for _, c := range d.Configs {
			v := c.Value
			if c.Sensitive {
				v = "(sensitive)"
			}
			lines = append(lines, components.Fit(decode.SingleLine(c.Name), nameW)+"  "+decode.SingleLine(v)+th.Dim.Render("  "+c.Source))
		}
	}
	return lines
}

func ids(xs []int32) string {
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = strconv.Itoa(int(x))
	}
	if len(parts) == 0 {
		return components.Unknown
	}
	return strings.Join(parts, ",")
}

func offsetText(n int64) string {
	if n < 0 {
		return components.Unknown
	}
	return components.HumanCount(n)
}
