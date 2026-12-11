package kafkaws

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/backend/kafka"
	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/export"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/components/confirm"
	"github.com/aurelius15/lode/internal/tui/components/form"
	"github.com/aurelius15/lode/internal/tui/components/splitlist"
	"github.com/aurelius15/lode/internal/tui/components/textview"
	"github.com/aurelius15/lode/internal/tui/keys"
	"github.com/aurelius15/lode/internal/tui/session"
	"github.com/aurelius15/lode/internal/tui/theme"
	"github.com/aurelius15/lode/internal/tui/workspace"
)

// Messages tab keys (SPEC §6.6).
var (
	keyFollow    = key.NewBinding(key.WithKeys("f"))
	keyStart     = key.NewBinding(key.WithKeys("o"))
	keyPartition = key.NewBinding(key.WithKeys("P"))
	keyPause     = key.NewBinding(key.WithKeys(" "))
	keyExport    = key.NewBinding(key.WithKeys("e"))
)

// consumeState is what the consumer is doing.
type consumeState int

const (
	stateIdle      consumeState = iota // no topic, or not started yet
	stateStarting                      // connecting / resolving the start
	stateFollowing                     // live tail
	stateReading                       // bounded read (follow off)
	stateEnded                         // bounded read reached its end
	stateStopped                       // stopped by f or ctrl+c
	stateFailed
)

// Messages of the consumer and the dialogs.
type (
	consumeStartedMsg struct {
		gen   int
		fresh bool
		pos   kafka.Positions
		recs  <-chan kafka.Record
		errc  <-chan error
		err   error
	}
	batchMsg struct {
		gen  int
		recs []kafka.Record
		done bool
		err  error
		// The channels to keep reading from.
		in   <-chan kafka.Record
		errc <-chan error
	}
	exportDoneMsg struct {
		path string
		n    int
		err  error
	}
	// refreshTick redraws a list whose refresh was deferred.
	refreshTick struct{}
)

// Picker fields.
const (
	pickFrom = iota
	pickValue
	pickPartition
)

// Prompt purposes.
type promptPurpose int

const (
	promptPartition promptPurpose = iota
	promptExport
)

// Messages is the Kafka Messages tab (SPEC §6.6): a ring buffer of
// messages read without a consumer group, newest first, with a side panel.
type Messages struct {
	theme *theme.Theme
	sess  *Session
	opts  Options
	prod  *producer

	// onProduced tells the Topics tab that a record was produced.
	onProduced func(topic string)
	// knownTopics returns the Topics tab's list when it has loaded one
	// (for the topic picker).
	knownTopics func() ([]kafka.Topic, bool)
	// topicPick is the topic picker (t); nil when closed.
	topicPick *topicPicker

	topic     kafka.Topic // Name "" before a topic is chosen
	start     kafka.Start
	partition int32
	follow    bool
	paused    bool

	buf   *ring
	next  map[int32]int64 // next offset to read per partition
	until map[int32]int64 // ends of a bounded read; nil when following

	consumer session.Slot
	state    consumeState
	err      error

	filter     *kafka.Filter
	filterText string
	list       splitlist.Model
	byKey      map[string]*entry
	// Batches refresh the list at most every refreshGap×(cost of the last
	// refresh), so a big buffer cannot keep Update busy.
	dirty       bool
	tickPending bool
	lastRefresh time.Time
	refreshCost time.Duration
	unseen      int // messages received while paused

	picker    *form.Model
	prompt    *confirm.Model
	promptFor promptPurpose
	exportRec []kafka.Record
	detail    *textview.Model
	detailKey string

	spin     spinner.Model
	spinning bool
	note     string
	noteErr  bool
	active   bool
}

var _ workspace.Tab = (*Messages)(nil)

// Columns of the list.
const (
	colPart = iota
	colOffset
	colTime
	colKey
	colValue
)

// NewMessages returns the Messages tab.
func NewMessages(o Options, sess *Session) *Messages {
	t := o.Theme
	list := splitlist.New(t, []splitlist.Column{
		{Title: "p", Right: true},
		{Title: "offset", Right: true},
		{Title: "time", Max: 11},
		{Title: "key", Max: 24},
		{Title: "value", Flex: true},
	})
	list.SetExternalFilter(true)
	// Newest first; messages with equal times stay in arrival order.
	list.SetSort(colTime, true)
	sp := spinner.New(spinner.WithSpinner(spinner.MiniDot))
	sp.Style = t.Accent
	m := &Messages{
		theme:     t,
		sess:      sess,
		opts:      o,
		prod:      newProducer(t, sess, o.Conn.IsReadOnly()),
		start:     kafka.Newest,
		partition: kafka.AllPartitions,
		follow:    true,
		buf:       newRing(o.BufferSize),
		byKey:     map[string]*entry{},
		list:      list,
		spin:      sp,
	}
	m.setEmpty()
	return m
}

func (m *Messages) setNote(s string, isErr bool) { m.note, m.noteErr = s, isErr }

