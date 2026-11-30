package kafkaws

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/backend/kafka"
	"github.com/aurelius15/lode/internal/tui/components/form"
	"github.com/aurelius15/lode/internal/tui/theme"
)

// Produce form fields.
const (
	fieldKey = iota
	fieldValue
	fieldHeaders
	fieldPartition
)

// producedMsg is the result of a produce request.
type producedMsg struct {
	gen int
	res kafka.Produced
	rec kafka.ProduceRecord
	err error
}

// producer is the produce form (SPEC §6.6) of one tab. It stays open after
// sending so several records can be sent; esc closes it.
type producer struct {
	theme    *theme.Theme
	sess     *Session
	readOnly bool

	form       *form.Model
	topic      string
	partitions int // 0 when unknown

	sending bool
	gen     int
	cancel  context.CancelFunc
}

func newProducer(t *theme.Theme, sess *Session, readOnly bool) *producer {
	return &producer{theme: t, sess: sess, readOnly: readOnly}
}

// open shows the form for topic, or returns why it cannot.
func (p *producer) open(topic string, partitions int) (tea.Cmd, error) {
	if p.readOnly {
		return nil, errors.New(readOnlyNote)
	}
	if topic == "" {
		return nil, errors.New("no topic selected")
	}
	part := "default partitioner"
	if partitions > 0 {
		part = fmt.Sprintf("0–%d, empty = by key", partitions-1)
	}
	f := form.New(p.theme, form.Options{
		Title: "Produce to " + topic,
		Body:  []string{"headers: one key=value per line"},
		Verb:  "send",
		Fields: []form.Field{
			{Label: "key", Placeholder: "none"},
			{Label: "value", Kind: form.Multiline, Lines: 6, Placeholder: "message text or JSON"},
			{Label: "headers", Kind: form.Multiline, Lines: 3, Placeholder: "trace-id=9f2c"},
			{Label: "partition", Placeholder: part},
		},
	})
	p.form, p.topic, p.partitions = &f, topic, partitions
	return f.Focus(), nil
}

// isOpen reports whether the form is shown.
func (p *producer) isOpen() bool { return p.form != nil }

// key handles a key while the form is open.
func (p *producer) key(msg tea.KeyMsg) tea.Cmd {
	res, cmd := p.form.Update(msg)
	switch res {
	case form.Cancelled:
		p.close()
		return nil
	case form.Submitted:
		return p.send()
	}
	return cmd
}

// update forwards non-key messages (cursor blinks) to the form.
func (p *producer) update(msg tea.Msg) tea.Cmd {
	if p.form == nil {
		return nil
	}
	_, cmd := p.form.Update(msg)
	return cmd
}

func (p *producer) close() {
	p.form = nil
	// A send in flight still reports to the status bar.
}

// record builds the record from the form, validating headers and the
// partition. An empty key is no key; an empty value is an empty (not
// null) value.
func (p *producer) record() (kafka.ProduceRecord, error) {
	rec := kafka.ProduceRecord{Topic: p.topic, Partition: kafka.AllPartitions, Value: []byte(p.form.Value(fieldValue))}
	if k := p.form.Value(fieldKey); k != "" {
		rec.Key = []byte(k)
	}
	hs, err := parseHeaders(p.form.Value(fieldHeaders))
	if err != nil {
		return rec, err
	}
	rec.Headers = hs
	if s := strings.TrimSpace(p.form.Value(fieldPartition)); s != "" {
		n, err := strconv.ParseInt(s, 10, 32)
		if err != nil || n < 0 || p.partitions > 0 && int(n) >= p.partitions {
			if p.partitions > 0 {
				return rec, fmt.Errorf("partition: enter 0–%d or leave it empty", p.partitions-1)
			}
			return rec, errors.New("partition: enter a partition number or leave it empty")
		}
		rec.Partition = int32(n)
	}
	return rec, nil
}

// parseHeaders reads one key=value header per line; blank lines are
// skipped, the value is everything after the first =.
func parseHeaders(s string) ([]kafka.Header, error) {
	var out []kafka.Header
	for i, line := range strings.Split(s, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return nil, fmt.Errorf("headers line %d: want key=value", i+1)
		}
		out = append(out, kafka.Header{Key: k, Value: []byte(v)})
	}
	return out, nil
}

func (p *producer) send() tea.Cmd {
	if p.sending {
		return nil
	}
	rec, err := p.record()
	if err != nil {
		p.form.SetError(err.Error())
		return nil
	}
	p.sending = true
	p.gen++
	gen, sess := p.gen, p.sess
	ctx, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	p.form.SetNote("sending…")
	return func() tea.Msg {
		defer cancel()
		msg := producedMsg{gen: gen, rec: rec}
		msg.err = sess.Do(ctx, func(ctx context.Context, b kafka.Kafka) error {
			var err error
			msg.res, err = b.Produce(ctx, rec)
			return err
		})
		return msg
	}
}

// done applies a produce result and returns the status-bar note.
func (p *producer) done(msg producedMsg) (string, bool) {
	if msg.gen != p.gen || !p.sending {
		return "", false
	}
	p.sending, p.cancel = false, nil
	if msg.err != nil {
		text := "send failed: " + errText(msg.err)
		if errors.Is(msg.err, context.Canceled) {
			text = "send cancelled (the record may still have been written)"
		}
		if p.form != nil {
			p.form.SetError(text)
		}
		return text, true
	}
	text := fmt.Sprintf("sent to %s p%d @ %d", msg.rec.Topic, msg.res.Partition, msg.res.Offset)
	if p.form != nil {
		p.form.SetNote(text)
	}
	return text, false
}

// stop cancels a send in flight (ctrl+c) and reports whether there was
// one.
func (p *producer) stop() bool {
	if !p.sending || p.cancel == nil {
		return false
	}
	p.cancel()
	return true
}

// over draws the form over base.
func (p *producer) over(base string, w, h int) string {
	return p.form.Over(base, w, h)
}
