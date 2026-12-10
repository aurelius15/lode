package mcpserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aurelius15/lode/internal/backend/kafka"
)

// Kafka limits (SPEC §7.4).
const (
	defaultMessages = 20
	maxMessages     = 500
	// defaultStart is where kafka_read_messages starts without a start.
	defaultStart = "newest-10"
	// readTimeout bounds kafka_read_messages: a read stops at the high
	// watermarks of when it started, and this bounds slow brokers.
	readTimeout = 15 * time.Second
)

type topicsIn struct {
	connArg
	IncludeInternal bool   `json:"include_internal,omitempty" jsonschema:"also list internal topics (__consumer_offsets, ...)"`
	Filter          string `json:"filter,omitempty" jsonschema:"only topics whose name contains this text, ignoring case"`
}

type topicOut struct {
	Name        string `json:"name"`
	Internal    bool   `json:"internal,omitempty"`
	Partitions  int    `json:"partitions"`
	Replication int    `json:"replication"`
	Messages    *int64 `json:"messages,omitempty" jsonschema:"messages retained, summed over partitions; absent when unknown"`
	RetentionMs *int64 `json:"retention_ms,omitempty" jsonschema:"retention.ms; -1 is unlimited; absent when unknown"`
	Cleanup     string `json:"cleanup_policy,omitempty"`
	Error       string `json:"error,omitempty"`
}

type topicsOut struct {
	Topics    []topicOut `json:"topics"`
	Truncated bool       `json:"truncated,omitempty"`
}

type topicIn struct {
	connArg
	Topic string `json:"topic"`
}

type partitionOut struct {
	ID       int32   `json:"id"`
	Leader   int32   `json:"leader" jsonschema:"leader broker id; -1 without a leader"`
	Replicas []int32 `json:"replicas"`
	ISR      []int32 `json:"isr"`
	Offline  []int32 `json:"offline,omitempty"`
	Low      *int64  `json:"low,omitempty" jsonschema:"log start offset"`
	High     *int64  `json:"high,omitempty" jsonschema:"high watermark"`
	Error    string  `json:"error,omitempty"`
}

type configOut struct {
	Name      string `json:"name"`
	Value     string `json:"value,omitempty"`
	Sensitive bool   `json:"sensitive,omitempty"`
	Source    string `json:"source"`
}

type describeTopicOut struct {
	Topic       topicOut       `json:"topic"`
	Partitions  []partitionOut `json:"partitions"`
	Configs     []configOut    `json:"configs,omitempty" jsonschema:"settings that differ from Kafka's defaults"`
	ConfigError string         `json:"config_error,omitempty"`
	Truncated   bool           `json:"truncated,omitempty" jsonschema:"more partitions exist than listed"`
}

type readIn struct {
	connArg
	Topic     string `json:"topic"`
	Partition *int32 `json:"partition,omitempty" jsonschema:"one partition; default: every partition"`
	Start     string `json:"start,omitempty" jsonschema:"where to start: oldest; newest-N (the last N messages of each partition); offset:N (needs partition); time:T where T is -15m, -2h, 2026-11-30 18:24 or an RFC 3339 time. Default newest-10"`
	Limit     int    `json:"limit,omitempty" jsonschema:"messages to return (default 20, at most 500)"`
}

type headerOut struct {
	Key           string  `json:"key"`
	Value         *string `json:"value,omitempty"`
	ValueEncoding string  `json:"value_encoding,omitempty"`
}

type messageOut struct {
	Partition     int32       `json:"partition"`
	Offset        int64       `json:"offset"`
	Timestamp     string      `json:"timestamp"`
	Key           *string     `json:"key,omitempty" jsonschema:"absent when null"`
	KeyEncoding   string      `json:"key_encoding,omitempty" jsonschema:"base64 when the key is not UTF-8 text"`
	Value         *string     `json:"value,omitempty" jsonschema:"absent when null"`
	ValueEncoding string      `json:"value_encoding,omitempty" jsonschema:"base64 when the value is not UTF-8 text"`
	Headers       []headerOut `json:"headers,omitempty"`
}