// SetTopic makes tp the tab's topic. A different topic stops reading and
// starts over from the default position (newest, all partitions,
// following) when the tab is shown.
func (m *Messages) SetTopic(tp kafka.Topic) tea.Cmd {
	if tp.Name == m.topic.Name {
		if tp.Partitions > 0 {
			m.topic.Partitions = tp.Partitions
		}
		return nil
	}
	m.consumer.Stop()
	m.topic = tp
	m.start, m.partition, m.follow, m.paused = kafka.Newest, kafka.AllPartitions, true, false
	m.state, m.err = stateIdle, nil
	m.buf.clear()
	m.next, m.until = nil, nil
	m.detail, m.picker, m.prompt, m.topicPick = nil, nil, nil, nil
	m.refresh()
	return nil
}

// Topic returns the tab's topic name ("" when none).
func (m *Messages) Topic() string { return m.topic.Name }

// --- workspace.Tab ---

// Activate implements workspace.Tab: it starts reading the topic the
// first time and resumes a read interrupted by Deactivate from the next
// offsets, so nothing is skipped while the tab was hidden.
func (m *Messages) Activate() tea.Cmd {
	m.active = true
	var cmds []tea.Cmd
	if p := m.topicPick; p != nil && p.slot.Interrupted {
		cmds = append(cmds, p.load(m.sess))
	}
	switch {
	case m.topic.Name == "":
	case m.consumer.Interrupted:
		cmds = append(cmds, m.startConsume(m.next == nil))
	case m.state == stateIdle:
		cmds = append(cmds, m.startConsume(true))
	}
	return m.withSpinner(tea.Batch(cmds...))
}

// Deactivate implements workspace.Tab: it stops the consumer (SPEC §8)
// and a topic list loading for the picker; Activate resumes them.
func (m *Messages) Deactivate() {
	m.active = false
	m.consumer.Interrupt()
	if m.topicPick != nil {
		m.topicPick.slot.Interrupt()
	}
}

// Cancel implements workspace.Tab: ctrl+c cancels a send or the picker's
// topic list, else stops reading.
func (m *Messages) Cancel() bool {
	if m.prod.stop() {
		return true
	}
	if p := m.topicPick; p != nil && p.slot.Stop() {
		p.list.SetEmpty("cancelled — r retries")
		return true
	}
	if m.consumer.Stop() {
		m.state, m.follow = stateStopped, false
		m.setNote("stopped — f follows again, r restarts", false)
		m.setEmpty()
		return true
	}
	return false
}

// Capturing implements workspace.Tab.
func (m *Messages) Capturing() bool {
	if m.topicPick != nil {
		return m.topicPick.list.Filtering()
	}
	return m.prod.isOpen() || m.picker != nil || m.prompt != nil || m.detail == nil && m.list.Filtering()
}

// Key implements workspace.Tab.
func (m *Messages) Key(msg tea.KeyMsg) (tea.Cmd, bool) {
	m.note = ""
	switch {
	case m.prod.isOpen():
		return m.prod.key(msg), true
	case m.picker != nil:
		return m.pickerKey(msg), true
	case m.prompt != nil:
		return m.promptKey(msg), true
	case m.topicPick != nil:
		return m.topicPickKey(msg), true
	case m.detail != nil:
		return m.keyDetail(msg), true
	case m.list.Filtering():
		cmd, ok := m.list.Update(msg)
		m.filterChanged()
		return cmd, ok
	}
	switch {
	case key.Matches(msg, keys.Enter):
		m.openDetail()
		return nil, true
	case key.Matches(msg, keyTopic):
		return m.openTopicPicker(), true
	case key.Matches(msg, keys.Kcat):
		// k opens kcat here (SPEC §6.6), not "up"; ↑ still moves.
		if m.topic.Name == "" {
			m.setNote("choose a topic first (t)", true)
			return nil, true
		}
		return kcatCmd(m.topic.Name, m.partition, m.start), true
	case key.Matches(msg, keyFollow):
		return m.withSpinner(m.toggleFollow()), true
	case key.Matches(msg, keyStart):
		return m.openPicker(), true
	case key.Matches(msg, keyPartition):
		return m.openPartitionPrompt(), true
	case key.Matches(msg, keyPause):
		m.togglePause()
		return nil, true
	case key.Matches(msg, keyExport):
		return m.openExport(), true
	case key.Matches(msg, keys.Copy):
		return m.copyValue(m.selected()), true
	case key.Matches(msg, keyProduce):
		cmd, err := m.prod.open(m.topic.Name, m.topic.Partitions)
		if err != nil {
			m.setNote(err.Error(), true)
		}
		return cmd, true
	case key.Matches(msg, keys.Refresh):
		if m.topic.Name == "" {
			return nil, true
		}
		return m.withSpinner(m.restart()), true
	}
	cmd, ok := m.list.Update(msg)
	m.filterChanged()
	return cmd, ok
}

