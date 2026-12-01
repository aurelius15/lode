package kafkaws

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/backend/kafka"
	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/components/splitlist"
	"github.com/aurelius15/lode/internal/tui/keys"
	"github.com/aurelius15/lode/internal/tui/session"
	"github.com/aurelius15/lode/internal/tui/theme"
)

// keyTopic opens the Messages tab's topic picker.
var keyTopic = key.NewBinding(key.WithKeys("t"))

// topicListMsg is the topic picker's list, read from the backend when the
// Topics tab has none loaded.
type topicListMsg struct {
	gen    int
	topics []kafka.Topic
	err    error
}

// topicPicker chooses the Messages tab's topic (`t`): a filterable list of
// the topics the Topics tab shows (read from the backend when that tab
// has not loaded them).
type topicPicker struct {
	theme   *theme.Theme
	current string // the topic being read
	list    splitlist.Model
	topics  map[string]kafka.Topic
	slot    session.Slot
	err     error
}

// Columns of the topic picker.
const (
	pickColName = iota
	pickColParts
	pickColMessages
)

func newTopicPicker(th *theme.Theme, current string) *topicPicker {
	list := splitlist.New(th, []splitlist.Column{
		{Title: "name", Flex: true},
		{Title: "parts", Right: true},
		{Title: "messages≈", Right: true},
	})
	list.SetSort(pickColName, false)
	list.SetEmpty("loading topics…")
	return &topicPicker{theme: th, current: current, list: list, topics: map[string]kafka.Topic{}}
}

// set fills the list and selects the topic being read.
func (p *topicPicker) set(topics []kafka.Topic) {
	topics = slices.Clone(topics)
	slices.SortFunc(topics, func(a, b kafka.Topic) int { return cmp.Compare(a.Name, b.Name) })
	p.topics = make(map[string]kafka.Topic, len(topics))
	rows := make([]splitlist.Row, 0, len(topics))
	for _, tp := range topics {
		p.topics[tp.Name] = tp
		rows = append(rows, splitlist.Row{Key: tp.Name, Cells: []splitlist.Cell{
			{Text: tp.Name, Sort: tp.Name, Dim: tp.Internal || tp.Err != nil},
			intCell(int64(tp.Partitions), tp.Err == nil),
			countCell(tp.Messages),
		}})
	}
	p.list.SetEmpty("no topics")
	p.list.SetRows(rows)
	if _, ok := p.topics[p.current]; ok {
		p.list.Select(p.current)
	}
}

// load reads the topic list from the backend.
func (p *topicPicker) load(sess *Session) tea.Cmd {
	ctx, gen := p.slot.Start()
	p.err = nil
	p.list.SetEmpty("loading topics…")
	return func() tea.Msg {
		msg := topicListMsg{gen: gen}
		msg.err = sess.Do(ctx, func(ctx context.Context, b kafka.Kafka) error {
			var err error
			msg.topics, err = b.Topics(ctx, false)
			return err
		})
		return msg
	}
}

// loaded applies a list read from the backend.
func (p *topicPicker) loaded(msg topicListMsg) {
	if !p.slot.Finish(msg.gen) {
		return
	}
	if msg.err != nil {
		p.err = msg.err
		p.list.SetEmpty("could not load topics — r retries")
		return
	}
	p.set(msg.topics)
}

// selected returns the highlighted topic.
func (p *topicPicker) selected() (kafka.Topic, bool) {
	tp, ok := p.topics[p.list.SelectedKey()]
	return tp, ok
}

func (p *topicPicker) title() string {
	n := p.list.Total()
	switch {
	case p.slot.Busy && n == 0:
		return "choose a topic"
	case p.list.Len() != n:
		return fmt.Sprintf("choose a topic · %d of %d", p.list.Len(), n)
	}
	return fmt.Sprintf("choose a topic · %d", n)
}

func (p *topicPicker) view(w, h int) string {
	p.list.SetSize(w, h)
	return p.list.View(p.title(), p.side)
}

