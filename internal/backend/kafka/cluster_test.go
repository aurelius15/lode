package kafka

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"

	"github.com/aurelius15/lode/internal/config"
)

// newTestClusterOn is newTestCluster on a kfake cluster built by the test.
func newTestClusterOn(t *testing.T, kc *kfake.Cluster) *testCluster {
	t.Helper()
	c, err := Open(&config.Connection{Name: "k", Type: config.TypeKafka, Brokers: kc.ListenAddrs(), Valid: true}, Options{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	pro, err := kgo.NewClient(kgo.SeedBrokers(kc.ListenAddrs()...))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pro.Close)
	return &testCluster{t: t, kc: kc, c: c, adm: kadm.NewClient(pro), pro: pro}
}

func TestCluster(t *testing.T) {
	kc := kfake.MustCluster(kfake.NumBrokers(3), kfake.ClusterID("lode-test-cluster"))
	t.Cleanup(kc.Close)
	tc := newTestClusterOn(t, kc)
	tc.createTopic("orders.events", 3, 3, nil)
	tc.createTopic("users.cdc", 2, 2, nil)

	ctx := ctxT(t)
	info, err := tc.c.Cluster(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.ID != "lode-test-cluster" || info.Topics != 2 || info.Partitions != 5 || info.UnderReplicated != 0 || info.Offline != 0 {
		t.Fatalf("info = %+v", info)
	}
	if len(info.Brokers) != 3 {
		t.Fatalf("brokers = %+v", info.Brokers)
	}
	addrs := map[string]bool{}
	for _, a := range kc.ListenAddrs() {
		addrs[a] = true
	}
	ver, err := tc.c.Version(ctx)
	if err != nil {
		t.Fatal(err)
	}
	leaders, replicas, controller := 0, 0, false
	for i, b := range info.Brokers {
		if i > 0 && b.ID <= info.Brokers[i-1].ID {
			t.Fatalf("brokers not sorted by id: %+v", info.Brokers)
		}
		if !addrs[b.Addr()] || b.Rack != "krack" || b.Version != ver || b.VersionErr != nil || b.Unavailable || b.OutOfSync != 0 {
			t.Fatalf("broker = %+v (addrs %v, version %q)", b, kc.ListenAddrs(), ver)
		}
		leaders += b.Leaders
		replicas += b.Replicas
		controller = controller || b.ID == info.Controller
	}
	if leaders != 5 || replicas != 3*3+2*2 {
		t.Fatalf("leaders %d, replicas %d", leaders, replicas)
	}
	if !controller {
		t.Fatalf("controller %d is not a broker", info.Controller)
	}
	if info.Version != ver || info.VersionErr != nil {
		t.Fatalf("version %q (%v), want %q", info.Version, info.VersionErr, ver)
	}
}

// A broker that does not answer ApiVersions leaves only its own version
// unknown.
func TestClusterBrokerWithoutVersion(t *testing.T) {
	kc := kfake.MustCluster(kfake.NumBrokers(3))
	t.Cleanup(kc.Close)
	tc := newTestClusterOn(t, kc)
	tc.createTopic("orders.events", 3, 3, nil)
	const down = int32(1)
	kc.ControlKey(int16(kmsg.ApiVersions), func(req kmsg.Request) (kmsg.Response, error, bool) {
		kc.KeepControl()
		// Only kadm's own ApiVersions requests: the client's connection
		// handshake ("kgo") keeps working.
		if r, ok := req.(*kmsg.ApiVersionsRequest); ok && r.ClientSoftwareName == "kadm" && kc.CurrentNode() == down {
			return nil, errors.New("broker unavailable"), true
		}
		return nil, nil, false
	})
	info, err := tc.c.Cluster(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Brokers) != 3 || info.Version == "" || info.VersionErr != nil {
		t.Fatalf("info = %+v", info)
	}
	for _, b := range info.Brokers {
		if (b.ID == down) != (b.VersionErr != nil) || (b.ID == down) != (b.Version == "") {
			t.Fatalf("broker %d: version %q, err %v", b.ID, b.Version, b.VersionErr)
		}
	}
}

func brokerMeta(id int32, port int32, rack string) kadm.BrokerDetail {
	b := kadm.BrokerDetail{NodeID: id, Host: "localhost", Port: port}
	if rack != "" {
		b.Rack = &rack
	}
	return b
}

func partitions(ps ...kadm.PartitionDetail) kadm.PartitionDetails {
	out := kadm.PartitionDetails{}
	for i, p := range ps {
		p.Partition = int32(i)
		out[p.Partition] = p
	}
	return out
}

func TestSummarize(t *testing.T) {
	md := kadm.Metadata{
		Cluster:    "c1",
		Controller: 2,
		Brokers:    kadm.BrokerDetails{brokerMeta(2, 9094, ""), brokerMeta(1, 9093, "rack-a")},
		Topics: kadm.TopicDetails{
			"a": {Topic: "a", Partitions: partitions(
				kadm.PartitionDetail{Leader: 1, Replicas: []int32{1, 2}, ISR: []int32{1, 2}},
				kadm.PartitionDetail{Leader: 1, Replicas: []int32{1, 2}, ISR: []int32{1}}, // 2 out of sync
			)},
			"b": {Topic: "b", Partitions: partitions(
				kadm.PartitionDetail{Leader: -1, Replicas: []int32{3}, ISR: []int32{}}, // offline, broker 3 is gone
				kadm.PartitionDetail{Leader: 2, Replicas: []int32{2, 3}, ISR: []int32{2}},
			)},
			"__consumer_offsets": {Topic: "__consumer_offsets", IsInternal: true, Partitions: partitions(
				kadm.PartitionDetail{Leader: 2, Replicas: []int32{2, 1}, ISR: []int32{2, 1}},
			)},
		},
	}
	down := errors.New("connection refused")
	info := summarize(md, map[int32]brokerVersion{1: {guess: "3.8"}, 2: {err: down}}, errNoVersion)
	if info.ID != "c1" || info.Controller != 2 || info.Topics != 3 || info.Partitions != 5 ||
		info.UnderReplicated != 3 || info.Offline != 1 || info.Version != "3.8" || info.VersionErr != nil {
		t.Fatalf("info = %+v", info)
	}
	got := ""
	for _, b := range info.Brokers {
		got += fmt.Sprintf("%d %s %q %q %v L%d R%d O%d %v; ", b.ID, b.Addr(), b.Rack, b.Version, b.VersionErr, b.Leaders, b.Replicas, b.OutOfSync, b.Unavailable)
	}
	want := `1 localhost:9093 "rack-a" "3.8" <nil> L2 R3 O0 false; ` +
		`2 localhost:9094 "" "" connection refused L2 R4 O1 false; ` +
		`3  "" "" <nil> L0 R2 O2 true; `
	if got != want {
		t.Fatalf("brokers\n got %s\nwant %s", got, want)
	}

	// Brokers that differ: every guess, in broker order.
	info = summarize(md, map[int32]brokerVersion{1: {guess: "3.9"}, 2: {guess: "3.8"}}, errNoVersion)
	if info.Version != "3.9, 3.8" {
		t.Fatalf("mixed version %q", info.Version)
	}
	// No answer at all: the version is unknown, with the reason.
	info = summarize(md, nil, down)
	if info.Version != "" || !errors.Is(info.VersionErr, down) || !errors.Is(info.Brokers[0].VersionErr, down) {
		t.Fatalf("no versions: %q %v", info.Version, info.VersionErr)
	}
	// No controller reported.
	md.Controller = -1
	if info := summarize(md, nil, errNoVersion); info.Controller != NoBroker {
		t.Fatalf("controller %d", info.Controller)
	}
}

func TestBrokerAddr(t *testing.T) {
	b := Broker{ID: 1, Host: "::1", Port: 9092}
	if b.Addr() != net.JoinHostPort("::1", strconv.Itoa(9092)) || b.Addr() != "[::1]:9092" {
		t.Fatalf("addr %q", b.Addr())
	}
	if (Broker{ID: 4, Unavailable: true}).Addr() != "" {
		t.Fatal("unavailable broker has an address")
	}
}
