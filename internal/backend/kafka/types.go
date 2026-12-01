package kafka

import (
	"context"
	"errors"
	"time"
)

// Browser is the part of the SPEC §8 Kafka interface built in M4: topics,
// messages and producing. GroupAdmin (M5) adds consumer groups and offset
// resets; M7 adds the cluster overview as a further interface embedded in
// Kafka.
type Browser interface {
	// Topics lists topics with partition counts, watermark totals and
	// retention; internal topics only when includeInternal is set.
	Topics(ctx context.Context, includeInternal bool) ([]Topic, error)
	// TopicDetail describes one topic's partitions and configs.
	TopicDetail(ctx context.Context, name string) (*TopicDetail, error)
	// Resolve turns a start position into exact offsets per partition.
	Resolve(ctx context.Context, topic string, partition int32, start Start) (Positions, error)
	// Consume reads records without a consumer group (see ConsumeSpec).
	Consume(ctx context.Context, spec ConsumeSpec) (<-chan Record, <-chan error)
	// Produce writes one record and reports where it landed.
	Produce(ctx context.Context, rec ProduceRecord) (Produced, error)
}

// Kafka is what a Kafka workspace uses. The UI depends only on it.
type Kafka interface {
	Browser
	GroupAdmin
	ClusterAdmin
	Close() error
}

// AllPartitions selects every partition of a topic.
const AllPartitions int32 = -1

// ErrReadOnly is returned by Produce and ApplyReset on a read-only
// connection.
var ErrReadOnly = errors.New("the connection is read-only")

// ErrTopicNotFound is returned for a topic the cluster does not have.
var ErrTopicNotFound = errors.New("topic not found")

// Unknown marks counts and settings that could not be read (for example
// without DescribeConfigs or ListOffsets permissions).
const Unknown = -1

// RetentionInfinite is retention.ms = -1.
const RetentionInfinite = -1

// Topic is one row of the Topics tab.
type Topic struct {
	Name     string
	Internal bool
	// Partitions and Replication are the partition count and the
	// replication factor (replicas of the first partition).
	Partitions  int
	Replication int
	// Messages is Σ(high − low watermark) over the partitions, or Unknown.
	Messages int64
	// RetentionMs is retention.ms (RetentionInfinite for -1); it is only
	// meaningful when RetentionKnown is set.
	RetentionMs    int64
	RetentionKnown bool
	// Cleanup is cleanup.policy ("delete", "compact", "compact,delete");
	// "" when unknown.
	Cleanup string
	// Err is a topic-level metadata error (e.g. not authorized).
	Err error
}

// Partition describes one partition of a topic.
type Partition struct {
	ID       int32
	Leader   int32 // -1 without a leader
	Replicas []int32
	ISR      []int32
	Offline  []int32
	// Low and High are the log start offset and the high watermark, or
	// Unknown.
	Low, High int64
	Err       error
}

// UnderReplicated reports whether fewer replicas are in sync than
// assigned.
func (p Partition) UnderReplicated() bool { return len(p.ISR) < len(p.Replicas) }

// Config is one topic config entry.
type Config struct {
	Name      string
	Value     string
	Sensitive bool
	// Source says where a non-default value is set: "topic", "broker",
	// "cluster", "static" or "default".
	Source string
}

// TopicDetail is the side panel of the Topics tab.
type TopicDetail struct {
	Topic
	Partitions []Partition
	// Configs are the entries that are not Kafka's defaults, by name.
	Configs []Config
	// ConfigErr is set when the configs could not be read.
	ConfigErr error
}

// UnderReplicated counts the under-replicated partitions.
func (d *TopicDetail) UnderReplicated() int {
	n := 0
	for _, p := range d.Partitions {
		if p.UnderReplicated() {
			n++
		}
	}
	return n
}

// Header is a record header.
type Header struct {
	Key   string
	Value []byte
}

// Record is a consumed message.
type Record struct {
	Topic     string
	Partition int32
	Offset    int64
	Timestamp time.Time
	// Key and Value are nil when the record has none (null).
	Key     []byte
	Value   []byte
	Headers []Header
}

// Range is the resolved read range of one partition.
type Range struct {
	// Start is the first offset to read.
	Start int64
	// Low and High are the watermarks when the position was resolved.
	Low, High int64
}

// Positions maps partitions to their resolved ranges.
type Positions map[int32]Range

// Starts returns the start offset of every partition.
func (p Positions) Starts() map[int32]int64 {
	out := make(map[int32]int64, len(p))
	for id, r := range p {
		out[id] = r.Start
	}
	return out
}

// Highs returns the high watermark of every partition.
func (p Positions) Highs() map[int32]int64 {
	out := make(map[int32]int64, len(p))
	for id, r := range p {
		out[id] = r.High
	}
	return out
}

// ConsumeSpec says what Consume reads.
type ConsumeSpec struct {
	Topic string
	// Partition is one partition or AllPartitions.
	Partition int32
	// Start is resolved with Resolve unless Offsets is set.
	Start Start
	// Follow keeps reading new records until the context ends; otherwise
	// reading stops at the high watermarks of when it started.
	Follow bool
	// Offsets, when set, are the exact next offsets to read per partition
	// (resuming a stopped read); Partition and Start are then ignored.
	Offsets map[int32]int64
	// Until, when set, ends each partition before this offset; partitions
	// missing from it are not read. It overrides Follow.
	Until map[int32]int64
}

// ProduceRecord is a record to produce.
type ProduceRecord struct {
	Topic string
	// Partition is an explicit partition, or AllPartitions for the default
	// partitioner (murmur2 of the key, sticky for records without a key).
	Partition int32
	Key       []byte // nil: no key
	Value     []byte // nil: a tombstone
	Headers   []Header
}

// Produced says where a record was written.
type Produced struct {
	Partition int32
	Offset    int64
	Timestamp time.Time
}
