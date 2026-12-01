package kafkaws

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/backend/kafka"
)

// M7 follow-up: t in the Messages tab chooses the topic. Without a list
// from the Topics tab the picker reads one from the backend; choosing a
// topic starts reading it from newest, following; esc goes back.
func TestTopicPickerFromBackend(t *testing.T) {
	m, fk := newTestMessages(t)
	deliver(m, run(m.Activate()))
	if m.state != stateFollowing {
		t.Fatalf("state %v", m.state)
	}
	cmd, _ := m.Key(runeKey("t"))
	if m.topicPick == nil || !m.topicPick.slot.Busy || !strings.Contains(m.View(120, 20), "choose a topic") {
		t.Fatalf("picker not loading:\n%s", m.View(120, 20))
	}
	if s, _ := m.Status(); !strings.Contains(s, "loading topics") {
		t.Fatalf("status %q", s)
	}
	deliver(m, run(cmd))
	if fk.Calls("Topics") != 1 || m.topicPick.list.Total() != 4 || m.topicPick.list.SelectedKey() != "orders.events" {
		t.Fatalf("picker: %d calls, %d topics, selected %q", fk.Calls("Topics"), m.topicPick.list.Total(), m.topicPick.list.SelectedKey())
	}
	if v := m.View(120, 20); !strings.Contains(v, "choose a topic · 4") || !strings.Contains(v, "reading now") {
		t.Fatalf("view:\n%s", v)
	}

	// esc goes back to the messages, still reading the same topic.
	m.Key(tea.KeyMsg{Type: tea.KeyEsc})
	if m.topicPick != nil || m.topic.Name != "orders.events" || m.state != stateFollowing {
		t.Fatalf("esc: picker %v topic %q state %v", m.topicPick != nil, m.topic.Name, m.state)
	}

	// Filter, then choose another topic.
	cmd, _ = m.Key(runeKey("t"))
	deliver(m, run(cmd))
	for _, k := range []tea.KeyMsg{runeKey("/"), runeKey("p"), runeKey("a"), runeKey("y"), {Type: tea.KeyEnter}} {
		m.Key(k)
	}
	if m.topicPick.list.Len() != 1 || m.topicPick.list.SelectedKey() != "payments.events" {
		t.Fatalf("filter: %d shown, selected %q", m.topicPick.list.Len(), m.topicPick.list.SelectedKey())
	}
	cmd, _ = m.Key(tea.KeyMsg{Type: tea.KeyEnter})
	deliver(m, run(cmd))
	if m.topicPick != nil || m.topic.Name != "payments.events" || m.state != stateFollowing || m.start != kafka.Newest ||
		!strings.Contains(m.title(), "payments.events · from: newest · following ●") {
		t.Fatalf("chosen: topic %q state %v title %q", m.topic.Name, m.state, m.title())
	}
	m.Deactivate()
}

// The picker takes the Topics tab's list when it has one (no request),
// and starts the first read when no topic was chosen yet.
func TestTopicPickerKnownTopics(t *testing.T) {
	m, fk := newTestMessages(t)
	m.SetTopic(kafka.Topic{})
	m.knownTopics = func() ([]kafka.Topic, bool) {
		return []kafka.Topic{{Name: "users.cdc", Partitions: 3}, {Name: "orders.events", Partitions: 3}}, true
	}
	m.Activate()
	if v := m.View(120, 20); !strings.Contains(v, "t chooses one") {
		t.Fatalf("empty tab:\n%s", v)
	}
	if cmd, _ := m.Key(runeKey("t")); cmd != nil || m.topicPick == nil || m.topicPick.list.Total() != 2 || fk.Calls("Topics") != 0 {
		t.Fatalf("picker from the Topics tab: calls %d", fk.Calls("Topics"))
	}
	if m.Capturing() {
		t.Fatal("the picker captures keys while not filtering")
	}
	m.Key(runeKey("j"))
	cmd, _ := m.Key(tea.KeyMsg{Type: tea.KeyEnter})
	deliver(m, run(cmd))
	if m.topic.Name != "users.cdc" || m.state != stateFollowing {
		t.Fatalf("topic %q state %v", m.topic.Name, m.state)
	}
	m.Deactivate()
}
