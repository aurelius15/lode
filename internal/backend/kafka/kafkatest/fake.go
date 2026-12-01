// Package kafkatest provides an in-memory kafka.Kafka with fixed sample
// data for UI tests.
package kafkatest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/aurelius15/lode/internal/backend/kafka"
)

// Base is the timestamp of the newest sample record.
var Base = time.Date(2026, 11, 30, 18, 24, 51, 0, time.UTC)

// Fake is an in-memory Kafka backend. Every method honours ctx and Delay;
// Err, when set, fails every call. It is safe for concurrent use.
type Fake struct {
	mu      sync.Mutex
	changed chan struct{} // closed and replaced when records are added

	topics  []kafka.Topic
	details map[string]*kafka.TopicDetail
	records map[string][][]kafka.Record // topic → partition → records
	groups  []*fakeGroup

	// Err makes every call fail with it.
	Err error
	// Delay is added to every call (cancelled by ctx).
	Delay time.Duration

	clusterEdit func(*kafka.ClusterInfo) // see SetCluster

	calls    map[string]int
	produced []kafka.ProduceRecord
	closed   bool
	active   int // running consumers
}

var _ kafka.Kafka = (*Fake)(nil)

// New returns a fake with the sample topics: orders.events (3 partitions,
// JSON values, keys, headers, one under-replicated partition),
// payments.events, users.cdc (compacted), users.audit (binary values) and the
// internal __consumer_offsets and _schemas; and the consumer groups of
// sampleGroups.
func New() *Fake {
	f := &Fake{
		changed: make(chan struct{}),
		details: map[string]*kafka.TopicDetail{},
		records: map[string][][]kafka.Record{},
		calls:   map[string]int{},
		groups:  sampleGroups(),
	}
	f.addTopic("orders.events", 3, 3, 604800000, "delete", nil)
	f.addTopic("payments.events", 6, 3, 604800000, "delete", []kafka.Config{{Name: "min.insync.replicas", Value: "2", Source: "topic"}})
	f.addTopic("users.cdc", 3, 3, 604800000, "compact", []kafka.Config{{Name: "cleanup.policy", Value: "compact", Source: "topic"}})
	f.addTopic("users.audit", 1, 1, kafka.RetentionInfinite, "delete", []kafka.Config{{Name: "retention.ms", Value: "-1", Source: "topic"}})
	f.addTopic("__consumer_offsets", 50, 3, 604800000, "compact", nil)
	f.addTopic("_schemas", 1, 3, kafka.RetentionInfinite, "compact", nil)
	// One under-replicated partition for the side panel.
	f.details["orders.events"].Partitions[1].ISR = []int32{2}

	types := []string{"created", "paid", "shipped"}
	for i := range 12 {
		p := int32(i % 3)
		rec := kafka.Record{
			Key:       fmt.Appendf(nil, "order-%d", 88200+i),
			Value:     fmt.Appendf(nil, `{"type":%q,"order":%d,"amount":%d.90}`, types[i%3], 88200+i, 100+i),
			Timestamp: Base.Add(-time.Duration(11-i) * time.Second),
			Headers:   []kafka.Header{{Key: "trace-id", Value: fmt.Appendf(nil, "9f2c%04x", i)}},
		}
		f.appendLocked("orders.events", p, rec)
	}
	for i := range 4 {
		f.appendLocked("payments.events", int32(i%6), kafka.Record{
			Key:       fmt.Appendf(nil, "pay-%d", i),
			Value:     fmt.Appendf(nil, "payment %d settled", i),
			Timestamp: Base.Add(-time.Duration(30-i) * time.Minute),
		})
	}
	f.appendLocked("users.cdc", 0, kafka.Record{Key: []byte("user-1"), Value: nil, Timestamp: Base.Add(-time.Hour)})
	f.appendLocked("users.audit", 0, kafka.Record{Value: []byte{0xde, 0xad, 0xbe, 0xef, 0x00, 0x01}, Timestamp: Base.Add(-2 * time.Hour)})
	return f
}

