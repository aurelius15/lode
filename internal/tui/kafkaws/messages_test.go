package kafkaws

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/backend/kafka"
	"github.com/aurelius15/lode/internal/backend/kafka/kafkatest"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/tui/session"
	"github.com/aurelius15/lode/internal/tui/theme"
)

// run executes cmd and returns its messages, following batches; commands
// that block (a tail waiting for records, spinner ticks) are dropped.
func run(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	ch := make(chan tea.Msg, 1)
	go func() { ch <- cmd() }()
	select {
	case msg := <-ch:
		if b, ok := msg.(tea.BatchMsg); ok {
			var out []tea.Msg
			for _, c := range b {
				out = append(out, run(c)...)
			}
			return out
		}
		if msg == nil {
			return nil
		}
		return []tea.Msg{msg}
	case <-time.After(50 * time.Millisecond):
		return nil
	}
}

// deliver feeds msgs to m and the messages of the resulting commands.
func deliver(m *Messages, msgs []tea.Msg) {
	for _, msg := range msgs {
		deliver(m, run(m.Update(msg)))
	}
}

func runeKey(s string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }

func newTestMessages(t *testing.T) (*Messages, *kafkatest.Fake) {
	t.Helper()
	old := BatchWindow
	BatchWindow = 0 // hand batches over at once
	t.Cleanup(func() { BatchWindow = old })
	fk := kafkatest.New()
	c := config.Connection{Name: "k", Type: config.TypeKafka, Brokers: []string{"localhost:9092"}, Valid: true}
	sess := session.New(c, func(context.Context, config.Connection, time.Duration) (kafka.Kafka, error) { return fk, nil }, time.Second)
	t.Cleanup(func() { _ = sess.Close() })
	m := NewMessages(Options{Theme: theme.New(), Conn: c, BufferSize: 100, Now: func() time.Time { return kafkatest.Base }}, sess)
	m.SetTopic(kafka.Topic{Name: "orders.events", Partitions: 3})
	return m, fk
}

// Review findings: f while a read is starting restarts it in the new
// mode (instead of a consumer that does not match the title), and f after
// ctrl+c resumes the tail with one press.
func TestFollowToggleWhileStartingAndAfterCancel(t *testing.T) {
	m, fk := newTestMessages(t)
	start := m.Activate()
	if m.state != stateStarting {
		t.Fatalf("state %v", m.state)
	}
	cmd, _ := m.Key(runeKey("f")) // follow off before the start arrives
	if m.follow || m.state != stateStopped || cmd != nil {
		t.Fatalf("f while starting: follow %v state %v", m.follow, m.state)
	}
	deliver(m, run(start)) // the superseded start is dropped
	if m.state != stateStopped || !strings.Contains(m.title(), "· stopped ·") {
		t.Fatalf("stale start applied: %q", m.title())
	}

	cmd, _ = m.Key(runeKey("f"))
	deliver(m, run(cmd))
	if !m.follow || m.state != stateFollowing || !strings.Contains(m.title(), "following ●") {
		t.Fatalf("f on: follow %v %q", m.follow, m.title())
	}
	if !m.Cancel() || m.follow || m.state != stateStopped {
		t.Fatalf("ctrl+c: follow %v state %v", m.follow, m.state)
	}
	fk.Append("orders.events", 2, kafka.Record{Key: []byte("while-stopped"), Value: []byte("x"), Timestamp: kafkatest.Base})
	cmd, _ = m.Key(runeKey("f")) // one press resumes
	deliver(m, run(cmd))
	if !m.follow || m.state != stateFollowing || m.buf.len() != 1 || string(m.buf.at(0).rec.Key) != "while-stopped" {
		t.Fatalf("f after ctrl+c: follow %v state %v buffered %d", m.follow, m.state, m.buf.len())
	}
	m.Deactivate()
}
