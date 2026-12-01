package kafka

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"

	"github.com/aurelius15/lode/internal/config"
)

// groupRequests counts the groups the cluster is asked to describe
// (DescribeGroups, ConsumerGroupDescribe) and to fetch offsets for.
type groupRequests struct {
	mu        sync.Mutex
	described []string
	fetched   []string
	next      []string // groups described with ConsumerGroupDescribe
}

func (r *groupRequests) watch(kc *kfake.Cluster) {
	kc.ControlKey(int16(kmsg.DescribeGroups), func(req kmsg.Request) (kmsg.Response, error, bool) {
		kc.KeepControl()
		r.mu.Lock()
		r.described = append(r.described, req.(*kmsg.DescribeGroupsRequest).Groups...)
		r.mu.Unlock()
		return nil, nil, false
	})
	kc.ControlKey(int16(kmsg.ConsumerGroupDescribe), func(req kmsg.Request) (kmsg.Response, error, bool) {
		kc.KeepControl()
		r.mu.Lock()
		r.next = append(r.next, req.(*kmsg.ConsumerGroupDescribeRequest).Groups...)
		r.mu.Unlock()
		return nil, nil, false
	})
	kc.ControlKey(int16(kmsg.OffsetFetch), func(req kmsg.Request) (kmsg.Response, error, bool) {
		kc.KeepControl()
		of := req.(*kmsg.OffsetFetchRequest)
		r.mu.Lock()
		if len(of.Groups) == 0 {
			r.fetched = append(r.fetched, of.Group)
		}
		for _, g := range of.Groups {
			r.fetched = append(r.fetched, g.Group)
		}
		r.mu.Unlock()
		return nil, nil, false
	})
}

func (r *groupRequests) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.described, r.fetched, r.next = nil, nil, nil
}

func (r *groupRequests) get() (described, fetched, next []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Sorted(slices.Values(r.described)), slices.Sorted(slices.Values(r.fetched)), slices.Sorted(slices.Values(r.next))
}

// M7 follow-up: a refresh on a cluster with more groups than the limit
// describes and fetches offsets for at most the limit — groups with
// members first, then Empty ones by id — and lists the rest from
// ListGroups; within the limit nothing changes.
func TestGroupsLagLimit(t *testing.T) {
	tc := lagCluster(t) // "lagging": Empty, lag 10
	for _, g := range []string{"empty-a", "empty-b", "empty-c"} {
		tc.commit(g, map[string]map[int32]int64{"orders": {0: 4}})
	}
	leave := tc.join("zz-live", "payments")
	defer leave()
	var reqs groupRequests
	reqs.watch(tc.kc)
	defer func(n int) { groupLagLimit = n }(groupLagLimit)
	groupLagLimit = 3

	ctx := ctxT(t)
	groups, err := tc.c.Groups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]GroupSummary{}
	var ids []string
	for _, g := range groups {
		byID[g.ID] = g
		ids = append(ids, g.ID)
	}
	if !slices.Equal(ids, []string{"empty-a", "empty-b", "empty-c", "lagging", "zz-live"}) {
		t.Fatalf("groups = %v", ids)
	}
	for _, id := range []string{"zz-live", "empty-a", "empty-b"} {
		if g := byID[id]; g.NotDescribed || g.Err != nil || len(g.Topics) == 0 {
			t.Errorf("%s should be described: %+v", id, g)
		}
	}
	if g := byID["empty-a"]; g.Lag != 6 || g.Members != 0 || g.State != StateEmpty {
		t.Errorf("empty-a = %+v", g)
	}
	if g := byID["zz-live"]; g.State != StateStable || g.Members != 1 {
		t.Errorf("zz-live = %+v", g)
	}
	for _, id := range []string{"empty-c", "lagging"} {
		g := byID[id]
		if !g.NotDescribed || g.State != StateEmpty || g.Kind != KindClassic || g.Members != Unknown || g.Lag != Unknown || g.Topics != nil {
			t.Errorf("%s should only be listed: %+v", id, g)
		}
	}
	described, fetched, _ := reqs.get()
	want := []string{"empty-a", "empty-b", "zz-live"}
	if !slices.Equal(slices.Compact(described), want) || !slices.Equal(slices.Compact(fetched), want) {
		t.Fatalf("described %v, fetched offsets of %v; want only %v", described, fetched, want)
	}

	// A group beyond the limit is still described in full on its own.
	d, err := tc.c.GroupDetail(ctx, "lagging")
	if err != nil || d.NotDescribed || d.Lag != 10 {
		t.Fatalf("detail of a listed group: %v %+v", err, d)
	}

	// Within the limit every group is described, as before.
	groupLagLimit = 5
	reqs.reset()
	groups, err = tc.c.Groups(ctx)
	if err != nil || len(groups) != 5 || slices.ContainsFunc(groups, func(g GroupSummary) bool { return g.NotDescribed }) {
		t.Fatalf("within the limit: %v %+v", err, groups)
	}
	if described, _, _ := reqs.get(); len(slices.Compact(described)) != 5 {
		t.Fatalf("within the limit described %v", described)
	}
}