// side summarises the highlighted topic.
func (p *topicPicker) side(w, _ int) (string, []string) {
	th := p.theme
	tp, ok := p.selected()
	if !ok {
		return "topic", nil
	}
	if tp.Err != nil {
		return decode.SingleLine(tp.Name), []string{th.Error.Render(components.Fit(errText(tp.Err), w))}
	}
	lines := []string{
		fmt.Sprintf("partitions %d · RF %d", tp.Partitions, tp.Replication),
		"messages≈ " + countCell(tp.Messages).Text,
		"retention " + retentionText(tp),
	}
	if tp.Internal {
		lines = append(lines, th.Dim.Render("internal topic"))
	}
	if tp.Name == p.current {
		lines = append(lines, "", th.Accent.Render("● reading now"))
	} else {
		lines = append(lines, "", th.Dim.Render("enter reads it from newest, following"))
	}
	return decode.SingleLine(tp.Name), lines
}

// --- Messages tab integration ---

// openTopicPicker shows the topic picker with the Topics tab's list, or
// loads the list when that tab has none.
func (m *Messages) openTopicPicker() tea.Cmd {
	p := newTopicPicker(m.theme, m.topic.Name)
	m.topicPick = p
	if m.knownTopics != nil {
		if topics, ok := m.knownTopics(); ok {
			p.set(topics)
			return nil
		}
	}
	return m.withSpinner(p.load(m.sess))
}

// topicPickKey handles a key while the topic picker is open.
func (m *Messages) topicPickKey(msg tea.KeyMsg) tea.Cmd {
	p := m.topicPick
	if !p.list.Filtering() {
		switch {
		case key.Matches(msg, keys.Esc):
			if p.list.FilterValue() != "" {
				break // the list clears its filter
			}
			p.slot.Stop()
			m.topicPick = nil
			return nil
		case key.Matches(msg, keys.Enter):
			tp, ok := p.selected()
			if !ok {
				return nil
			}
			p.slot.Stop()
			m.topicPick = nil
			return m.chooseTopic(tp)
		case key.Matches(msg, keys.Refresh):
			return m.withSpinner(p.load(m.sess))
		}
	}
	cmd, _ := p.list.Update(msg)
	return cmd
}

// chooseTopic starts reading tp from newest, following, as enter on the
// Topics tab does; choosing the topic being read keeps reading it.
func (m *Messages) chooseTopic(tp kafka.Topic) tea.Cmd {
	m.SetTopic(tp)
	if m.active && m.state == stateIdle {
		return m.withSpinner(m.startConsume(true))
	}
	return nil
}

// topicPickStatus is the status-bar text while the picker is open.
func (m *Messages) topicPickStatus() (string, bool) {
	p := m.topicPick
	switch {
	case p.slot.Busy:
		return fmt.Sprintf("%s loading topics… %s", m.spin.View(), p.slot.Elapsed().Round(100*time.Millisecond)), false
	case p.err != nil:
		return errText(p.err), true
	}
	return "", false
}

func topicPickHints(p *topicPicker) []components.Hint {
	if p.list.Filtering() {
		return []components.Hint{{Key: "enter", Desc: "apply"}, {Key: "esc", Desc: "clear"}, {Key: "↑↓", Desc: "move"}}
	}
	return []components.Hint{{Key: "enter", Desc: "read"}, {Key: "/", Desc: "filter"}, {Key: "r", Desc: "reload"}, {Key: "esc", Desc: "back"}}
}

func topicPickHelp() components.HelpSection {
	return components.HelpSection{Title: "Choose a topic", Keys: []components.Hint{
		{Key: "enter", Desc: "read the topic (newest, following)"},
		{Key: "/", Desc: "filter (esc clears)"},
		{Key: "↑↓ pgup pgdn g G", Desc: "move"},
		{Key: "< > / S", Desc: "sort column / direction"},
		{Key: "r", Desc: "reload the topics"},
		{Key: "esc", Desc: "back to the messages"},
	}}
}