// Update implements workspace.Tab.
func (m *Messages) Update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case spinner.TickMsg:
		if !m.busy() {
			m.spinning = false
			return nil
		}
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		return cmd
	case consumeStartedMsg:
		return m.onStarted(msg)
	case batchMsg:
		return m.onBatch(msg)
	case producedMsg:
		if text, isErr := m.prod.done(msg); text != "" {
			m.setNote(text, isErr)
			if !isErr && m.onProduced != nil {
				m.onProduced(msg.rec.Topic)
				// The user may have switched to Topics while the record
				// was sent: it reloads at once then (else when shown).
				return func() tea.Msg { return workspace.TabMsg{Tab: topicsTab, Msg: topicsStaleMsg{}} }
			}
		}
		return nil
	case exportDoneMsg:
		m.onExported(msg)
		return nil
	case topicListMsg:
		if m.topicPick != nil {
			m.topicPick.loaded(msg)
		}
		return nil
	case refreshTick:
		m.tickPending = false
		if m.dirty && !m.paused {
			m.refresh()
		}
		return nil
	case tea.MouseMsg:
		switch {
		case m.prod.isOpen() || m.picker != nil || m.prompt != nil:
			return nil
		case m.topicPick != nil:
			cmd, _ := m.topicPick.list.Update(msg)
			return cmd
		case m.detail != nil:
			m.detail.Update(msg)
			return nil
		}
		cmd, _ := m.list.Update(msg)
		return cmd
	}
	// Cursor blinks of the open input.
	switch {
	case m.prod.isOpen():
		return m.prod.update(msg)
	case m.picker != nil:
		_, cmd := m.picker.Update(msg)
		return cmd
	case m.prompt != nil:
		_, cmd := m.prompt.Update(msg)
		return cmd
	case m.topicPick != nil:
		cmd, _ := m.topicPick.list.Update(msg)
		return cmd
	}
	cmd, _ := m.list.Update(msg)
	return cmd
}

// View implements workspace.Tab.
func (m *Messages) View(w, h int) string {
	var base string
	switch {
	case m.topicPick != nil:
		base = m.topicPick.view(w, h)
	case m.detail != nil:
		base = m.detailView(w, h)
	default:
		m.list.SetSize(w, h)
		base = m.list.View(m.title(), m.side)
	}
	switch {
	case m.prod.isOpen():
		return m.prod.over(base, w, h)
	case m.picker != nil:
		return m.picker.Over(base, w, h)
	case m.prompt != nil:
		return m.prompt.Over(base, w, h)
	}
	return base
}

// Status implements workspace.Tab.
func (m *Messages) Status() (string, bool) {
	if m.topicPick != nil && m.note == "" {
		if s, isErr := m.topicPickStatus(); s != "" {
			return s, isErr
		}
	}
	switch {
	case m.note != "":
		return m.note, m.noteErr
	case m.state == stateStarting && m.consumer.Busy:
		return fmt.Sprintf("%s finding the start position… %s", m.spin.View(), m.consumer.Elapsed().Round(100*time.Millisecond)), false
	case m.state == stateFailed && m.err != nil:
		return errText(m.err), true
	case m.paused:
		return fmt.Sprintf("paused: %s new messages buffered · space resumes", commas(m.unseen)), false
	case m.buf.dropped > 0:
		return fmt.Sprintf("buffer full: dropped the oldest %s messages (kafka_buffer %s)", commas(int(m.buf.dropped)), commas(m.buf.cap())), false
	}
	return "", false
}

// Hints implements workspace.Tab.
func (m *Messages) Hints() []components.Hint {
	switch {
	case m.prod.isOpen():
		return []components.Hint{{Key: "ctrl+s", Desc: "send"}, {Key: "tab", Desc: "next field"}, {Key: "esc", Desc: "close"}}
	case m.picker != nil:
		return []components.Hint{{Key: "←→", Desc: "kind"}, {Key: "tab", Desc: "next field"}, {Key: "enter", Desc: "start"}, {Key: "esc", Desc: "cancel"}}
	case m.prompt != nil:
		return []components.Hint{{Key: "enter", Desc: "ok"}, {Key: "esc", Desc: "cancel"}}
	case m.topicPick != nil:
		return topicPickHints(m.topicPick)
	case m.detail != nil:
		return []components.Hint{{Key: "↑↓", Desc: "scroll"}, {Key: "y", Desc: "copy value"}, {Key: "esc", Desc: "back"}}
	case m.list.Filtering():
		return []components.Hint{{Key: "enter", Desc: "apply"}, {Key: "esc", Desc: "clear"}, {Key: "re:", Desc: "regex"}}
	}
	follow := "follow"
	if m.follow {
		follow = "stop"
	}
	hs := []components.Hint{
		{Key: "t", Desc: "topic"},
		{Key: "f", Desc: follow}, {Key: "o", Desc: "start"}, {Key: "P", Desc: "partition"},
		{Key: "space", Desc: "pause"}, {Key: "e", Desc: "export"}, {Key: "y", Desc: "copy value"},
	}
	if !m.prod.readOnly {
		hs = append(hs, components.Hint{Key: "p", Desc: "produce"})
	}
	return append(hs, components.Hint{Key: "k", Desc: "kcat"})
}