type readOut struct {
	Start    string       `json:"start"`
	Messages []messageOut `json:"messages" jsonschema:"by partition, then offset"`
	// Truncated is set when the read stopped before the end.
	Truncated bool `json:"truncated,omitempty" jsonschema:"more messages exist up to the end than returned, or long values were cut"`
}

type groupsIn struct {
	connArg
	Filter string `json:"filter,omitempty" jsonschema:"only groups whose id contains this text, ignoring case"`
}

type groupOut struct {
	ID           string   `json:"id"`
	State        string   `json:"state"`
	Kind         string   `json:"kind" jsonschema:"classic or consumer (KIP-848)"`
	ProtocolType string   `json:"protocol_type,omitempty"`
	Members      int      `json:"members"`
	Topics       []string `json:"topics,omitempty"`
	Lag          *int64   `json:"lag,omitempty" jsonschema:"total lag; absent when unknown"`
	Error        string   `json:"error,omitempty"`
}

type groupsOut struct {
	Groups    []groupOut `json:"groups"`
	Truncated bool       `json:"truncated,omitempty"`
}

type groupIn struct {
	connArg
	Group string `json:"group"`
}

type assignmentOut struct {
	Topic      string  `json:"topic"`
	Partitions []int32 `json:"partitions"`
}

type memberOut struct {
	ID         string          `json:"id"`
	InstanceID string          `json:"instance_id,omitempty"`
	ClientID   string          `json:"client_id"`
	Host       string          `json:"host"`
	Assigned   []assignmentOut `json:"assigned,omitempty"`
}

type groupPartitionOut struct {
	Topic     string `json:"topic"`
	Partition int32  `json:"partition"`
	Committed *int64 `json:"committed,omitempty" jsonschema:"committed offset; absent without a commit"`
	End       *int64 `json:"end,omitempty" jsonschema:"high watermark"`
	Lag       *int64 `json:"lag,omitempty"`
}

type describeGroupOut struct {
	Group      groupOut            `json:"group"`
	Protocol   string              `json:"protocol,omitempty" jsonschema:"partition assignor"`
	Members    []memberOut         `json:"members"`
	Partitions []groupPartitionOut `json:"partitions"`
	Truncated  bool                `json:"truncated,omitempty" jsonschema:"more partitions exist than listed"`
}

type brokerOut struct {
	ID          int32  `json:"id"`
	Host        string `json:"host"`
	Port        int32  `json:"port"`
	Rack        string `json:"rack,omitempty"`
	Version     string `json:"version,omitempty"`
	Leaders     int    `json:"leaders"`
	Replicas    int    `json:"replicas"`
	OutOfSync   int    `json:"out_of_sync"`
	Unavailable bool   `json:"unavailable,omitempty"`
}

type brokersOut struct {
	ClusterID       string      `json:"cluster_id,omitempty"`
	Controller      *int64      `json:"controller,omitempty"`
	Version         string      `json:"version,omitempty" jsonschema:"Kafka version guessed from the brokers' API versions"`
	Brokers         []brokerOut `json:"brokers"`
	Topics          int         `json:"topics"`
	Partitions      int         `json:"partitions"`
	UnderReplicated int         `json:"under_replicated"`
	Offline         int         `json:"offline"`
}