func (f *Fake) addTopic(name string, parts, rf int, retention int64, cleanup string, configs []kafka.Config) {
	t := kafka.Topic{
		Name: name, Internal: kafka.IsInternal(name, name == "__consumer_offsets"),
		Partitions: parts, Replication: rf, RetentionMs: retention, RetentionKnown: true, Cleanup: cleanup,
	}
	d := &kafka.TopicDetail{Topic: t, Configs: configs}
	for p := range parts {
		var replicas []int32
		for r := range rf {
			replicas = append(replicas, int32((p+r)%3+1))
		}
		d.Partitions = append(d.Partitions, kafka.Partition{ID: int32(p), Leader: replicas[0], Replicas: replicas, ISR: slices.Clone(replicas)})
	}
	f.topics = append(f.topics, t)
	f.details[name] = d
	f.records[name] = make([][]kafka.Record, parts)
}

// appendLocked adds a record (offsets are assigned) and wakes consumers.
func (f *Fake) appendLocked(topic string, p int32, r kafka.Record) kafka.Record {
	parts := f.records[topic]
	r.Topic, r.Partition, r.Offset = topic, p, int64(len(parts[p]))
	parts[p] = append(parts[p], r)
	close(f.changed)
	f.changed = make(chan struct{})
	return r
}

// Append adds records to a topic partition as if another client produced
// them; following consumers receive them.
func (f *Fake) Append(topic string, p int32, recs ...kafka.Record) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range recs {
		f.appendLocked(topic, p, r)
	}
}

// SetErr sets Err safely while requests may run.
func (f *Fake) SetErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Err = err
}

// SetDelay sets Delay safely while requests may run.
func (f *Fake) SetDelay(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Delay = d
}

// Calls returns how often a method was called.
func (f *Fake) Calls(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[method]
}

// Produced returns the records produced so far.
func (f *Fake) Produced() []kafka.ProduceRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.produced)
}

// Consumers returns how many consumers are running.
func (f *Fake) Consumers() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.active
}

// Closed reports whether Close was called.
func (f *Fake) Closed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

