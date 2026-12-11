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
	Filter    string `json:"filter,omitempty" jsonschema:"only messages whose key, value or a header (read as key=value, e.g. trace-id=9f2c) contains this text, ignoring case; re: then a Go regular expression (case-sensitive unless (?i)). Only the range start gives is searched (default the last 10 per partition), so pair it with a start such as time:-1h or oldest"`
	JQ        string `json:"jq,omitempty" jsonschema:"a jq program run on each message the filter lets through, as in kcat | jq -c. Its input is {partition, offset, timestamp, key, value, headers: [{key, value}]} with the value parsed when it is JSON; (.headers | from_entries) reads headers by name. select(...) drops a message; the outputs replace key, value and headers (output). E.g. select(.value.status == \"FAILED\") | {key, id: .value.order_id}. Searches the range start gives, as filter does"`
	CountBy   string `json:"count_by,omitempty" jsonschema:"a jq expression run on each message the filter and jq let through (on each output of jq when given): returns how often each value came, most frequent first, instead of messages, and limit is the number of values. E.g. .value.status or .value.items[].sku. Reads the whole range start gives"`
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
	Output        []any       `json:"output,omitempty" jsonschema:"with jq: the program's outputs for this message, in place of key, value and headers"`
}

type readOut struct {
	Start    string       `json:"start"`
	Messages []messageOut `json:"messages" jsonschema:"by partition, then offset"`
	// Truncated is set when the read stopped before the end.
	Truncated bool `json:"truncated,omitempty" jsonschema:"more messages exist up to the end than returned, or long values were cut"`
	// Scanned counts the messages a search checked.
	Scanned int64 `json:"scanned,omitempty" jsonschema:"with filter, jq or count_by: the messages read and checked"`
	// The rest is count_by's result, and the errors of jq and count_by.
	Matched  int64       `json:"matched,omitempty" jsonschema:"with count_by: the messages counted, those filter and jq let through"`
	Counts   *[]countOut `json:"counts,omitempty" jsonschema:"with count_by: the values and how often each came, most frequent first; a value over 4 KiB is shown cut, as text; empty when nothing was counted"`
	Values   int         `json:"values,omitempty" jsonschema:"with count_by: how many different values came (at most 10,000; see other)"`
	Other    int64       `json:"other,omitempty" jsonschema:"with count_by: values counted together, not by value, after 10,000 different ones"`
	JQErrors int64       `json:"jq_errors,omitempty" jsonschema:"messages skipped because jq or count_by failed on them"`
	JQError  string      `json:"jq_error,omitempty" jsonschema:"the first of those errors"`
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
			"it was when the read started. A filter returns only the messages of that range whose key, "+
			"value or a header (as key=value) matches; jq runs a jq program on each message, as "+
			"kcat | jq -c does, to select and reshape them; count_by counts them by a jq expression "+
			"instead of returning them. The limit is shared evenly between partitions. Keys, values "+
			"and headers are text, or base64 when binary.",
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
			q := &query{}
			if q.filter, err = kafka.ParseFilter(in.Filter); err != nil {
				return readOut{}, fmt.Errorf("filter: %w", err)
			}
			if q.jq, err = compileJQ(in.JQ); err != nil {
				return readOut{}, fmt.Errorf("jq: %w", err)
			}
			if q.countBy, err = compileJQ(in.CountBy); err != nil {
				return readOut{}, fmt.Errorf("count_by: %w", err)
			}
			return s.read(ctx, k, in.Topic, part, start, clamp(in.Limit, defaultMessages, maxMessages), q)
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
// answered first. With a filter or jq, search reads the ranges instead,
// and with count_by, count.
func (s *Server) read(ctx context.Context, k kafka.Kafka, topic string, partition int32, start kafka.Start, limit int, q *query) (readOut, error) {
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
	if q.searches() {
		if q.countBy != nil {
			out, err = s.count(ctx, cancel, k, topic, pos, limit, q, out)
		} else {
			out, err = s.search(ctx, cancel, k, topic, pos, start.Kind == kafka.StartNewestMinus, limit, q, out)
		}
		if err != nil {
			return readOut{}, err
		}
		out.JQErrors, out.JQError = q.errors, q.err
		return out, nil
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
	if err := stop(cancel, recs, errs); err != nil {
		return readOut{}, err
	}
	if timedOut {
		if len(out.Messages) == 0 {
			return readOut{}, s.readTimedOut()
		}
		// The read ran out of time before the end.
		out.Truncated = true
	}
	sortMessages(out.Messages)
	return out, nil
}

// search is a read with a filter or jq (query.match). It reads each partition's whole range
// (the last N messages for newest-N, from the position to the end
// otherwise) and shares the limit between the partitions by their
// matches, as read shares it by their messages: the newest matches of
// each for newest-N, the first ones otherwise. A partition keeps only the
// matches it could return, and a search for the first ones stops once
// reading on could not change what it returns (settled).
func (s *Server) search(ctx context.Context, cancel context.CancelFunc, k kafka.Kafka, topic string, pos kafka.Positions,
	newest bool, limit int, q *query, out readOut) (readOut, error) {
	offsets, until := ranges(pos)
	found := map[int32]*hits{}
	for p := range offsets {
		found[p] = &hits{}
	}
	if len(offsets) == 0 {
		return out, nil
	}
	recs, errs := k.Consume(ctx, kafka.ConsumeSpec{Topic: topic, Offsets: offsets, Until: until})
	// waiting counts the partitions still being read without a match:
	// while one is left, the search cannot be settled.
	seq, waiting := 0, len(found)
	for r := range recs {
		out.Scanned++
		h := found[r.Partition]
		if h == nil {
			continue
		}
		changed := false
		if !h.done && r.Offset+1 >= until[r.Partition] {
			h.done, changed = true, true
			if h.matched == 0 {
				waiting--
			}
		}
		build, ok, err := q.match(ctx, &r)
		if err != nil {
			break // the read ended while jq ran
		}
		if ok {
			if h.matched == 0 && !h.done {
				waiting--
			}
			h.add(build, seq, limit, newest)
			seq++
			// Past limit+1 a partition's matches no longer change
			// whether the search is settled.
			changed = changed || h.matched <= int64(limit)+1
		}
		if !newest && changed && waiting == 0 && settled(found, limit) {
			break
		}
	}
	timedOut := ctx.Err() == context.DeadlineExceeded
	if err := stop(cancel, recs, errs); err != nil {
		return readOut{}, err
	}
	if timedOut && out.Scanned == 0 {
		return readOut{}, s.readTimedOut()
	}
	counts := make(map[int32]int64, len(found))
	var matched int64
	for p, h := range found {
		counts[p] = min(h.matched, int64(limit))
		matched += h.matched
	}
	alloc, _ := share(counts, int64(limit))
	var picked []hit
	for p, h := range found {
		n := min(int(alloc[p]), len(h.list))
		if newest {
			picked = append(picked, h.list[len(h.list)-n:]...)
		} else {
			picked = append(picked, h.list[:n]...)
		}
	}
	// The result limit cuts in the order the messages arrived, as in read.
	slices.SortFunc(picked, func(a, b hit) int { return cmp.Compare(a.seq, b.seq) })
	var b budget
	for _, h := range picked {
		if !b.fits(h.msg) {
			out.Truncated = true
			break
		}
		out.Truncated = out.Truncated || h.cut
		out.Messages = append(out.Messages, h.msg)
	}
	// More matches than returned, or the read ran out of time before the
	// end.
	out.Truncated = out.Truncated || int64(len(out.Messages)) < matched || timedOut
	sortMessages(out.Messages)
	return out, nil
}

// hit is a message a search matched.
type hit struct {
	msg  messageOut
	cut  bool // a value was cut
	seq  int  // arrival order
	size int  // JSON size
}

// hits are one partition's matches in a search.
type hits struct {
	list    []hit // the matches it may return, by offset
	size    int   // JSON size of list
	matched int64 // matches read, kept or not
	done    bool  // read to the end of its range
}

// add counts a match and keeps it if it may be returned: the first limit
// of the partition, or for newest the last limit, and no more than one
// result's size (maxResultBytes), which is all a result can hold.
func (h *hits) add(build func() (messageOut, bool), seq, limit int, newest bool) {
	h.matched++
	if !newest && (len(h.list) == limit || h.size >= maxResultBytes) {
		return
	}
	m, cut := build()
	n := jsonSize(m)
	h.list = append(h.list, hit{msg: m, cut: cut, seq: seq, size: n})
	h.size += n
	for newest && len(h.list) > 1 && (len(h.list) > limit || h.size > maxResultBytes) {
		h.size -= h.list[0].size
		h.list = h.list[1:]
	}
}

// query is what a search looks for (SPEC §7.4): the messages filter lets
// through and, with jq, that the program has an output for; with
// count_by, count counts them instead. It keeps the errors jq and count_by
// met, as a message they fail on is skipped, not the end of the read.
type query struct {
	filter  *kafka.Filter
	jq      *jqProgram
	countBy *jqProgram
	errors  int64  // messages skipped because jq or count_by failed
	err     string // the first of those errors
}

// searches reports whether a read searches its range: with a filter, jq
// or count_by. A nil query is a plain read.
func (q *query) searches() bool {
	return q != nil && (q.filter != nil || q.jq != nil || q.countBy != nil)
}

// failed counts a message jq or count_by failed on.
func (q *query) failed(err error) {
	if q.errors == 0 {
		q.err, _ = capText(err.Error())
	}
	q.errors++
}

// match reports whether r is one the search looks for, with what builds
// its result message: the message, or with jq its outputs. It returns
// ctx's error when the read ended while jq ran.
func (q *query) match(ctx context.Context, r *kafka.Record) (build func() (messageOut, bool), ok bool, err error) {
	if !q.filter.Match(r) {
		return nil, false, nil
	}
	if q.jq == nil {
		return func() (messageOut, bool) { return message(*r) }, true, nil
	}
	outs, cut, err := q.outputs(ctx, *r)
	switch {
	case ctx.Err() != nil:
		return nil, false, ctx.Err()
	case err != nil:
		q.failed(err)
		return nil, false, nil
	case len(outs) == 0:
		return nil, false, nil
	}
	m := messageOut{Partition: r.Partition, Offset: r.Offset, Timestamp: r.Timestamp.UTC().Format(timestampLayout), Output: outs}
	return func() (messageOut, bool) { return m, cut }, true, nil
}

// outputs runs jq on r and returns its outputs as result values (capJSON),
// no more than one result holds; cut reports an output cut or outputs
// left out.
func (q *query) outputs(ctx context.Context, r kafka.Record) (outs []any, cut bool, err error) {
	size := 0
	var bad error
	err = q.jq.each(ctx, jqInput(r), func(v any) bool {
		data, err := jqJSON(v)
		if err != nil {
			bad = err
			return false
		}
		o, c := capJSON(data)
		n := jsonSize(o) + 1 // and its comma
		if len(outs) > 0 && size+n > maxResultBytes {
			cut = true
			return false
		}
		outs, size, cut = append(outs, o), size+n, cut || c
		return true
	})
	return outs, cut, cmp.Or(err, bad)
}

// values returns what count_by gives for r, as JSON (jqJSON): for each
// output of jq, or for the message itself without jq; ok is false when jq
// dropped the message.
func (q *query) values(ctx context.Context, r kafka.Record) (vals [][]byte, ok bool, err error) {
	items := []any{jqInput(r)}
	if q.jq != nil {
		if items, err = collect(ctx, q.jq, items[0]); err != nil || len(items) == 0 {
			return nil, false, err
		}
	}
	for _, it := range items {
		vs, err := collect(ctx, q.countBy, it)
		if err != nil {
			return nil, false, err
		}
		if len(vals)+len(vs) > maxCountValues {
			return nil, false, errTooManyValues
		}
		for _, v := range vs {
			data, err := jqJSON(v)
			if err != nil {
				return nil, false, err
			}
			vals = append(vals, data)
		}
	}
	return vals, true, nil
}

// maxCountValues caps the values jq and count_by may give for one message
// in a count, which holds them until the message is counted.
const maxCountValues = 1000

var errTooManyValues = fmt.Errorf("more than %d values for one message", maxCountValues)

// collect returns p's outputs for v, failing past maxCountValues.
func collect(ctx context.Context, p *jqProgram, v any) ([]any, error) {
	var outs []any
	err := p.each(ctx, v, func(o any) bool {
		outs = append(outs, o)
		return len(outs) <= maxCountValues
	})
	if err == nil && len(outs) > maxCountValues {
		err = errTooManyValues
	}
	return outs, err
}

// count is a read with count_by. It reads each partition's whole range
// (the last N messages for newest-N, from the position to the end
// otherwise) and counts the values count_by gives for the messages filter
// and jq let through, as values: the limit most frequent are returned.
func (s *Server) count(ctx context.Context, cancel context.CancelFunc, k kafka.Kafka, topic string, pos kafka.Positions,
	limit int, q *query, out readOut) (readOut, error) {
	out.Counts = &[]countOut{}
	offsets, until := ranges(pos)
	if len(offsets) == 0 {
		return out, nil
	}
	recs, errs := k.Consume(ctx, kafka.ConsumeSpec{Topic: topic, Offsets: offsets, Until: until})
	c := newCounter()
	for r := range recs {
		out.Scanned++
		if !q.filter.Match(&r) {
			continue
		}
		vals, ok, err := q.values(ctx, r)
		if ctx.Err() != nil {
			break // the read ended while jq ran
		}
		if err != nil {
			q.failed(err)
			continue
		}
		if !ok {
			continue
		}
		out.Matched++
		for _, v := range vals {
			c.add(v)
		}
	}
	timedOut := ctx.Err() == context.DeadlineExceeded
	if err := stop(cancel, recs, errs); err != nil {
		return readOut{}, err
	}
	if timedOut && out.Scanned == 0 {
		return readOut{}, s.readTimedOut()
	}
	top, more := c.top(limit)
	out.Counts = &top
	out.Values, out.Other = len(c.groups), c.other
	// Values left out or cut, or the read ran out of time before the end.
	out.Truncated = more || c.other > 0 || c.cut || timedOut
	return out, nil
}

// ranges returns where each partition's range starts and ends, for the
// partitions with messages in it.
func ranges(pos kafka.Positions) (offsets, until map[int32]int64) {
	offsets, until = map[int32]int64{}, map[int32]int64{}
	for p, r := range pos {
		if r.High > r.Start && r.Start >= 0 {
			offsets[p], until[p] = r.Start, r.High
		}
	}
	return offsets, until
}

// settled reports whether a search for the first matches can stop: every
// partition still being read has more matches than its share of the
// limit, so later matches would not be returned, would not change any
// partition's share, and the result is known to be truncated.
func settled(found map[int32]*hits, limit int) bool {
	counts := make(map[int32]int64, len(found))
	var total int64
	for p, h := range found {
		counts[p] = min(h.matched, int64(limit))
		total += counts[p]
	}
	if total < int64(limit) {
		return false
	}
	alloc, _ := share(counts, int64(limit))
	for p, h := range found {
		if !h.done && h.matched <= alloc[p] {
			return false
		}
	}
	return true
}

// stop ends a read: it cancels the reader, drains what it already sent
// and returns its error, if any, which says why it ended.
func stop(cancel context.CancelFunc, recs <-chan kafka.Record, errs <-chan error) error {
	cancel()
	for range recs {
		continue
	}
	return <-errs
}

func (s *Server) readTimedOut() error {
	return fmt.Errorf("timed out after %s before any message arrived (is the broker slow or unreachable?)", s.readTimeout)
}

// sortMessages orders messages by partition, then offset.
func sortMessages(ms []messageOut) {
	slices.SortFunc(ms, func(a, b messageOut) int {
		return cmp.Or(cmp.Compare(a.Partition, b.Partition), cmp.Compare(a.Offset, b.Offset))
	})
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
	m := messageOut{Partition: r.Partition, Offset: r.Offset, Timestamp: r.Timestamp.UTC().Format(timestampLayout)}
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