func (s *Server) addKafkaTools() {
	addTool(s, "kafka_list_topics",
		"List Kafka topics with partitions, replication factor, retained messages, retention and "+
			"cleanup policy.",
		func(ctx context.Context, in topicsIn) (topicsOut, error) {
			k, err := s.kafkaClient(ctx, in.Connection)
			if err != nil {
				return topicsOut{}, err
			}
			ctx, cancel := s.withTimeout(ctx)
			defer cancel()
			ts, err := k.Topics(ctx, in.IncludeInternal)
			if err != nil {
				return topicsOut{}, timeoutErr(ctx, err, s.timeout)
			}
			out := topicsOut{Topics: []topicOut{}}
			var b budget
			for _, t := range ts {
				if !matches(t.Name, in.Filter) {
					continue
				}
				to := topic(t)
				if len(out.Topics) == maxListItems || !b.fits(to) {
					out.Truncated = true
					break
				}
				out.Topics = append(out.Topics, to)
			}
			return out, nil
		})

	addTool(s, "kafka_describe_topic",
		"Describe a Kafka topic: each partition's leader, replicas, in-sync replicas and offsets, and "+
			"the configs that differ from the defaults.",
		func(ctx context.Context, in topicIn) (describeTopicOut, error) {
			k, err := s.kafkaClient(ctx, in.Connection)
			if err != nil {
				return describeTopicOut{}, err
			}
			ctx, cancel := s.withTimeout(ctx)
			defer cancel()
			d, err := k.TopicDetail(ctx, in.Topic)
			if err != nil {
				return describeTopicOut{}, timeoutErr(ctx, err, s.timeout)
			}
			out := describeTopicOut{Topic: topic(d.Topic), Partitions: []partitionOut{}, ConfigError: errText(d.ConfigErr)}
			var b budget
			for _, p := range d.Partitions {
				po := partitionOut{
					ID: p.ID, Leader: p.Leader, Replicas: p.Replicas, ISR: p.ISR, Offline: p.Offline,
					Low: known(p.Low), High: known(p.High), Error: errText(p.Err),
				}
				if !b.fits(po) {
					out.Truncated = true
					break
				}
				out.Partitions = append(out.Partitions, po)
			}
			for _, c := range d.Configs {
				co := configOut{Name: c.Name, Sensitive: c.Sensitive, Source: c.Source}
				if !c.Sensitive {
					co.Value = c.Value
				}
				out.Configs = append(out.Configs, co)
			}
			return out, nil
		})

	addTool(s, "kafka_read_messages",
		"Read messages from a Kafka topic without a consumer group (nothing is committed): from the "+
			"oldest, the last N per partition, an offset or a time, up to the end of each partition as "+
			"it was when the read started. The limit is shared evenly between partitions. Keys and "+
			"values are text, or base64 when binary.",
		func(ctx context.Context, in readIn) (readOut, error) {
			k, err := s.kafkaClient(ctx, in.Connection)
			if err != nil {
				return readOut{}, err
			}
			start, err := parseStart(in.Start, in.Partition != nil, s.opts.Now())
			if err != nil {
				return readOut{}, err
			}
			part := kafka.AllPartitions
			if in.Partition != nil {
				if *in.Partition < 0 {
					return readOut{}, errors.New("partition must not be negative")
				}
				part = *in.Partition
			}
			return s.read(ctx, k, in.Topic, part, start, clamp(in.Limit, defaultMessages, maxMessages))
		})

	addTool(s, "kafka_list_groups",
		"List Kafka consumer groups with their state, members, topics and total lag.",
		func(ctx context.Context, in groupsIn) (groupsOut, error) {
			k, err := s.kafkaClient(ctx, in.Connection)
			if err != nil {
				return groupsOut{}, err
			}
			ctx, cancel := s.withTimeout(ctx)
			defer cancel()
			gs, err := k.Groups(ctx)
			if err != nil {
				return groupsOut{}, timeoutErr(ctx, err, s.timeout)
			}
			out := groupsOut{Groups: []groupOut{}}
			var b budget
			for _, g := range gs {
				if !matches(g.ID, in.Filter) {
					continue
				}
				gr := group(g)
				if len(out.Groups) == maxListItems || !b.fits(gr) {
					out.Truncated = true
					break
				}
				out.Groups = append(out.Groups, gr)
			}
			return out, nil
		})

	addTool(s, "kafka_describe_group",
		"Describe a Kafka consumer group: members with their assigned partitions, and the committed "+
			"offset, end offset and lag of every partition.",
		func(ctx context.Context, in groupIn) (describeGroupOut, error) {
			k, err := s.kafkaClient(ctx, in.Connection)
			if err != nil {
				return describeGroupOut{}, err
			}
			ctx, cancel := s.withTimeout(ctx)
			defer cancel()
			d, err := k.GroupDetail(ctx, in.Group)
			if err != nil {
				return describeGroupOut{}, timeoutErr(ctx, err, s.timeout)
			}
			out := describeGroupOut{
				Group: group(d.GroupSummary), Protocol: d.Protocol,
				Members: []memberOut{}, Partitions: []groupPartitionOut{},
			}
			for _, m := range d.MemberList {
				mo := memberOut{ID: m.ID, InstanceID: m.InstanceID, ClientID: m.ClientID, Host: m.Host}
				topics := make([]string, 0, len(m.Assigned))
				for t := range m.Assigned {
					topics = append(topics, t)
				}
				slices.Sort(topics)
				for _, t := range topics {
					mo.Assigned = append(mo.Assigned, assignmentOut{Topic: t, Partitions: m.Assigned[t]})
				}
				out.Members = append(out.Members, mo)
			}
			var b budget
			for _, m := range out.Members {
				b.fits(m)
			}
			for _, p := range d.Partitions {
				po := groupPartitionOut{
					Topic: p.Topic, Partition: p.Partition,
					Committed: known(p.Committed), End: known(p.End), Lag: known(p.Lag),
				}
				if !b.fits(po) {
					out.Truncated = true
					break
				}
				out.Partitions = append(out.Partitions, po)
			}
			return out, nil
		})

	addTool(s, "kafka_brokers",
		"Describe the Kafka cluster: id, controller, version, each broker's partition leaders and "+
			"replicas, and under-replicated or offline partitions.",
		func(ctx context.Context, in connArg) (brokersOut, error) {
			k, err := s.kafkaClient(ctx, in.Connection)
			if err != nil {
				return brokersOut{}, err
			}
			ctx, cancel := s.withTimeout(ctx)
			defer cancel()
			ci, err := k.Cluster(ctx)
			if err != nil {
				return brokersOut{}, timeoutErr(ctx, err, s.timeout)
			}
			out := brokersOut{
				ClusterID: ci.ID, Controller: known(int64(ci.Controller)), Version: ci.Version, Brokers: []brokerOut{},
				Topics: ci.Topics, Partitions: ci.Partitions, UnderReplicated: ci.UnderReplicated, Offline: ci.Offline,
			}
			for _, b := range ci.Brokers {
				out.Brokers = append(out.Brokers, brokerOut{
					ID: b.ID, Host: b.Host, Port: b.Port, Rack: b.Rack, Version: b.Version,
					Leaders: b.Leaders, Replicas: b.Replicas, OutOfSync: b.OutOfSync, Unavailable: b.Unavailable,
				})
			}
			return out, nil
		})
}