func (f *Fake) begin(ctx context.Context, method string) error {
	f.mu.Lock()
	f.calls[method]++
	err, delay, closed := f.Err, f.Delay, f.closed
	f.mu.Unlock()
	if closed {
		return errors.New("kafkatest: closed")
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err != nil {
		return err
	}
	return ctx.Err()
}

// Topics implements kafka.Browser.
func (f *Fake) Topics(ctx context.Context, includeInternal bool) ([]kafka.Topic, error) {
	if err := f.begin(ctx, "Topics"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []kafka.Topic
	for _, t := range f.topics {
		if t.Internal && !includeInternal {
			continue
		}
		t.Messages = 0
		for _, recs := range f.records[t.Name] {
			t.Messages += int64(len(recs))
		}
		out = append(out, t)
	}
	return out, nil
}

// TopicDetail implements kafka.Browser.
func (f *Fake) TopicDetail(ctx context.Context, name string) (*kafka.TopicDetail, error) {
	if err := f.begin(ctx, "TopicDetail"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.details[name]
	if !ok {
		return nil, fmt.Errorf("%w: %s", kafka.ErrTopicNotFound, name)
	}
	cp := *d
	cp.Partitions = slices.Clone(d.Partitions)
	cp.Messages = 0
	for i := range cp.Partitions {
		n := int64(len(f.records[name][i]))
		cp.Partitions[i].Low, cp.Partitions[i].High = 0, n
		cp.Messages += n
	}
	return &cp, nil
}

// Resolve implements kafka.Browser.
func (f *Fake) Resolve(ctx context.Context, topic string, partition int32, start kafka.Start) (kafka.Positions, error) {
	if err := f.begin(ctx, "Resolve"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	parts, ok := f.records[topic]
	if !ok {
		return nil, fmt.Errorf("%w: %s", kafka.ErrTopicNotFound, topic)
	}
	ids := make([]int32, 0, len(parts))
	for p := range parts {
		ids = append(ids, int32(p))
	}
	if partition != kafka.AllPartitions {
		if int(partition) >= len(parts) || partition < 0 {
			return nil, fmt.Errorf("topic %s has no partition %d", topic, partition)
		}
		ids = []int32{partition}
	} else if start.Kind == kafka.StartOffset {
		return nil, errors.New("an exact offset needs a partition")
	}
	pos := kafka.Positions{}
	for _, p := range ids {
		recs := parts[p]
		hi := int64(len(recs))
		r := kafka.Range{Low: 0, High: hi}
		switch start.Kind {
		case kafka.StartNewest:
			r.Start = hi
		case kafka.StartNewestMinus:
			r.Start = hi - start.N
		case kafka.StartOldest:
			r.Start = 0
		case kafka.StartOffset:
			r.Start = start.N
		case kafka.StartTimestamp:
			r.Start = hi
			for _, rec := range recs {
				if !rec.Timestamp.Before(start.Time) {
					r.Start = rec.Offset
					break
				}
			}
		}
		r.Start = min(max(r.Start, 0), hi)
		pos[p] = r
	}
	return pos, nil
}

// Consume implements kafka.Browser with the real backend's semantics: it
// delivers the stored records from the requested offsets and, with
// Follow, waits for Append; without Follow it stops at the end (or Until).
func (f *Fake) Consume(ctx context.Context, spec kafka.ConsumeSpec) (<-chan kafka.Record, <-chan error) {
	out := make(chan kafka.Record, 64)
	errc := make(chan error, 1)
	f.mu.Lock()
	f.active++
	f.mu.Unlock()
	go func() {
		defer func() {
			f.mu.Lock()
			f.active--
			f.mu.Unlock()
			close(errc)
			close(out)
		}()
		if err := f.consume(ctx, spec, out); err != nil && ctx.Err() == nil {
			errc <- err
		}
	}()
	return out, errc
}

func (f *Fake) consume(ctx context.Context, spec kafka.ConsumeSpec, out chan<- kafka.Record) error {
	if err := f.begin(ctx, "Consume"); err != nil {
		return err
	}
	next, until := spec.Offsets, spec.Until
	if next == nil {
		pos, err := f.Resolve(ctx, spec.Topic, spec.Partition, spec.Start)
		if err != nil {
			return err
		}
		next = pos.Starts()
		if !spec.Follow && until == nil {
			until = pos.Highs()
		}
	}
	next = maps.Clone(next)
	if !spec.Follow && until == nil {
		// Like the real backend: without Follow, read to the current end.
		f.mu.Lock()
		until = map[int32]int64{}
		for p := range next {
			if int(p) < len(f.records[spec.Topic]) {
				until[p] = int64(len(f.records[spec.Topic][p]))
			}
		}
		f.mu.Unlock()
	}
	for {
		f.mu.Lock()
		var batch []kafka.Record
		parts := f.records[spec.Topic]
		pending := false
		for p := range len(parts) {
			o, ok := next[int32(p)]
			if !ok {
				continue
			}
			end := int64(len(parts[p]))
			if until != nil {
				u, ok := until[int32(p)]
				if !ok {
					continue
				}
				end = min(end, u)
				if o < u {
					pending = true
				}
			}
			for ; o < end; o++ {
				batch = append(batch, parts[p][o])
			}
			next[int32(p)] = o
		}
		changed := f.changed
		f.mu.Unlock()
		for _, r := range batch {
			select {
			case out <- r:
			case <-ctx.Done():
				return nil
			}
		}
		if until != nil {
			done := true
			for p, u := range until {
				if next[p] < u {
					done = false
				}
			}
			if done || !pending {
				return nil
			}
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return nil
		}
	}
}

// Produce implements kafka.Browser: explicit partitions are honoured,
// otherwise records go to partition 0.
func (f *Fake) Produce(ctx context.Context, rec kafka.ProduceRecord) (kafka.Produced, error) {
	if err := f.begin(ctx, "Produce"); err != nil {
		return kafka.Produced{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	parts, ok := f.records[rec.Topic]
	if !ok {
		return kafka.Produced{}, fmt.Errorf("%w: %s", kafka.ErrTopicNotFound, rec.Topic)
	}
	p := rec.Partition
	if p == kafka.AllPartitions {
		p = 0
	}
	if int(p) >= len(parts) || p < 0 {
		return kafka.Produced{}, fmt.Errorf("topic %s has no partition %d", rec.Topic, p)
	}
	f.produced = append(f.produced, rec)
	r := f.appendLocked(rec.Topic, p, kafka.Record{Key: rec.Key, Value: rec.Value, Headers: rec.Headers, Timestamp: Base.Add(time.Minute)})
	return kafka.Produced{Partition: r.Partition, Offset: r.Offset, Timestamp: r.Timestamp}, nil
}

// Close implements kafka.Kafka.
func (f *Fake) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}
