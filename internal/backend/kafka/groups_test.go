package kafka

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
)

// commit commits offsets for group from outside it ("topic/partition" →
// offset), like kafka-consumer-groups.
func (tc *testCluster) commit(group string, offs map[string]map[int32]int64) {
	tc.t.Helper()
	var os kadm.Offsets
	for t, ps := range offs {
		for p, o := range ps {
			os.AddOffset(t, p, o, -1)
		}
	}
	if err := tc.adm.CommitAllOffsets(ctxT(tc.t), group, os); err != nil {
		tc.t.Fatalf("commit %s: %v", group, err)
	}
}

// committed returns a group's committed offsets.
func (tc *testCluster) committed(group string) map[string]map[int32]int64 {
	tc.t.Helper()
	got, err := tc.adm.FetchOffsets(ctxT(tc.t), group)
	if err != nil {
		tc.t.Fatal(err)
	}
	out := map[string]map[int32]int64{}
	got.Each(func(o kadm.OffsetResponse) {
		if out[o.Topic] == nil {
			out[o.Topic] = map[int32]int64{}
		}
		out[o.Topic][o.Partition] = o.At
	})
	return out
}

// join starts a consumer group member on topic and waits until the group
// is Stable; the returned func makes it leave.
func (tc *testCluster) join(group, topic string) func() {
	tc.t.Helper()
	cl, err := kgo.NewClient(kgo.SeedBrokers(tc.kc.ListenAddrs()...), kgo.ConsumerGroup(group), kgo.ConsumeTopics(topic),
		kgo.ClientID("live-client"), kgo.DisableAutoCommit())
	if err != nil {
		tc.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			cl.PollFetches(ctx)
		}
	}()
	leave := func() {
		cancel()
		<-done
		cl.Close()
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		ds, err := tc.adm.DescribeGroups(ctxT(tc.t), group)
		if d := ds[group]; err == nil && d.State == StateStable && len(d.AssignedPartitions()) > 0 {
			return leave
		}
		if time.Now().After(deadline) {
			leave()
			tc.t.Fatalf("group %s did not become Stable: %+v %v", group, ds[group], err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// lagCluster has an Empty group "lagging" with commits on some partitions
// of two topics.
func lagCluster(t *testing.T, opts ...func(*Options)) *testCluster {
	tc := newTestCluster(t, opts...)
	tc.createTopic("orders", 3, 1, nil)
	tc.createTopic("payments", 2, 1, nil)
	tc.produceN("orders", 0, 10)
	tc.produceN("orders", 1, 5)
	tc.produceN("payments", 0, 4)
	tc.produceN("payments", 1, 4)
	tc.commit("lagging", map[string]map[int32]int64{"orders": {0: 3, 1: 5}, "payments": {0: 1}})
	return tc
}

func TestGroupsWithLag(t *testing.T) {
	tc := lagCluster(t)
	ctx := ctxT(t)
	leave := tc.join("live", "payments")
	defer leave()

	groups, err := tc.c.Groups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 2 || groups[0].ID != "lagging" || groups[1].ID != "live" {
		t.Fatalf("groups = %+v", groups)
	}
	lag := groups[0]
	// orders p0 7 + p1 0 + payments p0 3; partitions without a commit
	// (orders p2, payments p1) are not counted.
	if lag.State != StateEmpty || lag.Members != 0 || lag.Lag != 10 || !slices.Equal(lag.Topics, []string{"orders", "payments"}) ||
		lag.Kind != KindClassic || lag.Err != nil {
		t.Fatalf("lagging = %+v", lag)
	}
	live := groups[1]
	if live.State != StateStable || live.Members != 1 || live.Lag != Unknown || !slices.Equal(live.Topics, []string{"payments"}) {
		t.Fatalf("live = %+v", live)
	}

	d, err := tc.c.GroupDetail(ctx, "lagging")
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, p := range d.Partitions {
		rows = append(rows, fmt.Sprintf("%s/%d %d %d %d", p.Topic, p.Partition, p.Committed, p.End, p.Lag))
	}
	want := []string{"orders/0 3 10 7", "orders/1 5 5 0", "orders/2 -1 0 -1", "payments/0 1 4 3", "payments/1 -1 4 -1"}
	if !slices.Equal(rows, want) {
		t.Fatalf("partitions =\n%s\nwant\n%s", strings.Join(rows, "\n"), strings.Join(want, "\n"))
	}

	d, err = tc.c.GroupDetail(ctx, "live")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.MemberList) != 1 || d.MemberList[0].ClientID != "live-client" || d.MemberList[0].Host == "" ||
		!slices.Equal(d.MemberList[0].Assigned["payments"], []int32{0, 1}) {
		t.Fatalf("members = %+v", d.MemberList)
	}
	for _, p := range d.Partitions {
		if p.Topic != "payments" || p.Member != d.MemberList[0].ID || p.ClientID != "live-client" || p.Committed != NoOffset || p.Lag != Unknown || p.End != 4 {
			t.Fatalf("live partition %+v", p)
		}
	}

	if _, err := tc.c.GroupDetail(ctx, "nope"); !errors.Is(err, ErrGroupNotFound) {
		t.Fatalf("missing group: %v", err)
	}
}

// Reading groups and planning resets never creates a group or commits.
func TestGroupsReadOnlyEffects(t *testing.T) {
	tc := lagCluster(t)
	ctx := ctxT(t)
	before, err := tc.adm.ListGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tc.c.Groups(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := tc.c.GroupDetail(ctx, "lagging"); err != nil {
		t.Fatal(err)
	}
	if _, err := tc.c.PlanReset(ctx, "lagging", ResetSpec{Partition: AllPartitions, Target: ResetEarliest}); err != nil {
		t.Fatal(err)
	}
	if _, err := tc.c.PlanReset(ctx, "other", ResetSpec{Partition: AllPartitions, Target: ResetEarliest}); !errors.Is(err, ErrGroupNotEmpty) {
		t.Fatalf("plan for a missing group: %v", err)
	}
	after, err := tc.adm.ListGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(before.Groups(), after.Groups()) {
		t.Fatalf("groups changed: %v → %v", before.Groups(), after.Groups())
	}
	if got := tc.committed("lagging"); fmt.Sprint(got) != "map[orders:map[0:3 1:5] payments:map[0:1]]" {
		t.Fatalf("commits changed: %v", got)
	}
}

func planString(plan []OffsetChange) string {
	var parts []string
	for _, c := range plan {
		s := fmt.Sprintf("%s/%d:%d→%d", c.Topic, c.Partition, c.Current, c.New)
		if c.Skip != "" {
			s += "(skip)"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, " ")
}

func TestPlanResetTargets(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	tc := eventsCluster(t, now) // 3 partitions × 20 records, spaced 1 min, 2 min, 30 s
	tc.commit("g", map[string]map[int32]int64{"events": {0: 10, 1: 10, 2: 10}})
	tc.commit("half", map[string]map[int32]int64{"events": {0: 10}})
	ctx := ctxT(t)
	spec := func(target ResetTarget, value string) ResetSpec {
		t.Helper()
		s, err := ParseReset(target, value, now)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	abs := now.Add(-15 * time.Minute).Format(time.RFC3339Nano)
	cases := []struct {
		name  string
		group string
		spec  ResetSpec
		want  string
	}{
		{"earliest", "g", spec(ResetEarliest, ""), "events/0:10→0 events/1:10→0 events/2:10→0"},
		{"latest", "g", spec(ResetLatest, ""), "events/0:10→20 events/1:10→20 events/2:10→20"},
		{"offset", "g", spec(ResetOffset, "15"), "events/0:10→15 events/1:10→15 events/2:10→15"},
		{"offset clamped", "g", spec(ResetOffset, "99"), "events/0:10→20 events/1:10→20 events/2:10→20"},
		{"shift back clamped", "g", spec(ResetShift, "-15"), "events/0:10→0 events/1:10→0 events/2:10→0"},
		{"shift forward", "g", spec(ResetShift, "+5"), "events/0:10→15 events/1:10→15 events/2:10→15"},
		{"shift forward clamped", "g", spec(ResetShift, "50"), "events/0:10→20 events/1:10→20 events/2:10→20"},
		// The same instant relative and absolute: 1-min spacing → 4, 2-min
		// → 12, 30 s → 0 (as in TestResolveStartPositions).
		{"timestamp relative", "g", spec(ResetTimestamp, "-15m"), "events/0:10→4 events/1:10→12 events/2:10→0"},
		{"timestamp absolute", "g", spec(ResetTimestamp, abs), "events/0:10→4 events/1:10→12 events/2:10→0"},
		{"timestamp future", "g", ResetSpec{Partition: AllPartitions, Target: ResetTimestamp, Time: now.Add(time.Hour)},
			"events/0:10→20 events/1:10→20 events/2:10→20"},
		// All topics: only the committed partitions.
		{"all topics, partial commits", "half", spec(ResetEarliest, ""), "events/0:10→0"},
		// One topic: every partition, committed or not.
		{"one topic", "half", ResetSpec{Topic: "events", Partition: AllPartitions, Target: ResetLatest},
			"events/0:10→20 events/1:-1→20 events/2:-1→20"},
		{"one partition", "g", ResetSpec{Topic: "events", Partition: 1, Target: ResetOffset, N: 7}, "events/1:10→7"},
		{"shift skips uncommitted", "half", ResetSpec{Topic: "events", Partition: AllPartitions, Target: ResetShift, N: -1},
			"events/0:10→9 events/1:-1→-1(skip) events/2:-1→-1(skip)"},
	}
	for _, c := range cases {
		plan, err := tc.c.PlanReset(ctx, c.group, c.spec)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := planString(plan); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
		for _, ch := range plan {
			if ch.Low != 0 || ch.High != 20 {
				t.Errorf("%s: watermarks %+v", c.name, ch)
			}
		}
	}

	plan, _ := tc.c.PlanReset(ctx, "g", spec(ResetShift, "-3"))
	if d, ok := plan[0].Delta(); !ok || d != -3 {
		t.Fatalf("delta = %d %v", d, ok)
	}
	plan, _ = tc.c.PlanReset(ctx, "half", ResetSpec{Topic: "events", Partition: AllPartitions, Target: ResetLatest})
	if _, ok := plan[1].Delta(); ok {
		t.Fatal("delta of an uncommitted partition")
	}

	errCases := []struct {
		name  string
		group string
		spec  ResetSpec
		want  string
	}{
		{"partition without topic", "g", ResetSpec{Partition: 2, Target: ResetEarliest}, "needs a topic"},
		{"unknown topic", "g", ResetSpec{Topic: "nope", Partition: AllPartitions, Target: ResetEarliest}, "topic not found"},
		{"unknown partition", "g", ResetSpec{Topic: "events", Partition: 9, Target: ResetEarliest}, "no partition 9"},
		{"shift nothing committed", "half", ResetSpec{Topic: "events", Partition: 2, Target: ResetShift, N: 1}, "nothing to reset"},
	}
	for _, c := range errCases {
		if _, err := tc.c.PlanReset(ctx, c.group, c.spec); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
	}
}

func TestApplyReset(t *testing.T) {
	tc := lagCluster(t)
	ctx := ctxT(t)
	plan, err := tc.c.PlanReset(ctx, "lagging", ResetSpec{Topic: "orders", Partition: AllPartitions, Target: ResetShift, N: -2})
	if err != nil {
		t.Fatal(err)
	}
	if got := planString(plan); got != "orders/0:3→1 orders/1:5→3 orders/2:-1→-1(skip)" {
		t.Fatalf("plan %s", got)
	}
	if err := tc.c.ApplyReset(ctx, "lagging", plan); err != nil {
		t.Fatal(err)
	}
	// The skipped partition stays uncommitted; other topics are untouched.
	if got := tc.committed("lagging"); fmt.Sprint(got) != "map[orders:map[0:1 1:3] payments:map[0:1]]" {
		t.Fatalf("committed %v", got)
	}
	d, err := tc.c.GroupDetail(ctx, "lagging")
	if err != nil || d.Lag != 9+2+3 {
		t.Fatalf("lag after reset: %+v %v", d, err)
	}

	if err := tc.c.ApplyReset(ctx, "lagging", []OffsetChange{{Topic: "orders", Partition: 2, Skip: "x"}}); err == nil {
		t.Fatal("empty plan applied")
	}
}

// SPEC §6.6: a group that is not Empty is refused, by the plan and by the
// apply; nothing is committed.
func TestResetRefusesNonEmptyGroup(t *testing.T) {
	tc := lagCluster(t)
	ctx := ctxT(t)
	tc.commit("live", map[string]map[int32]int64{"payments": {0: 2, 1: 2}})
	leave := tc.join("live", "payments")
	defer leave()

	_, err := tc.c.PlanReset(ctx, "live", ResetSpec{Partition: AllPartitions, Target: ResetEarliest})
	var ne *NotEmptyError
	if !errors.Is(err, ErrGroupNotEmpty) || !errors.As(err, &ne) || ne.State != StateStable || ne.Members != 1 ||
		!strings.Contains(err.Error(), "Kafka resets offsets only of an Empty group") {
		t.Fatalf("plan: %v", err)
	}
	plan := []OffsetChange{{Topic: "payments", Partition: 0, Current: 2, New: 0}}
	if err := tc.c.ApplyReset(ctx, "live", plan); !errors.Is(err, ErrGroupNotEmpty) {
		t.Fatalf("apply: %v", err)
	}
	if got := tc.committed("live"); fmt.Sprint(got) != "map[payments:map[0:2 1:2]]" {
		t.Fatalf("committed %v", got)
	}
	// A group that does not exist is refused too (committing would
	// create it).
	if err := tc.c.ApplyReset(ctx, "ghost", plan); !errors.Is(err, ErrGroupNotEmpty) || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("ghost: %v", err)
	}
	if gs, _ := tc.adm.ListGroups(ctx); slices.Contains(gs.Groups(), "ghost") {
		t.Fatal("ghost group created")
	}
}

// ApplyReset checks the state again right before committing: a consumer
// that joined after the dry run makes it refuse.
func TestApplyResetRechecksState(t *testing.T) {
	tc := lagCluster(t)
	ctx := ctxT(t)
	plan, err := tc.c.PlanReset(ctx, "lagging", ResetSpec{Partition: AllPartitions, Target: ResetLatest})
	if err != nil {
		t.Fatal(err)
	}
	leave := tc.join("lagging", "orders")
	defer leave()
	if err := tc.c.ApplyReset(ctx, "lagging", plan); !errors.Is(err, ErrGroupNotEmpty) {
		t.Fatalf("apply after a member joined: %v", err)
	}
	if got := tc.committed("lagging"); fmt.Sprint(got) != "map[orders:map[0:3 1:5] payments:map[0:1]]" {
		t.Fatalf("committed %v", got)
	}
}

// M5 review: a partition whose offsets cannot be read is never left out
// of a plan silently; partitions outside the scope do not matter.
func TestPlanResetRefusesUnreadablePartitions(t *testing.T) {
	boom := errors.New("NOT_LEADER_OR_FOLLOWER")
	parts := []GroupPartition{
		{Topic: "orders", Partition: 0, Committed: 3},
		{Topic: "orders", Partition: 1, Committed: NoOffset, Err: boom}, // commit not fetched
		{Topic: "payments", Partition: 0, Committed: 1},
	}
	all := ResetSpec{Partition: AllPartitions}
	if err := unreadable(parts, all, map[string][]int32{"orders": {0}, "payments": {0}}); err == nil ||
		!strings.Contains(err.Error(), "cannot read orders p1") || !errors.Is(err, boom) {
		t.Fatalf("all topics: %v", err)
	}
	orders := ResetSpec{Topic: "orders", Partition: AllPartitions}
	if err := unreadable(parts, orders, map[string][]int32{"orders": {0, 1}}); err == nil {
		t.Fatal("one topic with an unreadable partition accepted")
	}
	p0 := ResetSpec{Topic: "orders", Partition: 0}
	if err := unreadable(parts, p0, map[string][]int32{"orders": {0}}); err != nil {
		t.Fatalf("a readable partition: %v", err)
	}
	payments := ResetSpec{Topic: "payments", Partition: AllPartitions}
	if err := unreadable(parts, payments, map[string][]int32{"payments": {0}}); err != nil {
		t.Fatalf("another topic: %v", err)
	}
}

func TestApplyResetReadOnly(t *testing.T) {
	tc := lagCluster(t, func(o *Options) { o.ReadOnly = true })
	ctx := ctxT(t)
	plan, err := tc.c.PlanReset(ctx, "lagging", ResetSpec{Partition: AllPartitions, Target: ResetEarliest})
	if err != nil {
		t.Fatal(err)
	}
	if err := tc.c.ApplyReset(ctx, "lagging", plan); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("read-only apply: %v", err)
	}
	if got := tc.committed("lagging"); fmt.Sprint(got) != "map[orders:map[0:3 1:5] payments:map[0:1]]" {
		t.Fatalf("committed %v", got)
	}
}

func TestParseReset(t *testing.T) {
	now := time.Date(2026, 11, 30, 18, 0, 0, 0, time.UTC)
	ok := []struct {
		target ResetTarget
		value  string
		want   string
	}{
		{ResetEarliest, "ignored", "earliest"},
		{ResetLatest, "", "latest"},
		{ResetOffset, "1,000", "offset 1,000"},
		{ResetShift, "+50", "shift +50"},
		{ResetShift, "-100", "shift -100"},
		{ResetShift, "25", "shift +25"},
		{ResetTimestamp, "-15m", "timestamp -15m"},
	}
	for _, c := range ok {
		s, err := ParseReset(c.target, c.value, now)
		if err != nil || s.TargetString() != c.want || s.Partition != AllPartitions {
			t.Errorf("%v %q: %+v %v", c.target, c.value, s, err)
		}
	}
	if s, _ := ParseReset(ResetTimestamp, "-15m", now); !s.Time.Equal(now.Add(-15 * time.Minute)) {
		t.Errorf("-15m = %v", s.Time)
	}
	for _, c := range []struct {
		target ResetTarget
		value  string
	}{
		{ResetOffset, ""}, {ResetOffset, "-1"}, {ResetShift, "0"}, {ResetShift, "--5"}, {ResetShift, "+-5"},
		{ResetShift, "x"}, {ResetTimestamp, "yesterday"},
	} {
		if _, err := ParseReset(c.target, c.value, now); err == nil {
			t.Errorf("%v %q accepted", c.target, c.value)
		}
	}
	if got := (ResetSpec{Topic: "a", Partition: 3}).ScopeString(); got != "a p3" {
		t.Errorf("scope %q", got)
	}
}