// Help implements workspace.Tab.
func (m *Messages) Help() []components.HelpSection {
	switch {
	case m.prod.isOpen():
		return []components.HelpSection{produceHelp()}
	case m.topicPick != nil:
		return []components.HelpSection{topicPickHelp()}
	case m.detail != nil:
		return []components.HelpSection{{Title: "Message", Keys: []components.Hint{
			{Key: "↑↓ pgup pgdn g G", Desc: "scroll"},
			{Key: "y", Desc: "copy the value"},
			{Key: "esc", Desc: "back to the list"},
		}}}
	}
	ks := []components.Hint{
		{Key: "t", Desc: "choose the topic to read"},
		{Key: "f", Desc: "follow new messages on / off"},
		{Key: "o", Desc: "start position (newest, oldest, …)"},
		{Key: "P", Desc: "partition filter (all or one)"},
		{Key: "space", Desc: "pause / resume rendering"},
		{Key: "/", Desc: "filter key, value or a header (key=value); re: for a regex"},
		{Key: "enter", Desc: "show the whole message"},
		{Key: "e", Desc: "export the filtered buffer (JSON lines)"},
		{Key: "e then ctrl+y", Desc: "copy to the clipboard instead of a file"},
		{Key: "y", Desc: "copy the value"},
	}
	if !m.prod.readOnly {
		ks = append(ks, components.Hint{Key: "p", Desc: "produce a message"})
	}
	ks = append(ks,
		components.Hint{Key: "k", Desc: "open kcat (same topic, partition, start)"},
		components.Hint{Key: "r", Desc: "restart from the start position"},
		components.Hint{Key: "< > / S", Desc: "sort column / direction"},
		components.Hint{Key: "v", Desc: "toggle side panel"},
		components.Hint{Key: "ctrl+c", Desc: "stop reading"},
	)
	return []components.HelpSection{{Title: "Messages", Keys: ks}}
}

// --- consuming ---

func (m *Messages) busy() bool {
	return m.state == stateStarting && m.consumer.Busy || m.topicPick != nil && m.topicPick.slot.Busy
}

func (m *Messages) withSpinner(cmd tea.Cmd) tea.Cmd {
	if m.spinning || !m.busy() {
		return cmd
	}
	m.spinning = true
	return tea.Batch(cmd, m.spin.Tick)
}

// restart drops the buffer and reads again from the start position.
func (m *Messages) restart() tea.Cmd {
	m.consumer.Stop()
	return m.startConsume(true)
}

// startConsume starts the consumer. fresh resolves the start position
// and clears the buffer; otherwise reading resumes at the next offsets.
func (m *Messages) startConsume(fresh bool) tea.Cmd {
	ctx, gen := m.consumer.Start()
	m.state, m.err = stateStarting, nil
	if fresh {
		m.buf.clear()
		m.next, m.until = nil, nil
		m.unseen = 0
		m.refresh()
	}
	m.setEmpty()
	sess, topic, part, start, follow := m.sess, m.topic.Name, m.partition, m.start, m.follow
	offsets, until := maps.Clone(m.next), maps.Clone(m.until)
	if follow {
		until = nil
	}
	return func() tea.Msg {
		msg := consumeStartedMsg{gen: gen, fresh: fresh}
		var b kafka.Kafka
		msg.err = sess.Do(ctx, func(ctx context.Context, kb kafka.Kafka) error {
			b = kb
			if !fresh {
				return nil
			}
			var err error
			msg.pos, err = kb.Resolve(ctx, topic, part, start)
			return err
		})
		if msg.err != nil {
			return msg
		}
		if fresh {
			offsets = msg.pos.Starts()
			if !follow {
				until = msg.pos.Highs()
			}
		}
		// The consumer stops with the slot (navigation, ctrl+c, a new
		// start) and when the session closes.
		cctx, cancel := context.WithCancel(ctx)
		stop := context.AfterFunc(sess.Context(), cancel)
		context.AfterFunc(cctx, func() { stop() })
		msg.recs, msg.errc = b.Consume(cctx, kafka.ConsumeSpec{Topic: topic, Offsets: offsets, Until: until, Follow: follow})
		return msg
	}
}

func (m *Messages) onStarted(msg consumeStartedMsg) tea.Cmd {
	if !m.consumer.Current(msg.gen) {
		return nil // the consumer's context is already cancelled
	}
	if msg.err != nil {
		m.consumer.Finish(msg.gen)
		m.fail(msg.err)
		return nil
	}
	if msg.fresh {
		m.next = msg.pos.Starts()
		if !m.follow {
			m.until = msg.pos.Highs()
		}
		if m.partition == kafka.AllPartitions && len(msg.pos) > 0 {
			m.topic.Partitions = len(msg.pos)
		}
	}
	m.state = stateReading
	if m.follow {
		m.state = stateFollowing
	}
	m.setEmpty()
	return readBatch(msg.gen, msg.recs, msg.errc)
}

func (m *Messages) fail(err error) {
	m.state, m.err = stateFailed, err
	m.setNote(errText(err), true)
	m.setEmpty()
}

