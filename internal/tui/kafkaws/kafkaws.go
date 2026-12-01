// Package kafkaws is the Kafka workspace (SPEC §6.6): the Topics,
// Messages, Groups and Brokers tabs, the produce form and the offset reset
// wizard.
// The tabs share one lazily opened backend and depend only on the
// kafka.Kafka interface. Browsing never joins a consumer group (see
// package kafka); only the reset wizard commits offsets.
package kafkaws

import (
	"errors"
	"log/slog"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/backend/kafka"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/handoff"
	"github.com/aurelius15/lode/internal/tui/session"
	"github.com/aurelius15/lode/internal/tui/theme"
	"github.com/aurelius15/lode/internal/tui/workspace"
)

// OpenFunc opens a Kafka backend for a connection, resolving its
// password; timeout bounds requests. It runs inside a tea.Cmd.
type OpenFunc = session.OpenFunc[kafka.Kafka]

// Session holds a Kafka workspace's lazily opened backend.
type Session = session.Session[kafka.Kafka]

// DetailDelay debounces side-panel requests while the selection moves.
// Tests that run commands synchronously set it to 0.
var DetailDelay = 120 * time.Millisecond

// BatchWindow is how long the Messages tab collects records after the
// first one before handing a batch to the UI, so a busy topic cannot
// flood the program. 0 hands over what is available at once (tests).
var BatchWindow = 100 * time.Millisecond

// maxBatch caps the records of one batch.
const maxBatch = 1000

// Options configures the Kafka workspace.
type Options struct {
	Theme *theme.Theme
	Conn  config.Connection
	// Open opens the backend (resolving the password); called lazily.
	Open OpenFunc
	// Timeout bounds every request (defaults.timeout) except consuming.
	Timeout time.Duration
	// BufferSize is the Messages tab's ring buffer (defaults.kafka_buffer).
	BufferSize int
	// Refresh is the Groups and Brokers tabs' auto-refresh interval
	// (defaults.refresh).
	Refresh time.Duration
	// ExportDir is where exports go by default (~/Downloads).
	ExportDir string
	// Home expands ~ in export paths and shortens shown paths.
	Home string
	// Now is the clock (time column, export file names); time.Now when
	// nil.
	Now func() time.Time
	// Log receives debug events (connection name and action only, never
	// secrets). Nil discards them.
	Log *slog.Logger
}

// New returns the Kafka workspace tabs — Topics, Messages, Groups and
// Brokers — and the closer of the shared backend.
func New(o Options) ([]workspace.Tab, workspace.Closer) {
	if o.BufferSize <= 0 {
		o.BufferSize = config.DefaultKafkaBuffer
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Refresh <= 0 {
		o.Refresh = config.DefaultRefresh
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	sess := session.New(o.Conn, o.Open, o.Timeout)
	msgs := NewMessages(o, sess)
	topics := NewTopics(o, sess, msgs)
	msgs.onProduced = topics.produced
	return []workspace.Tab{
		topics,
		msgs,
		NewGroups(o, sess),
		NewBrokers(o, sess),
	}, sess.Close
}

// messagesTab is the index of the Messages tab.
const messagesTab = 1

// errText is the one-line form of an error for the status bar.
func errText(err error) string {
	s, _, _ := strings.Cut(err.Error(), "\n")
	return decode.SingleLine(s)
}

// errCancelled marks loads the user cancelled.
var errCancelled = errors.New("cancelled — r retries")

// kcatCmd asks the app to hand the terminal to kcat on a topic, partition
// and start position (SPEC §6.7).
func kcatCmd(topic string, partition int32, start kafka.Start) tea.Cmd {
	spec := handoff.KcatSpec{Topic: topic, Partition: partition, Start: start}
	return func() tea.Msg { return workspace.HandoffMsg{Kcat: &spec} }
}

func copyCmd(s string) tea.Cmd {
	return func() tea.Msg { return workspace.CopyMsg{Text: s} }
}

// readOnlyNote explains why producing is refused (SPEC §7.1).
const readOnlyNote = "read-only connection: producing is disabled (set readonly: false to allow it)"