func TestLagSubsetOrder(t *testing.T) {
	listed := map[string]listedGroup{
		"a-dead":   {state: StateDead},
		"b-empty":  {state: StateEmpty},
		"c-stable": {state: StateStable},
		"d-old":    {state: ""}, // brokers before 2.6 report no state
		"e-empty":  {state: StateEmpty},
		"f-rebal":  {state: "PreparingRebalance"},
	}
	got := slices.Sorted(func(yield func(string) bool) {
		for id := range lagSubset(listed, 4) {
			if !yield(id) {
				return
			}
		}
	})
	if want := []string{"b-empty", "c-stable", "d-old", "f-rebal"}; !slices.Equal(got, want) {
		t.Fatalf("subset = %v, want %v", got, want)
	}
	if len(lagSubset(listed, 6)) != 6 {
		t.Fatal("a cluster within the limit lost groups")
	}
}

// M7 follow-up (M5 gap): groups of the KIP-848 consumer protocol — those
// ListGroups reports with type "consumer" — are described with
// ConsumerGroupDescribe (DescribeGroups reports them as missing), next to
// classic groups described with DescribeGroups.
func TestGroupsConsumerProtocol(t *testing.T) {
	kc := kfake.MustCluster(kfake.NumBrokers(1), kfake.SeedTopics(3, "orders"),
		kfake.BrokerConfigs(map[string]string{"group.consumer.heartbeat.interval.ms": "100"}))
	t.Cleanup(kc.Close)
	c, err := Open(&config.Connection{Name: "k", Type: config.TypeKafka, Brokers: kc.ListenAddrs(), Valid: true}, Options{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	pro, err := kgo.NewClient(kgo.SeedBrokers(kc.ListenAddrs()...), kgo.RecordPartitioner(kgo.ManualPartitioner()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pro.Close)
	ctx := ctxT(t)
	for p := range int32(3) {
		for range 4 {
			if err := pro.ProduceSync(ctx, &kgo.Record{Topic: "orders", Partition: p, Value: []byte("v")}).FirstErr(); err != nil {
				t.Fatal(err)
			}
		}
	}
	adm := kadm.NewClient(pro)
	// A classic group with a commit, for contrast.
	var os kadm.Offsets
	os.AddOffset("orders", 0, 1, -1)
	if err := adm.CommitAllOffsets(ctx, "classic-group", os); err != nil {
		t.Fatal(err)
	}

	// A member of a KIP-848 group (the broker assigns the partitions).
	member, err := kgo.NewClient(kgo.SeedBrokers(kc.ListenAddrs()...), kgo.ConsumerGroup("next-gen"), kgo.ConsumeTopics("orders"),
		kgo.ServerSideBalancer(), kgo.ClientID("kip848-client"), kgo.DisableAutoCommit(),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	pctx, stop := context.WithCancel(context.Background())
	polled := make(chan struct{})
	go func() {
		defer close(polled)
		committed := false
		for pctx.Err() == nil {
			fs := member.PollFetches(pctx)
			if !committed && fs.NumRecords() > 0 {
				// Commit something so the group has a lag on p0.
				offs := map[string]map[int32]kgo.EpochOffset{"orders": {0: {Epoch: -1, Offset: 3}}}
				member.CommitOffsetsSync(pctx, offs, func(_ *kgo.Client, _ *kmsg.OffsetCommitRequest, _ *kmsg.OffsetCommitResponse, err error) {
					committed = err == nil
				})
			}
		}
	}()
	defer func() {
		stop()
		<-polled
		member.Close()
	}()
	if _, err := kc.WaitGroupStable(ctx, "next-gen", 1); err != nil {
		t.Fatalf("the KIP-848 group did not become Stable: %v", err)
	}

	var reqs groupRequests
	reqs.watch(kc)
	var d *GroupDetail
	deadline := time.Now().Add(10 * time.Second)
	for {
		d, err = c.GroupDetail(ctx, "next-gen")
		if err == nil && len(d.MemberList) == 1 && len(d.MemberList[0].Assigned["orders"]) == 3 && d.Lag >= 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("next-gen: %v %+v", err, d)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if d.Kind != KindConsumer || d.ProtocolType != KindConsumer || d.State != StateStable || d.Members != 1 || d.Err != nil ||
		!slices.Equal(d.Topics, []string{"orders"}) || d.Lag != 1 {
		t.Fatalf("next-gen summary = %+v", d.GroupSummary)
	}
	m := d.MemberList[0]
	if m.ClientID != "kip848-client" || m.ID == "" || m.Host == "" || !slices.Equal(m.Assigned["orders"], []int32{0, 1, 2}) {
		t.Fatalf("member = %+v", m)
	}
	for _, p := range d.Partitions {
		if p.Member != m.ID || p.ClientID != "kip848-client" || p.End != 4 {
			t.Errorf("partition %d = %+v", p.Partition, p)
		}
	}
	if p := d.Partitions[0]; p.Committed != 3 || p.Lag != 1 || d.Partitions[1].Committed != NoOffset {
		t.Errorf("partitions = %+v", d.Partitions)
	}

	groups, err := c.Groups(ctx)
	if err != nil || len(groups) != 2 || groups[0].ID != "classic-group" || groups[1].ID != "next-gen" ||
		groups[0].Kind != KindClassic || groups[1].Kind != KindConsumer || groups[1].Members != 1 {
		t.Fatalf("groups = %v %+v", err, groups)
	}
	described, _, next := reqs.get()
	if slices.Contains(described, "next-gen") || !slices.Contains(next, "next-gen") || slices.Contains(next, "classic-group") ||
		!slices.Contains(described, "classic-group") {
		t.Fatalf("DescribeGroups %v, ConsumerGroupDescribe %v", described, next)
	}
}