// readBatch waits for the next record, then collects what arrives within
// BatchWindow (at most maxBatch records) so a busy topic reaches the UI
// as a few messages per second, not one per record.
func readBatch(gen int, in <-chan kafka.Record, errc <-chan error) tea.Cmd {
	return func() tea.Msg {
		msg := batchMsg{gen: gen, in: in, errc: errc}
		r, ok := <-in
		if !ok {
			msg.done, msg.err = true, <-errc
			return msg
		}
		msg.recs = append(msg.recs, r)
		var timeout <-chan time.Time
		if BatchWindow > 0 {
			t := time.NewTimer(BatchWindow)
			defer t.Stop()
			timeout = t.C
		}
		for len(msg.recs) < maxBatch {
			if timeout == nil {
				select {
				case r, ok := <-in:
					if !ok {
						msg.done, msg.err = true, <-errc
						return msg
					}
					msg.recs = append(msg.recs, r)
					continue
				default:
					return msg
				}
			}
			select {
			case r, ok := <-in:
				if !ok {
					msg.done, msg.err = true, <-errc
					return msg
				}
				msg.recs = append(msg.recs, r)
			case <-timeout:
				return msg
			}
		}
		return msg
	}
}

func (m *Messages) onBatch(msg batchMsg) tea.Cmd {
	if !m.consumer.Current(msg.gen) {
		return nil
	}
	now := m.opts.Now()
	for _, r := range msg.recs {
		e := newEntry(r, now)
		e.match = m.filter.Match(&e.rec)
		m.buf.push(e)
		if m.next == nil {
			m.next = map[int32]int64{}
		}
		m.next[r.Partition] = r.Offset + 1
	}
	var tick tea.Cmd
	if m.paused {
		m.unseen += len(msg.recs)
	} else if len(msg.recs) > 0 {
		tick = m.requestRefresh()
	}
	if !msg.done {
		return tea.Batch(tick, readBatch(msg.gen, msg.in, msg.errc))
	}
	m.consumer.Finish(msg.gen)
	switch {
	case msg.err != nil:
		m.fail(msg.err)
	case m.follow:
		// A tail only ends when stopped; f starts it again.
		m.state, m.follow = stateStopped, false
	default:
		m.state = stateEnded
	}
	if m.dirty && !m.paused {
		m.refresh()
	}
	m.setEmpty()
	return nil
}

// refreshGap bounds the share of time spent rebuilding the list while
// messages stream in.
const refreshGap = 3

// requestRefresh refreshes the list now, or defers it when the last
// refresh was recent compared with its cost.
func (m *Messages) requestRefresh() tea.Cmd {
	wait := refreshGap*m.refreshCost - time.Since(m.lastRefresh)
	if wait <= 0 {
		m.refresh()
		return nil
	}
	m.dirty = true
	if m.tickPending {
		return nil
	}
	m.tickPending = true
	return tea.Tick(wait, func(time.Time) tea.Msg { return refreshTick{} })
}

// toggleFollow turns the live tail on (resuming from the next offsets) or
// off (stopping the consumer; the buffer stays).
func (m *Messages) toggleFollow() tea.Cmd {
	if m.topic.Name == "" {
		m.setNote("no topic selected — t chooses one", false)
		return nil
	}
	m.follow = !m.follow
	if !m.follow {
		// Stop the tail (or a start still in flight, which captured the
		// old mode); the buffer stays.
		if m.consumer.Stop() {
			m.state = stateStopped
		}
		m.setEmpty()
		return nil
	}
	// Restart whatever runs (a bounded read, or a start in flight) as a
	// tail from the next offsets.
	m.until = nil
	m.consumer.Stop()
	return m.startConsume(m.next == nil)
}

func (m *Messages) togglePause() {
	m.paused = !m.paused
	if !m.paused {
		m.unseen = 0
		m.refresh()
	}
}

// --- list ---

// refresh rebuilds the list from the buffer (newest first unless the user
// sorts otherwise), keeping the selection on the first row when it was
// there (tail).
func (m *Messages) refresh() {
	start := time.Now()
	defer func() {
		m.lastRefresh = time.Now()
		m.refreshCost = m.lastRefresh.Sub(start)
		m.dirty = false
	}()
	sel := m.list.SelectedKey()
	atTop := sel == "" || sel == m.list.FirstKey()
	rows := make([]splitlist.Row, 0, m.buf.len())
	m.byKey = make(map[string]*entry, m.buf.len())
	for i := m.buf.len() - 1; i >= 0; i-- {
		e := m.buf.at(i)
		if !e.match {
			continue
		}
		m.byKey[e.key] = e
		rows = append(rows, splitlist.Row{Key: e.key, Cells: e.cells})
	}
	m.list.SetRows(rows)
	if atTop {
		m.list.Select(m.list.FirstKey())
	}
	m.setEmpty()
}

