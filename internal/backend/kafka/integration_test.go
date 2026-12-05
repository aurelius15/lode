//go:build integration

// Integration tests against the compose Kafka (`make it`, which seeds it
// with tools/kafkaseed).

package kafka

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/aurelius15/lode/internal/config"
)

const itBroker = "localhost:19092"

// itGroupPrefix starts the name of every consumer group the integration
// tests create (itGroup here, the offset-reset wizard's in internal/tui);
// lode never names a group itself. make it runs the packages at the same
// time against the one compose Kafka, so the checks that browsing created
// no group (SPEC §11) leave these out.
const itGroupPrefix = "lode-it-"

// newGroups returns the groups in after that are not in before, other
// than those of tests running meanwhile (itGroupPrefix).
func newGroups(before, after []string) []string {
	var added []string
	for _, g := range after {
		if !strings.HasPrefix(g, itGroupPrefix) && !slices.Contains(before, g) {
			added = append(added, g)
		}
	}
	return added
}

func itClient(t *testing.T) (*Client, *kadm.Client, *kgo.Client) {
	t.Helper()
	if os.Getenv("LODE_TEST_PASSWORD") == "" {
		t.Skip("LODE_TEST_PASSWORD not set (run via make it)")
	}
	c, err := Open(&config.Connection{Name: "kafka-it", Type: config.TypeKafka, Brokers: []string{itBroker}, Valid: true}, Options{Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	pro, err := kgo.NewClient(kgo.SeedBrokers(itBroker), kgo.RecordPartitioner(kgo.ManualPartitioner()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pro.Close)
	return c, kadm.NewClient(pro), pro
}

func TestIntegrationSeededTopics(t *testing.T) {
	c, adm, _ := itClient(t)
	ctx := ctxT(t)
	topics, err := c.Topics(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]Topic{}
	for _, tp := range topics {
		byName[tp.Name] = tp
		if tp.Internal {
			t.Errorf("internal topic %s listed", tp.Name)
		}
	}
	o, ok := byName["lode.orders"]
	if !ok || o.Partitions != 6 || o.Replication != 1 || o.Messages < 600 || !o.RetentionKnown || o.Cleanup != "delete" {
		t.Fatalf("lode.orders = %+v (seeded?)", o)
	}
	if u := byName["lode.users.cdc"]; u.Cleanup != "compact" {
		t.Fatalf("lode.users.cdc = %+v", u)
	}
	all, err := c.Topics(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(all, func(tp Topic) bool { return tp.Name == "__consumer_offsets" && tp.Internal }) {
		t.Fatal("__consumer_offsets missing with includeInternal")
	}
	d, err := c.TopicDetail(ctx, "lode.users.cdc")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Partitions) != 3 || d.UnderReplicated() != 0 || !slices.ContainsFunc(d.Configs, func(c Config) bool {
		return c.Name == "cleanup.policy" && c.Value == "compact" && c.Source == "topic"
	}) {
		t.Fatalf("detail = %+v", d)
	}
	// The seed's lagging group (for M5) has committed offsets.
	offs, err := adm.FetchOffsets(ctx, "lode-seed-lagging")
	if err != nil || len(offs["lode.orders"]) != 6 {
		t.Fatalf("lagging group offsets: %v %v", offs, err)
	}
}

func TestIntegrationBrowseAndProduce(t *testing.T) {
	c, adm, pro := itClient(t)
	ctx := ctxT(t)
	topic := fmt.Sprintf("lode-it-%d", time.Now().UnixNano())
	if _, err := adm.CreateTopic(ctx, 3, 1, nil, topic); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = adm.DeleteTopic(context.Background(), topic) })
	before, err := adm.ListGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Records spaced 1 min, 2 min and 30 s apart per partition, ending now.
	now := time.Now().Truncate(time.Millisecond)
	var rs []*kgo.Record
	for p, step := range []time.Duration{time.Minute, 2 * time.Minute, 30 * time.Second} {
		for i := range 20 {
			rs = append(rs, &kgo.Record{Topic: topic, Partition: int32(p), Timestamp: now.Add(-time.Duration(19-i) * step),
				Key: fmt.Appendf(nil, "k%d-%d", p, i), Value: fmt.Appendf(nil, `{"p":%d,"i":%d}`, p, i)})
		}
	}
	if err := pro.ProduceSync(ctx, rs...).FirstErr(); err != nil {
		t.Fatal(err)
	}

	start, _ := ParseStart(StartTimestamp, "-15m", now)
	cases := []struct {
		name  string
		part  int32
		start Start
		want  map[int32]int64
	}{
		{"newest", AllPartitions, Newest, map[int32]int64{0: 20, 1: 20, 2: 20}},
		{"newest-3", AllPartitions, Start{Kind: StartNewestMinus, N: 3}, map[int32]int64{0: 17, 1: 17, 2: 17}},
		{"oldest", AllPartitions, Start{Kind: StartOldest}, map[int32]int64{0: 0, 1: 0, 2: 0}},
		{"offset", 2, Start{Kind: StartOffset, N: 7}, map[int32]int64{2: 7}},
		{"-15m", AllPartitions, start, map[int32]int64{0: 4, 1: 12, 2: 0}},
	}
	for _, tc := range cases {
		pos, err := c.Resolve(ctx, topic, tc.part, tc.start)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := pos.Starts(); fmt.Sprint(got) != fmt.Sprint(tc.want) {
			t.Errorf("%s: starts = %v, want %v", tc.name, got, tc.want)
		}
	}

	recs, err := consumeAll(t, c, ctx, ConsumeSpec{Topic: topic, Partition: AllPartitions, Start: start})
	if err != nil {
		t.Fatal(err)
	}
	if got := offsetsByPartition(recs); len(got[0]) != 16 || len(got[1]) != 8 || len(got[2]) != 20 {
		t.Fatalf("-15m read: %v", got)
	}
	recs, err = consumeAll(t, c, ctx, ConsumeSpec{Topic: topic, Partition: 1, Start: Start{Kind: StartNewestMinus, N: 2}})
	if err != nil || fmt.Sprint(offsetsByPartition(recs)) != "map[1:[18 19]]" {
		t.Fatalf("p1 newest-2: %v %v", offsetsByPartition(recs), err)
	}

	// Follow: a produced record (with headers, to an explicit partition)
	// reaches a tail that started before it.
	fctx, cancel := context.WithCancel(ctx)
	defer cancel()
	tail, errc := c.Consume(fctx, ConsumeSpec{Topic: topic, Partition: AllPartitions, Start: Newest, Follow: true})
	time.Sleep(time.Second) // the tail resolves "newest" before the produce
	res, err := c.Produce(ctx, ProduceRecord{Topic: topic, Partition: 1, Key: []byte("live"), Value: []byte("hello"),
		Headers: []Header{{Key: "trace-id", Value: []byte("9f2c")}}})
	if err != nil || res.Partition != 1 || res.Offset != 20 {
		t.Fatalf("produce: %+v %v", res, err)
	}
	select {
	case r := <-tail:
		if r.Partition != 1 || r.Offset != 20 || string(r.Key) != "live" || len(r.Headers) != 1 || string(r.Headers[0].Value) != "9f2c" {
			t.Fatalf("tail got %+v", r)
		}
	case err := <-errc:
		t.Fatalf("tail: %v", err)
	case <-time.After(15 * time.Second):
		t.Fatal("tail did not receive the produced record")
	}
	cancel()
	if _, err := drain(t, tail, errc); err != nil {
		t.Fatal(err)
	}

	// SPEC §11: browsing created no consumer group.
	after, err := adm.ListGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if added := newGroups(before.Groups(), after.Groups()); len(added) > 0 {
		t.Fatalf("browsing created consumer groups %v: before %v, after %v", added, before.Groups(), after.Groups())
	}
}
