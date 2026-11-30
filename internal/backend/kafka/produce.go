package kafka

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
)

// Produce implements Browser. It refuses on read-only connections, checks
// an explicit partition against the topic's metadata and waits for the
// broker's acknowledgement (all in-sync replicas, idempotent).
func (c *Client) Produce(ctx context.Context, rec ProduceRecord) (Produced, error) {
	if c.readOnly {
		return Produced{}, ErrReadOnly
	}
	tds, err := c.adm.ListTopicsWithInternal(ctx, rec.Topic)
	if err != nil {
		return Produced{}, err
	}
	td, ok := tds[rec.Topic]
	switch {
	case !ok || errors.Is(td.Err, kerr.UnknownTopicOrPartition):
		// Producing to a missing topic could auto-create it.
		return Produced{}, fmt.Errorf("%w: %s", ErrTopicNotFound, rec.Topic)
	case td.Err != nil:
		return Produced{}, td.Err
	}
	if rec.Partition != AllPartitions && !slices.Contains(td.Partitions.Numbers(), rec.Partition) {
		return Produced{}, fmt.Errorf("topic %s has no partition %d (0–%d)", rec.Topic, rec.Partition, len(td.Partitions)-1)
	}

	r := &kgo.Record{Topic: rec.Topic, Key: rec.Key, Value: rec.Value, Context: ctx}
	for _, h := range rec.Headers {
		r.Headers = append(r.Headers, kgo.RecordHeader{Key: h.Key, Value: h.Value})
	}
	if rec.Partition != AllPartitions {
		r.Context = context.WithValue(ctx, partitionKey{}, rec.Partition)
	}
	if err := c.cl.ProduceSync(ctx, r).FirstErr(); err != nil {
		return Produced{}, err
	}
	return Produced{Partition: r.Partition, Offset: r.Offset, Timestamp: r.Timestamp}, nil
}

// partitionKey marks a record's context with an explicit partition.
type partitionKey struct{}

func explicitPartition(r *kgo.Record) (int32, bool) {
	if r.Context == nil {
		return 0, false
	}
	p, ok := r.Context.Value(partitionKey{}).(int32)
	return p, ok
}

// partitioner honours an explicit partition and otherwise behaves like the
// Java client's default: murmur2 of the key, sticky for records without
// a key.
type partitioner struct{ def kgo.Partitioner }

func newPartitioner() kgo.Partitioner {
	return partitioner{def: kgo.StickyKeyPartitioner(nil)}
}

func (p partitioner) ForTopic(topic string) kgo.TopicPartitioner {
	return &topicPartitioner{def: p.def.ForTopic(topic)}
}

type topicPartitioner struct{ def kgo.TopicPartitioner }

func (tp *topicPartitioner) RequiresConsistency(r *kgo.Record) bool {
	if _, ok := explicitPartition(r); ok {
		return true
	}
	return tp.def.RequiresConsistency(r)
}

func (tp *topicPartitioner) Partition(r *kgo.Record, n int) int {
	if p, ok := explicitPartition(r); ok {
		return int(p)
	}
	return tp.def.Partition(r, n)
}

// OnNewBatch keeps the sticky partitioning of records without a key.
func (tp *topicPartitioner) OnNewBatch() {
	if nb, ok := tp.def.(kgo.TopicPartitionerOnNewBatch); ok {
		nb.OnNewBatch()
	}
}