// filterChanged re-applies the filter when its text changed.
func (m *Messages) filterChanged() {
	text := m.list.FilterValue()
	if text == m.filterText {
		return
	}
	f, err := kafka.ParseFilter(text)
	if err != nil {
		m.setNote("filter: "+errText(err), true)
		return
	}
	m.filterText, m.filter = text, f
	for i := range m.buf.len() {
		e := m.buf.at(i)
		e.match = f.Match(&e.rec)
	}
	m.refresh()
}

// setEmpty sets the text shown when the list is empty.
func (m *Messages) setEmpty() {
	var s string
	switch {
	case m.topic.Name == "":
		s = "no topic selected — t chooses one (or enter on a topic in Topics)"
	case m.buf.len() > 0 && m.filterText != "":
		s = fmt.Sprintf("no messages match %q", m.filterText)
	case m.state == stateStarting:
		s = "connecting…"
	case m.state == stateFailed:
		s = "could not read messages — r retries"
	case m.state == stateFollowing:
		s = "waiting for new messages · o changes the start position"
	case m.state == stateReading:
		s = "reading…"
	case m.state == stateEnded:
		s = "no messages in this range · o changes the start position"
	default:
		s = "stopped · f follows new messages, o picks a start position"
	}
	m.list.SetEmpty(s)
}

func (m *Messages) title() string {
	if m.topic.Name == "" {
		return "messages"
	}
	parts := []string{decode.SingleLine(m.topic.Name)}
	if m.partition != kafka.AllPartitions {
		parts = append(parts, fmt.Sprintf("p%d", m.partition))
	}
	parts = append(parts, "from: "+decode.SingleLine(m.start.String()))
	state := ""
	switch m.state {
	case stateStarting:
		state = "starting…"
	case stateFollowing:
		state = "following ●"
	case stateReading:
		state = "reading…"
	case stateEnded:
		state = "end reached"
	case stateStopped:
		state = "stopped"
	case stateFailed:
		state = "error"
	}
	if m.paused {
		state = "paused ‖"
		if m.unseen > 0 {
			state += fmt.Sprintf(" +%s", commas(m.unseen))
		}
	}
	if state != "" {
		parts = append(parts, state)
	}
	count := commas(m.buf.len()) + " buffered"
	if m.filterText != "" {
		count = fmt.Sprintf("%s of %s", commas(m.list.Len()), count)
	}
	return strings.Join(append(parts, count), " · ")
}