// parseStart reads kafka_read_messages' start: oldest, newest-N,
// offset:N or time:T.
func parseStart(s string, onePartition bool, now time.Time) (kafka.Start, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		s = defaultStart
	}
	kind, value, _ := strings.Cut(s, ":")
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "oldest":
		return kafka.Start{Kind: kafka.StartOldest}, nil
	case "newest":
		return kafka.Start{}, errors.New("newest reads only messages produced from now on; use newest-N for the last N")
	case "offset":
		if !onePartition {
			return kafka.Start{}, errors.New("offset:N needs a partition")
		}
		return kafka.ParseStart(kafka.StartOffset, value, now)
	case "time":
		return kafka.ParseStart(kafka.StartTimestamp, value, now)
	}
	if n, ok := strings.CutPrefix(strings.ToLower(s), "newest-"); ok {
		return kafka.ParseStart(kafka.StartNewestMinus, n, now)
	}
	return kafka.Start{}, fmt.Errorf("start %q: use oldest, newest-N, offset:N or time:T", s)
}

// read consumes up to limit records of a topic from start, without a
// group, up to the end of each partition as it was when the read started.
// The limit is shared fairly between the partitions (share): newest-N
// reads the newest messages of each, the other starts the first ones
// after their position, so a sample never comes from whichever partition
// answered first.
func (s *Server) read(ctx context.Context, k kafka.Kafka, topic string, partition int32, start kafka.Start, limit int) (readOut, error) {
	ctx, cancel := context.WithTimeout(ctx, s.readTimeout)
	defer cancel()
	out := readOut{Start: start.String(), Messages: []messageOut{}}
	if start.Kind == kafka.StartTimestamp {
		out.Start = start.Time.UTC().Format(time.RFC3339)
	}
	pos, err := k.Resolve(ctx, topic, partition, start)
	if err != nil {
		return readOut{}, timeoutErr(ctx, err, s.readTimeout)
	}
	avail := map[int32]int64{}
	for p, r := range pos {
		if r.High > r.Start && r.Start >= 0 {
			avail[p] = r.High - r.Start
		}
	}
	alloc, more := share(avail, int64(limit))
	out.Truncated = more
	offsets, until := map[int32]int64{}, map[int32]int64{}
	for p, n := range alloc {
		r := pos[p]
		if start.Kind == kafka.StartNewestMinus {
			offsets[p], until[p] = r.High-n, r.High
		} else {
			offsets[p], until[p] = r.Start, r.Start+n
		}
	}
	if len(offsets) == 0 {
		return out, nil
	}
	recs, errs := k.Consume(ctx, kafka.ConsumeSpec{Topic: topic, Offsets: offsets, Until: until})
	var b budget
	for r := range recs {
		m, cut := message(r)
		if len(out.Messages) == limit || !b.fits(m) {
			out.Truncated = true
			break
		}
		out.Truncated = out.Truncated || cut
		out.Messages = append(out.Messages, m)
	}
	timedOut := ctx.Err() == context.DeadlineExceeded
	// Stop the reader and drain what it already sent; its error, if
	// any, says why it ended.
	cancel()
	for range recs {
		continue
	}
	if err := <-errs; err != nil {
		return readOut{}, err
	}
	if timedOut {
		if len(out.Messages) == 0 {
			return readOut{}, fmt.Errorf("timed out after %s before any message arrived (is the broker slow or unreachable?)", s.readTimeout)
		}
		// The read ran out of time before the end.
		out.Truncated = true
	}
	slices.SortFunc(out.Messages, func(a, b messageOut) int {
		return cmp.Or(cmp.Compare(a.Partition, b.Partition), cmp.Compare(a.Offset, b.Offset))
	})
	return out, nil
}

