package kafka

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/aurelius15/lode/internal/config"
)

// testCluster is a kfake cluster with a lode client and an independent
// admin / producer client for setting up data.
type testCluster struct {
	t   *testing.T
	kc  *kfake.Cluster
	c   *Client
	adm *kadm.Client
	pro *kgo.Client
}

func newTestCluster(t *testing.T, opts ...func(*Options)) *testCluster {
	t.Helper()
	kc := kfake.MustCluster(kfake.NumBrokers(3))
	t.Cleanup(kc.Close)
	o := Options{Timeout: 5 * time.Second}
	for _, fn := range opts {
		fn(&o)
	}
	c, err := Open(&config.Connection{Name: "k", Type: config.TypeKafka, Brokers: kc.ListenAddrs(), Valid: true}, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	pro, err := kgo.NewClient(kgo.SeedBrokers(kc.ListenAddrs()...), kgo.RecordPartitioner(kgo.ManualPartitioner()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pro.Close)
	return &testCluster{t: t, kc: kc, c: c, adm: kadm.NewClient(pro), pro: pro}
}

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func (tc *testCluster) createTopic(name string, parts int32, rf int16, configs map[string]*string) {
	tc.t.Helper()
	resp, err := tc.adm.CreateTopic(ctxT(tc.t), parts, rf, configs, name)
	if err == nil {
		err = resp.Err
	}
	if err != nil {
		tc.t.Fatalf("create %s: %v", name, err)
	}
}

// produce writes value records to one partition with the given timestamps
// (zero: now) and returns nothing; it fails the test on error.
func (tc *testCluster) produce(topic string, p int32, ts ...time.Time) {
	tc.t.Helper()
	var rs []*kgo.Record
	for i, at := range ts {
		rs = append(rs, &kgo.Record{
			Topic: topic, Partition: p, Timestamp: at,
			Key:   fmt.Appendf(nil, "k%d-%d", p, i),
			Value: fmt.Appendf(nil, `{"p":%d,"i":%d}`, p, i),
		})
	}
	if err := tc.pro.ProduceSync(ctxT(tc.t), rs...).FirstErr(); err != nil {
		tc.t.Fatal(err)
	}
}

func (tc *testCluster) produceN(topic string, p int32, n int) {
	tc.t.Helper()
	tc.produce(topic, p, make([]time.Time, n)...)
}

func ptr(s string) *string { return &s }

// drain reads until both channels close (or the test times out) and
// returns the records and the error.
func drain(t *testing.T, recs <-chan Record, errc <-chan error) ([]Record, error) {
	t.Helper()
	var out []Record
	timeout := time.After(15 * time.Second)
	for recs != nil {
		select {
		case r, ok := <-recs:
			if !ok {
				recs = nil
				continue
			}
			out = append(out, r)
		case <-timeout:
			t.Fatal("consume did not end")
		}
	}
	return out, <-errc
}

// consumeAll runs a consumer to its end.
func consumeAll(t *testing.T, c *Client, ctx context.Context, spec ConsumeSpec) ([]Record, error) {
	t.Helper()
	recs, errc := c.Consume(ctx, spec)
	return drain(t, recs, errc)
}

func offsetsByPartition(rs []Record) map[int32][]int64 {
	out := map[int32][]int64{}
	for _, r := range rs {
		out[r.Partition] = append(out[r.Partition], r.Offset)
	}
	return out
}

func TestTopicsAndDetail(t *testing.T) {
	tc := newTestCluster(t)
	tc.createTopic("orders.events", 3, 3, nil)
	tc.createTopic("users.cdc", 2, 2, map[string]*string{"cleanup.policy": ptr("compact"), "min.cleanable.dirty.ratio": ptr("0.1")})
	tc.createTopic("audit", 1, 1, map[string]*string{"retention.ms": ptr("-1")})
	tc.createTopic("_schemas", 1, 1, nil)
	tc.createTopic("__lode_internal", 1, 1, nil)
	tc.produceN("orders.events", 0, 5)
	tc.produceN("orders.events", 2, 3)
	tc.produceN("users.cdc", 1, 4)

	ctx := ctxT(t)
	topics, err := tc.c.Topics(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]Topic{}
	var names []string
	for _, tp := range topics {
		byName[tp.Name] = tp
		names = append(names, tp.Name)
	}
	if !slices.Equal(names, []string{"audit", "orders.events", "users.cdc"}) {
		t.Fatalf("topics = %v", names)
	}
	o := byName["orders.events"]
	if o.Partitions != 3 || o.Replication != 3 || o.Messages != 8 || !o.RetentionKnown || o.RetentionMs != 604800000 || o.Cleanup != "delete" {
		t.Fatalf("orders.events = %+v", o)
	}
	if u := byName["users.cdc"]; u.Cleanup != "compact" || u.Messages != 4 || u.Replication != 2 {
		t.Fatalf("users.cdc = %+v", u)
	}
	if a := byName["audit"]; a.RetentionMs != RetentionInfinite || a.Messages != 0 {
		t.Fatalf("audit = %+v", a)
	}

	all, err := tc.c.Topics(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	internal := 0
	for _, tp := range all {
		if tp.Internal {
			internal++
		}
	}
	if internal < 2 || len(all) < 5 {
		t.Fatalf("with internal topics: %+v", all)
	}

	d, err := tc.c.TopicDetail(ctx, "users.cdc")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Partitions) != 2 || d.Partitions[1].Low != 0 || d.Partitions[1].High != 4 || d.Partitions[0].High != 0 {
		t.Fatalf("partitions = %+v", d.Partitions)
	}
	for _, p := range d.Partitions {
		if p.Leader < 0 || len(p.Replicas) != 2 || p.UnderReplicated() {
			t.Fatalf("partition %+v", p)
		}
	}
	var cfgs []string
	for _, c := range d.Configs {
		cfgs = append(cfgs, c.Name+"="+c.Value+"@"+c.Source)
	}
	if !slices.Contains(cfgs, "cleanup.policy=compact@topic") || !slices.Contains(cfgs, "min.cleanable.dirty.ratio=0.1@topic") {
		t.Fatalf("configs = %v", cfgs)
	}
	if slices.ContainsFunc(d.Configs, func(c Config) bool { return c.Name == "retention.ms" }) {
		t.Fatalf("default retention.ms listed as non-default: %v", cfgs)
	}
	if _, err := tc.c.TopicDetail(ctx, "nope"); !errors.Is(err, ErrTopicNotFound) {
		t.Fatalf("missing topic: %v", err)
	}
}

func TestUnderReplicated(t *testing.T) {
	d := &TopicDetail{Partitions: []Partition{
		{ID: 0, Replicas: []int32{1, 2, 3}, ISR: []int32{1, 2, 3}},
		{ID: 1, Replicas: []int32{1, 2, 3}, ISR: []int32{1}},
	}}
	if d.Partitions[0].UnderReplicated() || !d.Partitions[1].UnderReplicated() || d.UnderReplicated() != 1 {
		t.Fatal("under-replicated detection")
	}
}

func TestIsInternal(t *testing.T) {
	for name, want := range map[string]bool{
		"__consumer_offsets": true, "_schemas": true, "_confluent-metrics": true,
		"orders": false, "orders__x": false,
	} {
		if got := IsInternal(name, false); got != want {
			t.Errorf("IsInternal(%q) = %v", name, got)
		}
	}
	if !IsInternal("weird", true) {
		t.Error("flagged topic not internal")
	}
}

// eventsCluster has a 3-partition topic whose records are spaced 1 min,
// 2 min and 30 s apart per partition, the last one at now.
func eventsCluster(t *testing.T, now time.Time) *testCluster {
	tc := newTestCluster(t)
	tc.createTopic("events", 3, 1, nil)
	spacing := []time.Duration{time.Minute, 2 * time.Minute, 30 * time.Second}
	for p, step := range spacing {
		var ts []time.Time
		for i := range 20 {
			ts = append(ts, now.Add(-time.Duration(19-i)*step))
		}
		tc.produce("events", int32(p), ts...)
	}
	return tc
}

func TestResolveStartPositions(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	tc := eventsCluster(t, now)
	ctx := ctxT(t)
	mustStart := func(k StartKind, v string) Start {
		s, err := ParseStart(k, v, now)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	cases := []struct {
		name  string
		part  int32
		start Start
		want  map[int32]int64
	}{
		{"newest", AllPartitions, Newest, map[int32]int64{0: 20, 1: 20, 2: 20}},
		{"newest-3", AllPartitions, mustStart(StartNewestMinus, "3"), map[int32]int64{0: 17, 1: 17, 2: 17}},
		{"newest-100 clamps", AllPartitions, mustStart(StartNewestMinus, "100"), map[int32]int64{0: 0, 1: 0, 2: 0}},
		{"oldest", AllPartitions, mustStart(StartOldest, ""), map[int32]int64{0: 0, 1: 0, 2: 0}},
		{"oldest p1", 1, mustStart(StartOldest, ""), map[int32]int64{1: 0}},
		{"offset", 2, mustStart(StartOffset, "7"), map[int32]int64{2: 7}},
		{"offset past end", 2, mustStart(StartOffset, "99"), map[int32]int64{2: 20}},
		// Relative timestamps land on different offsets per partition:
		// 1-min spacing → 15 records back, 2-min → 7, 30 s → all of them.
		{"-15m", AllPartitions, mustStart(StartTimestamp, "-15m"), map[int32]int64{0: 4, 1: 12, 2: 0}},
		{"-2h", AllPartitions, mustStart(StartTimestamp, "-2h"), map[int32]int64{0: 0, 1: 0, 2: 0}},
		{"-1m p2", 2, mustStart(StartTimestamp, "-1m"), map[int32]int64{2: 17}},
		{"future", AllPartitions, Start{Kind: StartTimestamp, Time: now.Add(time.Hour)}, map[int32]int64{0: 20, 1: 20, 2: 20}},
	}
	for _, c := range cases {
		pos, err := tc.c.Resolve(ctx, "events", c.part, c.start)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got := pos.Starts()
		if len(got) != len(c.want) {
			t.Fatalf("%s: starts = %v, want %v", c.name, got, c.want)
		}
		for p, o := range c.want {
			if got[p] != o {
				t.Errorf("%s: partition %d starts at %d, want %d", c.name, p, got[p], o)
			}
		}
	}
	if _, err := tc.c.Resolve(ctx, "events", AllPartitions, mustStart(StartOffset, "3")); err == nil {
		t.Fatal("offset without a partition accepted")
	}
	if _, err := tc.c.Resolve(ctx, "events", 7, Newest); err == nil {
		t.Fatal("unknown partition accepted")
	}
	if _, err := tc.c.Resolve(ctx, "missing", AllPartitions, Newest); !errors.Is(err, ErrTopicNotFound) {
		t.Fatalf("missing topic: %v", err)
	}
}

func TestConsumeBounded(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	tc := eventsCluster(t, now)
	ctx := ctxT(t)

	recs, err := consumeAll(t, tc.c, ctx, ConsumeSpec{Topic: "events", Partition: AllPartitions, Start: Start{Kind: StartOldest}})
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 60 {
		t.Fatalf("oldest: %d records, want 60", len(recs))
	}
	r := recs[0]
	if r.Topic != "events" || string(r.Key) != fmt.Sprintf("k%d-%d", r.Partition, r.Offset) || r.Timestamp.IsZero() {
		t.Fatalf("record = %+v", r)
	}

	// Partition filter.
	recs, err = consumeAll(t, tc.c, ctx, ConsumeSpec{Topic: "events", Partition: 1, Start: Start{Kind: StartNewestMinus, N: 2}})
	if err != nil {
		t.Fatal(err)
	}
	if got := offsetsByPartition(recs); len(got) != 1 || !slices.Equal(got[1], []int64{18, 19}) {
		t.Fatalf("p1 newest-2: %v", got)
	}

	// A relative timestamp reads from the resolved offsets per partition.
	start, _ := ParseStart(StartTimestamp, "-15m", now)
	recs, err = consumeAll(t, tc.c, ctx, ConsumeSpec{Topic: "events", Partition: AllPartitions, Start: start})
	if err != nil {
		t.Fatal(err)
	}
	got := offsetsByPartition(recs)
	if len(got[0]) != 16 || got[0][0] != 4 || len(got[1]) != 8 || got[1][0] != 12 || len(got[2]) != 20 {
		t.Fatalf("-15m: %v", got)
	}

	// Newest with follow off reads nothing and ends.
	recs, err = consumeAll(t, tc.c, ctx, ConsumeSpec{Topic: "events", Partition: AllPartitions, Start: Newest})
	if err != nil || len(recs) != 0 {
		t.Fatalf("newest bounded: %d records, %v", len(recs), err)
	}

	// Resume from exact offsets up to explicit ends.
	recs, err = consumeAll(t, tc.c, ctx, ConsumeSpec{Topic: "events", Offsets: map[int32]int64{0: 5, 2: 18}, Until: map[int32]int64{0: 7, 2: 20}})
	if err != nil {
		t.Fatal(err)
	}
	if got := offsetsByPartition(recs); !slices.Equal(got[0], []int64{5, 6}) || !slices.Equal(got[2], []int64{18, 19}) || len(got) != 2 {
		t.Fatalf("resume: %v", got)
	}

	// Errors are reported on the error channel.
	_, err = consumeAll(t, tc.c, ctx, ConsumeSpec{Topic: "missing", Partition: AllPartitions, Start: Newest})
	if !errors.Is(err, ErrTopicNotFound) {
		t.Fatalf("missing topic: %v", err)
	}
}

func TestConsumeFollow(t *testing.T) {
	tc := newTestCluster(t)
	tc.createTopic("tail", 2, 1, nil)
	tc.produceN("tail", 0, 3) // before the tail starts: not read
	ctx, cancel := context.WithCancel(ctxT(t))
	recs, errc := tc.c.Consume(ctx, ConsumeSpec{Topic: "tail", Partition: AllPartitions, Start: Newest, Follow: true})

	// Records produced after the start positions are resolved arrive.
	produced := make(chan struct{})
	go func() {
		defer close(produced)
		time.Sleep(300 * time.Millisecond)
		tc.produceN("tail", 0, 2)
		tc.produceN("tail", 1, 1)
	}()
	var got []Record
	timeout := time.After(10 * time.Second)
	for len(got) < 3 {
		select {
		case r := <-recs:
			got = append(got, r)
		case <-timeout:
			t.Fatalf("follow: got %d records", len(got))
		}
	}
	// The consumer can see the last record before the producer has its
	// ack; returning now would close the producer under ProduceSync.
	<-produced
	if m := offsetsByPartition(got); !slices.Equal(m[0], []int64{3, 4}) || !slices.Equal(m[1], []int64{0}) {
		t.Fatalf("follow: %v", m)
	}
	cancel()
	rest, err := drain(t, recs, errc)
	if err != nil || len(rest) != 0 {
		t.Fatalf("after cancel: %v, %v", rest, err)
	}
}

func TestProduce(t *testing.T) {
	tc := newTestCluster(t)
	tc.createTopic("orders", 3, 1, nil)
	ctx := ctxT(t)

	res, err := tc.c.Produce(ctx, ProduceRecord{
		Topic: "orders", Partition: 2, Key: []byte("order-1"), Value: []byte(`{"a":1}`),
		Headers: []Header{{Key: "trace-id", Value: []byte("9f2c")}, {Key: "bin", Value: []byte{0, 1}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Partition != 2 || res.Offset != 0 || res.Timestamp.IsZero() {
		t.Fatalf("produced = %+v", res)
	}
	// The default partitioner hashes keys consistently.
	a, err := tc.c.Produce(ctx, ProduceRecord{Topic: "orders", Partition: AllPartitions, Key: []byte("same"), Value: []byte("1")})
	if err != nil {
		t.Fatal(err)
	}
	b, err := tc.c.Produce(ctx, ProduceRecord{Topic: "orders", Partition: AllPartitions, Key: []byte("same"), Value: []byte("2")})
	if err != nil || a.Partition != b.Partition || b.Offset != a.Offset+1 {
		t.Fatalf("keyed: %+v %+v %v", a, b, err)
	}

	recs, err := consumeAll(t, tc.c, ctx, ConsumeSpec{Topic: "orders", Partition: 2, Start: Start{Kind: StartOldest}})
	if err != nil {
		t.Fatal(err)
	}
	var first Record
	for _, r := range recs {
		if r.Offset == 0 {
			first = r
		}
	}
	if string(first.Key) != "order-1" || string(first.Value) != `{"a":1}` || len(first.Headers) != 2 ||
		first.Headers[0].Key != "trace-id" || string(first.Headers[0].Value) != "9f2c" || string(first.Headers[1].Value) != "\x00\x01" {
		t.Fatalf("read back %+v", first)
	}

	if _, err := tc.c.Produce(ctx, ProduceRecord{Topic: "orders", Partition: 9, Value: []byte("x")}); err == nil {
		t.Fatal("unknown partition accepted")
	}
	if _, err := tc.c.Produce(ctx, ProduceRecord{Topic: "nope", Partition: AllPartitions, Value: []byte("x")}); !errors.Is(err, ErrTopicNotFound) {
		t.Fatalf("missing topic: %v", err)
	}
}

func TestProduceReadOnly(t *testing.T) {
	tc := newTestCluster(t, func(o *Options) { o.ReadOnly = true })
	tc.createTopic("orders", 1, 1, nil)
	if _, err := tc.c.Produce(ctxT(t), ProduceRecord{Topic: "orders", Partition: AllPartitions, Value: []byte("x")}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("read-only produce: %v", err)
	}
	ends, err := tc.adm.ListEndOffsets(ctxT(t), "orders")
	if err != nil {
		t.Fatal(err)
	}
	if o, _ := ends.Lookup("orders", 0); o.Offset != 0 {
		t.Fatalf("read-only connection wrote a record: end offset %d", o.Offset)
	}
}

// SPEC §11: browsing creates no consumer group and commits nothing.
func TestBrowsingCreatesNoConsumerGroup(t *testing.T) {
	now := time.Now()
	tc := eventsCluster(t, now)
	ctx := ctxT(t)
	before, err := tc.adm.ListGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := tc.c.Topics(ctx, true); err != nil {
		t.Fatal(err)
	}
	if _, err := tc.c.TopicDetail(ctx, "events"); err != nil {
		t.Fatal(err)
	}
	for _, k := range StartKinds {
		s, _ := ParseStart(k, map[StartKind]string{StartNewestMinus: "5", StartOffset: "3", StartTimestamp: "-10m"}[k], now)
		part := AllPartitions
		if k == StartOffset {
			part = 1
		}
		if _, err := consumeAll(t, tc.c, ctx, ConsumeSpec{Topic: "events", Partition: part, Start: s}); err != nil {
			t.Fatalf("%v: %v", k, err)
		}
	}
	fctx, cancel := context.WithCancel(ctx)
	recs, errc := tc.c.Consume(fctx, ConsumeSpec{Topic: "events", Partition: AllPartitions, Start: Start{Kind: StartOldest}, Follow: true})
	for range 10 {
		<-recs
	}
	cancel()
	if _, err := drain(t, recs, errc); err != nil {
		t.Fatal(err)
	}

	after, err := tc.adm.ListGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(before.Groups(), after.Groups()) || len(after.Groups()) != 0 {
		t.Fatalf("consumer groups changed: before %v, after %v", before.Groups(), after.Groups())
	}
}

// Cancelling a consumer stops every goroutine it started.
func TestConsumeNoGoroutineLeak(t *testing.T) {
	tc := newTestCluster(t)
	tc.createTopic("leak", 2, 1, nil)
	tc.produceN("leak", 0, 50)
	ctx := ctxT(t)
	// Warm up the shared client's connections.
	if _, err := tc.c.Topics(ctx, false); err != nil {
		t.Fatal(err)
	}
	if _, err := consumeAll(t, tc.c, ctx, ConsumeSpec{Topic: "leak", Partition: AllPartitions, Start: Start{Kind: StartOldest}}); err != nil {
		t.Fatal(err)
	}
	settle := func() int {
		time.Sleep(50 * time.Millisecond)
		return runtime.NumGoroutine()
	}
	base := settle()
	for i := range 10 {
		cctx, cancel := context.WithCancel(ctx)
		recs, errc := tc.c.Consume(cctx, ConsumeSpec{Topic: "leak", Partition: AllPartitions, Start: Start{Kind: StartOldest}, Follow: true})
		if i%2 == 0 {
			<-recs // cancel mid-read on some, before the first record on others
		}
		cancel()
		if _, err := drain(t, recs, errc); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	n := settle()
	for n > base+2 && time.Now().Before(deadline) {
		n = settle()
	}
	if n > base+2 {
		buf := make([]byte, 1<<20)
		t.Fatalf("goroutines: %d before, %d after\n%s", base, n, buf[:runtime.Stack(buf, true)])
	}
}

// M5 Part A: a bounded read ends as soon as every partition reached its
// end offset, also when the last offsets are transaction markers (which
// are never delivered), instead of waiting for an idle timeout.
func TestConsumeBoundedEndsAtTransactionMarkers(t *testing.T) {
	tc := newTestCluster(t)
	tc.createTopic("txn", 2, 1, nil)
	tc.produceN("txn", 1, 2) // plain records on partition 1
	txp, err := kgo.NewClient(kgo.SeedBrokers(tc.kc.ListenAddrs()...), kgo.TransactionalID("lode-test-txn"),
		kgo.RecordPartitioner(kgo.ManualPartitioner()))
	if err != nil {
		t.Fatal(err)
	}
	defer txp.Close()
	ctx := ctxT(t)
	if err := txp.BeginTransaction(); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if err := txp.ProduceSync(ctx, &kgo.Record{Topic: "txn", Partition: 0, Value: fmt.Appendf(nil, "tx-%d", i)}).FirstErr(); err != nil {
			t.Fatal(err)
		}
	}
	if err := txp.EndTransaction(ctx, kgo.TryCommit); err != nil {
		t.Fatal(err)
	}
	ends, err := tc.adm.ListEndOffsets(ctx, "txn")
	if err != nil {
		t.Fatal(err)
	}
	if o, _ := ends.Lookup("txn", 0); o.Offset != 4 {
		t.Fatalf("partition 0 ends at %d, want 4 (3 records + commit marker)", o.Offset)
	}

	start := time.Now()
	recs, err := consumeAll(t, tc.c, ctx, ConsumeSpec{Topic: "txn", Partition: AllPartitions, Start: Start{Kind: StartOldest}})
	if err != nil {
		t.Fatal(err)
	}
	if got := offsetsByPartition(recs); !slices.Equal(got[0], []int64{0, 1, 2}) || !slices.Equal(got[1], []int64{0, 1}) {
		t.Fatalf("read %v (markers must not be delivered)", got)
	}
	if took := time.Since(start); took > 1500*time.Millisecond {
		t.Fatalf("bounded read took %s: it waited for a timeout instead of ending at the marker", took)
	}
}