// commas formats n with thousands separators: 1,204.
func commas(n int) string {
	s := strconv.Itoa(n)
	if n < 0 {
		return s
	}
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func (m *Messages) selected() *entry { return m.byKey[m.list.SelectedKey()] }

// --- side panel and message view ---

func (m *Messages) side(w, h int) (string, []string) {
	e := m.selected()
	if e == nil {
		return "message", nil
	}
	lines := m.messageLines(e, false)
	if len(lines) > h {
		more := len(lines) - h + 1
		lines = append(lines[:h-1], m.theme.Dim.Render(fmt.Sprintf("… %d more lines · enter shows all", more)))
	}
	return fmt.Sprintf("p%d @ %d", e.rec.Partition, e.rec.Offset), lines
}

// messageLines renders a message: time, key, headers and the decoded
// value. full adds the topic line and does not style (the message view
// wraps plain text).
func (m *Messages) messageLines(e *entry, full bool) []string {
	th := m.theme
	label := func(s string) string {
		if full {
			return components.PadRight(s, 7)
		}
		return th.Dim.Render(components.PadRight(s, 7))
	}
	group := func(s string) string {
		if full {
			return strings.ToUpper(s)
		}
		return th.Group.Render(strings.ToUpper(s))
	}
	r := &e.rec
	var lines []string
	if full {
		lines = append(lines, decode.SingleLine(fmt.Sprintf("%s · partition %d · offset %d", r.Topic, r.Partition, r.Offset)))
	}
	ts := components.Unknown
	if !r.Timestamp.IsZero() {
		ts = r.Timestamp.Local().Format("2006-01-02 15:04:05.000")
	}
	lines = append(lines, label("time")+ts)
	key := "null"
	if r.Key != nil {
		key, _ = decode.Preview(r.Key, 0)
	}
	lines = append(lines, label("key")+key)
	if len(r.Headers) > 0 {
		lines = append(lines, group("headers"))
		kw := 0
		for _, hd := range r.Headers {
			kw = max(kw, len([]rune(decode.SingleLine(hd.Key))))
		}
		kw = min(kw, 24)
		for _, hd := range r.Headers {
			v, _ := decode.Preview(hd.Value, 0)
			lines = append(lines, "  "+components.Fit(decode.SingleLine(hd.Key), kw)+"  "+v)
		}
	}
	kind := decode.Detect(r.Value)
	info := kind.String()
	if r.Value != nil {
		info += " · " + components.HumanBytes(int64(len(r.Value)))
	}
	if full {
		lines = append(lines, group("value")+" · "+info)
	} else {
		lines = append(lines, group("value")+th.Dim.Render(" · "+info))
	}
	return append(lines, decode.Pretty(r.Value)...)
}

func (m *Messages) openDetail() {
	e := m.selected()
	if e == nil {
		return
	}
	v := &textview.Model{}
	v.SetText(strings.Join(m.messageLines(e, true), "\n"))
	m.detail, m.detailKey = v, m.list.SelectedKey()
}

func (m *Messages) keyDetail(msg tea.KeyMsg) tea.Cmd {
	switch {
	case key.Matches(msg, keys.Esc):
		m.detail = nil
	case key.Matches(msg, keys.Copy):
		return m.copyValue(m.byKey[m.detailKey])
	default:
		m.detail.Update(msg)
	}
	return nil
}

func (m *Messages) detailView(w, h int) string {
	m.detail.SetSize(components.ContentWidth(w-2), h-2)
	title := "message"
	if e := m.byKey[m.detailKey]; e != nil {
		title = fmt.Sprintf("p%d @ %d", e.rec.Partition, e.rec.Offset)
	}
	if n := m.detail.Lines(); n > h-2 {
		title += fmt.Sprintf(" · lines %d–%d of %d", m.detail.Top()+1, min(m.detail.Top()+h-2, n), n)
	}
	return components.Frame(m.theme, h, components.Pane{Title: title, Lines: m.detail.View(), Width: w - 2})
}

func (m *Messages) copyValue(e *entry) tea.Cmd {
	if e == nil {
		return nil
	}
	s, ok := decode.Copyable(e.rec.Value)
	if !ok {
		m.setNote("the value is null (a tombstone): nothing to copy", false)
		return nil
	}
	return copyCmd(s)
}

// --- start position picker ---

// startKindIndex returns the picker index of a start kind.
func startKindIndex(k kafka.StartKind) int {
	for i, x := range kafka.StartKinds {
		if x == k {
			return i
		}
	}
	return 0
}

func (m *Messages) openPicker() tea.Cmd {
	if m.topic.Name == "" {
		m.setNote("no topic selected — t chooses one", false)
		return nil
	}
	opts := make([]string, len(kafka.StartKinds))
	for i, k := range kafka.StartKinds {
		opts[i] = k.String()
	}
	value := ""
	switch m.start.Kind {
	case kafka.StartNewestMinus, kafka.StartOffset:
		value = strconv.FormatInt(m.start.N, 10)
	case kafka.StartTimestamp:
		value = m.start.Label
	}
	f := form.New(m.theme, form.Options{
		Title:        "Start position · " + m.topic.Name,
		Body:         []string{"reads without a consumer group: nothing is committed"},
		Verb:         "start",
		EnterSubmits: true,
		Fields: []form.Field{
			{Label: "from", Kind: form.Choice, Options: opts, Value: opts[startKindIndex(m.start.Kind)]},
			{Label: "value"},
			{Label: "partition", Value: partitionText(m.partition), Placeholder: "all"},
		},
	})
	f.SetValue(pickValue, value)
	m.picker = &f
	m.pickerKind()
	return f.Focus()
}

func partitionText(p int32) string {
	if p == kafka.AllPartitions {
		return "all"
	}
	return strconv.Itoa(int(p))
}

// pickerKind relabels the value field for the chosen kind.
func (m *Messages) pickerKind() {
	switch kafka.StartKinds[m.picker.Choice(pickFrom)] {
	case kafka.StartNewest:
		m.picker.SetLabel(pickValue, "value", "tail: only new messages")
		m.picker.SetDisabled(pickValue, true)
	case kafka.StartOldest:
		m.picker.SetLabel(pickValue, "value", "from the start of each partition")
		m.picker.SetDisabled(pickValue, true)
	case kafka.StartNewestMinus:
		m.picker.SetLabel(pickValue, "N", "messages per partition, e.g. 100")
		m.picker.SetDisabled(pickValue, false)
	case kafka.StartOffset:
		m.picker.SetLabel(pickValue, "offset", "exact offset (needs a partition)")
		m.picker.SetDisabled(pickValue, false)
	case kafka.StartTimestamp:
		m.picker.SetLabel(pickValue, "time", "-15m, -2h, 2026-11-30 18:24")
		m.picker.SetDisabled(pickValue, false)
	}
}

func (m *Messages) pickerKey(msg tea.KeyMsg) tea.Cmd {
	res, cmd := m.picker.Update(msg)
	switch res {
	case form.Cancelled:
		m.picker = nil
		return nil
	case form.Changed:
		m.pickerKind()
		return cmd
	case form.Submitted:
		kind := kafka.StartKinds[m.picker.Choice(pickFrom)]
		start, err := kafka.ParseStart(kind, m.picker.Value(pickValue), m.opts.Now())
		if err != nil {
			m.picker.SetError(err.Error())
			return nil
		}
		part, err := m.parsePartition(m.picker.Value(pickPartition))
		if err != nil {
			m.picker.SetError(err.Error())
			return nil
		}
		if kind == kafka.StartOffset && part == kafka.AllPartitions {
			m.picker.SetError("an exact offset needs a partition")
			return nil
		}
		m.picker = nil
		m.start, m.partition = start, part
		return m.withSpinner(m.restart())
	}
	return cmd
}

// parsePartition reads "all" (or nothing) or a partition number.
func (m *Messages) parsePartition(s string) (int32, error) {
	s = strings.TrimSpace(s)
	if s == "" || strings.EqualFold(s, "all") {
		return kafka.AllPartitions, nil
	}
	n, err := strconv.ParseInt(s, 10, 32)
	if err != nil || n < 0 || m.topic.Partitions > 0 && int(n) >= m.topic.Partitions {
		if m.topic.Partitions > 0 {
			return 0, fmt.Errorf("partition: enter all or 0–%d", m.topic.Partitions-1)
		}
		return 0, errors.New("partition: enter all or a partition number")
	}
	return int32(n), nil
}

// --- partition prompt and export ---

func (m *Messages) openPartitionPrompt() tea.Cmd {
	if m.topic.Name == "" {
		m.setNote("no topic selected — t chooses one", false)
		return nil
	}
	body := "all, or a partition number"
	if n := m.topic.Partitions; n > 0 {
		body = fmt.Sprintf("all, or a partition 0–%d", n-1)
	}
	d := confirm.New(m.theme, confirm.Options{
		Kind:  confirm.Input,
		Title: "Partition filter · " + m.topic.Name,
		Body:  []string{body, "reading restarts from the start position"},
		Verb:  "apply",
		Value: partitionText(m.partition),
	})
	m.prompt, m.promptFor = &d, promptPartition
	return d.Focus()
}

func (m *Messages) openExport() tea.Cmd {
	var recs []kafka.Record
	for i := range m.buf.len() {
		if e := m.buf.at(i); e.match {
			recs = append(recs, e.rec)
		}
	}
	if len(recs) == 0 {
		m.setNote("no messages to export", false)
		return nil
	}
	what := fmt.Sprintf("%s messages of %s, oldest first.", commas(len(recs)), m.topic.Name)
	if m.filterText != "" {
		what = fmt.Sprintf("%s messages matching %q, oldest first.", commas(len(recs)), m.filterText)
	}
	d := confirm.New(m.theme, confirm.Options{
		Kind:  confirm.Input,
		Title: "Export as JSON lines",
		Body:  []string{what},
		Verb:  "export",
		Value: export.DefaultPath(m.exportDir(), m.opts.Conn.Name+"-"+m.topic.Name, "jsonl", m.opts.Now(), m.opts.Home),
		Alt:   keys.CopyExport,
	})
	m.prompt, m.promptFor, m.exportRec = &d, promptExport, recs
	return d.Focus()
}

func (m *Messages) exportDir() string {
	if m.opts.ExportDir != "" {
		return m.opts.ExportDir
	}
	if m.opts.Home != "" {
		return m.opts.Home + "/Downloads"
	}
	return "."
}

func (m *Messages) promptKey(msg tea.KeyMsg) tea.Cmd {
	res, cmd := m.prompt.Update(msg)
	switch res {
	case confirm.Confirmed:
		value, purpose, recs := m.prompt.Value(), m.promptFor, m.exportRec
		m.prompt, m.exportRec = nil, nil
		if purpose == promptExport {
			path := export.ExpandHome(strings.TrimSpace(value), m.opts.Home)
			return func() tea.Msg {
				err := export.WriteFile(path, func(w io.Writer) error { return writeJSONL(w, recs) })
				return exportDoneMsg{path: path, n: len(recs), err: err}
			}
		}
		part, err := m.parsePartition(value)
		if err != nil {
			m.setNote(err.Error(), true)
			return nil
		}
		if m.start.Kind == kafka.StartOffset && part == kafka.AllPartitions {
			m.setNote("an exact offset needs a partition — o changes the start position", true)
			return nil
		}
		m.partition = part
		return m.withSpinner(m.restart())
	case confirm.AltConfirmed:
		recs := m.exportRec
		m.prompt, m.exportRec = nil, nil
		return copyExport(recs)
	case confirm.Cancelled:
		m.prompt, m.exportRec = nil, nil
		return nil
	}
	return cmd
}

// copyExport renders recs as JSON lines off the update loop and asks the
// app to copy them: ctrl+y in the export dialog.
func copyExport(recs []kafka.Record) tea.Cmd {
	return func() tea.Msg {
		var b strings.Builder
		if err := writeJSONL(&b, recs); err != nil {
			return exportDoneMsg{err: err}
		}
		return workspace.CopyMsg{Text: b.String(), Done: fmt.Sprintf("copied %s messages as JSON lines", commas(len(recs)))}
	}
}

func (m *Messages) onExported(msg exportDoneMsg) {
	shown := decode.SingleLine(export.ShortenHome(msg.path, m.opts.Home))
	switch {
	case errors.Is(msg.err, fs.ErrExist):
		m.setNote("already exists: "+shown, true)
	case msg.err != nil:
		m.setNote("export failed: "+errText(msg.err), true)
	default:
		m.setNote(fmt.Sprintf("exported %s messages to %s", commas(msg.n), shown), false)
	}
}