// share splits limit between partitions holding avail messages each:
// every partition gets an equal part, and what one cannot use goes to the
// others. more reports whether messages were left out.
func share(avail map[int32]int64, limit int64) (alloc map[int32]int64, more bool) {
	alloc = map[int32]int64{}
	open := make([]int32, 0, len(avail))
	var total int64
	for p, n := range avail {
		if n > 0 {
			open = append(open, p)
			total += n
		}
	}
	slices.Sort(open)
	left := limit
	for len(open) > 0 && left > 0 {
		each := max(left/int64(len(open)), 1)
		var next []int32
		for _, p := range open {
			if left == 0 {
				break
			}
			n := min(each, avail[p]-alloc[p], left)
			alloc[p] += n
			left -= n
			if alloc[p] < avail[p] {
				next = append(next, p)
			}
		}
		open = next
	}
	var used int64
	for p, n := range alloc {
		if n == 0 {
			delete(alloc, p)
		}
		used += n
	}
	return alloc, used < total
}

func message(r kafka.Record) (messageOut, bool) {
	m := messageOut{Partition: r.Partition, Offset: r.Offset, Timestamp: r.Timestamp.UTC().Format("2006-01-02T15:04:05.000Z07:00")}
	var c1, c2 bool
	m.Key, m.KeyEncoding, c1 = encoded(r.Key)
	m.Value, m.ValueEncoding, c2 = encoded(r.Value)
	cut := c1 || c2
	for _, h := range r.Headers {
		ho := headerOut{Key: h.Key}
		var c bool
		ho.Value, ho.ValueEncoding, c = encoded(h.Value)
		cut = cut || c
		m.Headers = append(m.Headers, ho)
	}
	return m, cut
}

func topic(t kafka.Topic) topicOut {
	out := topicOut{
		Name: t.Name, Internal: t.Internal, Partitions: t.Partitions, Replication: t.Replication,
		Messages: known(t.Messages), Cleanup: t.Cleanup, Error: errText(t.Err),
	}
	if t.RetentionKnown {
		ms := t.RetentionMs
		out.RetentionMs = &ms
	}
	return out
}

func group(g kafka.GroupSummary) groupOut {
	return groupOut{
		ID: g.ID, State: g.State, Kind: g.Kind, ProtocolType: g.ProtocolType, Members: g.Members,
		Topics: g.Topics, Lag: known(g.Lag), Error: errText(g.Err),
	}
}
