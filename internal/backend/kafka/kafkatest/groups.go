package kafkatest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/aurelius15/lode/internal/backend/kafka"
)

// fakePart is one topic partition of a fake group. Group offsets are
// synthetic (independent of the sample records) so lag looks realistic.
type fakePart struct {
	topic     string
	partition int32
	committed int64 // kafka.NoOffset without a commit
	low, end  int64
	member    int // index into members, -1 unassigned
}

type fakeGroup struct {
	id, state, protocol string
	members             []kafka.GroupMember
	parts               []fakePart
}

// sampleGroups are the fake's consumer groups:
//
//   - billing-consumer: Stable, 3 members, payments.events, lag 367,500;
//   - orders-indexer: Stable, 2 members, orders.events and users.cdc,
//     lag 1,204;
//   - old-reporting: Empty, orders.events with commits on p0 and p1 only
//     (p2 shows –), lag 5,222,101;
//   - nightly-export: Empty, users.audit, caught up (lag 0).
func sampleGroups() []*fakeGroup {
	member := func(i int, client, host string, assigned map[string][]int32) kafka.GroupMember {
		return kafka.GroupMember{ID: fmt.Sprintf("%s-%08x", client, 0x9f2c0000+i), ClientID: client, Host: host, Assigned: assigned}
	}
	billing := &fakeGroup{id: "billing-consumer", state: kafka.StateStable, protocol: "range", members: []kafka.GroupMember{
		member(1, "billing-1", "/10.0.4.17", map[string][]int32{"payments.events": {0, 1}}),
		member(2, "billing-2", "/10.0.4.18", map[string][]int32{"payments.events": {2, 3}}),
		member(3, "billing-3", "/10.0.4.19", map[string][]int32{"payments.events": {4, 5}}),
	}}
	for p := range int32(6) {
		billing.parts = append(billing.parts, fakePart{topic: "payments.events", partition: p,
			committed: 1_020_000 + int64(p)*1_000, low: 0, end: 1_080_000 + int64(p)*1_500, member: int(p / 2)})
	}
	indexer := &fakeGroup{id: "orders-indexer", state: kafka.StateStable, protocol: "cooperative-sticky", members: []kafka.GroupMember{
		member(4, "indexer-a", "/10.0.5.2", map[string][]int32{"orders.events": {0, 1, 2}}),
		member(5, "indexer-b", "/10.0.5.3", map[string][]int32{"users.cdc": {0, 1, 2}}),
	}}
	for p, lag := range []int64{400, 401, 403} {
		indexer.parts = append(indexer.parts, fakePart{topic: "orders.events", partition: int32(p),
			committed: 4_123_000 - lag, low: 0, end: 4_123_000, member: 0})
	}
	for p := range int32(3) {
		indexer.parts = append(indexer.parts, fakePart{topic: "users.cdc", partition: p,
			committed: 90_210, low: 1_000, end: 90_210, member: 1})
	}
	reporting := &fakeGroup{id: "old-reporting", state: kafka.StateEmpty, parts: []fakePart{
		{topic: "orders.events", partition: 0, committed: 1_000_000, low: 0, end: 4_123_988, member: -1},
		{topic: "orders.events", partition: 1, committed: 2_000_000, low: 0, end: 4_098_113, member: -1},
		{topic: "orders.events", partition: 2, committed: kafka.NoOffset, low: 0, end: 4_130_022, member: -1},
	}}
	export := &fakeGroup{id: "nightly-export", state: kafka.StateEmpty, parts: []fakePart{
		{topic: "users.audit", partition: 0, committed: 42, low: 0, end: 42, member: -1},
	}}
	return []*fakeGroup{billing, indexer, reporting, export}
}

func (g *fakeGroup) detail() *kafka.GroupDetail {
	d := &kafka.GroupDetail{
		GroupSummary: kafka.GroupSummary{ID: g.id, State: g.state, Kind: kafka.KindClassic, ProtocolType: "consumer",
			Members: len(g.members), Lag: kafka.Unknown},
		Protocol: g.protocol,
	}
	for _, m := range g.members {
		d.MemberList = append(d.MemberList, m)
	}
	for _, p := range g.parts {
		gp := kafka.GroupPartition{Topic: p.topic, Partition: p.partition, Committed: p.committed, End: p.end, Lag: kafka.Unknown}
		if p.committed >= 0 {
			gp.Lag = max(p.end-p.committed, 0)
			d.Lag = max(d.Lag, 0) + gp.Lag
		}
		if p.member >= 0 && p.member < len(g.members) {
			m := g.members[p.member]
			gp.Member, gp.ClientID, gp.Host = m.ID, m.ClientID, m.Host
		}
		if !slices.Contains(d.Topics, p.topic) {
			d.Topics = append(d.Topics, p.topic)
		}
		d.Partitions = append(d.Partitions, gp)
	}
	slices.Sort(d.Topics)
	slices.SortFunc(d.Partitions, func(a, b kafka.GroupPartition) int {
		return cmp.Or(cmp.Compare(a.Topic, b.Topic), cmp.Compare(a.Partition, b.Partition))
	})
	return d
}

func (f *Fake) group(id string) *fakeGroup {
	for _, g := range f.groups {
		if g.id == id {
			return g
		}
	}
	return nil
}

// SetGroupState changes a group's state and member count (members are
// dropped or made up), e.g. to make a group non-Empty after a dry run.
func (f *Fake) SetGroupState(id, state string, members int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	g := f.group(id)
	if g == nil {
		return
	}
	g.state = state
	for len(g.members) > members {
		g.members = g.members[:len(g.members)-1]
	}
	for i := len(g.members); i < members; i++ {
		g.members = append(g.members, kafka.GroupMember{ID: fmt.Sprintf("late-%d", i), ClientID: "late", Host: "/10.0.9.9"})
	}
}

// SetGroupOffsets sets a group partition's committed and end offsets
// (lag trends).
func (f *Fake) SetGroupOffsets(id, topic string, partition int32, committed, end int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if g := f.group(id); g != nil {
		for i := range g.parts {
			if p := &g.parts[i]; p.topic == topic && p.partition == partition {
				p.committed, p.end = committed, end
			}
		}
	}
}

// Committed returns a group's committed offsets ("topic/p" → offset).
func (f *Fake) Committed(id string) map[string]int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]int64{}
	if g := f.group(id); g != nil {
		for _, p := range g.parts {
			out[fmt.Sprintf("%s/%d", p.topic, p.partition)] = p.committed
		}
	}
	return out
}

// Groups implements kafka.GroupAdmin.
func (f *Fake) Groups(ctx context.Context) ([]kafka.GroupSummary, error) {
	if err := f.begin(ctx, "Groups"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]kafka.GroupSummary, 0, len(f.groups))
	for _, g := range f.groups {
		out = append(out, g.detail().GroupSummary)
	}
	slices.SortFunc(out, func(a, b kafka.GroupSummary) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

// GroupDetail implements kafka.GroupAdmin.
func (f *Fake) GroupDetail(ctx context.Context, id string) (*kafka.GroupDetail, error) {
	if err := f.begin(ctx, "GroupDetail"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	g := f.group(id)
	if g == nil {
		return nil, fmt.Errorf("%w: %s", kafka.ErrGroupNotFound, id)
	}
	return g.detail(), nil
}

// PlanReset implements kafka.GroupAdmin with the real backend's rules;
// a timestamp maps linearly onto the two hours before Base.
func (f *Fake) PlanReset(ctx context.Context, group string, spec kafka.ResetSpec) ([]kafka.OffsetChange, error) {
	if err := f.begin(ctx, "PlanReset"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	g := f.group(group)
	switch {
	case g == nil:
		return nil, &kafka.NotEmptyError{Group: group, State: kafka.StateDead}
	case g.state != kafka.StateEmpty:
		return nil, &kafka.NotEmptyError{Group: group, State: g.state, Members: len(g.members)}
	case spec.Topic == "" && spec.Partition != kafka.AllPartitions:
		return nil, errors.New("a single partition needs a topic")
	}
	var plan []kafka.OffsetChange
	for _, p := range g.parts {
		switch {
		case spec.Topic == "" && p.committed < 0:
			continue
		case spec.Topic != "" && p.topic != spec.Topic:
			continue
		case spec.Partition != kafka.AllPartitions && p.partition != spec.Partition:
			continue
		}
		ch := kafka.OffsetChange{Topic: p.topic, Partition: p.partition, Current: p.committed, Low: p.low, High: p.end}
		switch spec.Target {
		case kafka.ResetEarliest:
			ch.New = p.low
		case kafka.ResetLatest:
			ch.New = p.end
		case kafka.ResetOffset:
			ch.New = spec.N
		case kafka.ResetTimestamp:
			span := 2 * time.Hour
			frac := float64(spec.Time.Sub(Base.Add(-span))) / float64(span)
			ch.New = p.low + int64(frac*float64(p.end-p.low))
		case kafka.ResetShift:
			if p.committed < 0 {
				ch.New, ch.Skip = kafka.NoOffset, "no committed offset to shift"
				plan = append(plan, ch)
				continue
			}
			ch.New = p.committed + spec.N
		}
		ch.New = min(max(ch.New, p.low), p.end)
		plan = append(plan, ch)
	}
	if len(plan) == 0 {
		if spec.Topic != "" {
			return nil, fmt.Errorf("%w: %s", kafka.ErrTopicNotFound, spec.Topic)
		}
		return nil, fmt.Errorf("group %s has no committed offsets: choose a topic to reset", group)
	}
	if !slices.ContainsFunc(plan, func(c kafka.OffsetChange) bool { return c.Skip == "" }) {
		return nil, errors.New("nothing to reset: no partition in scope has a committed offset to shift")
	}
	return plan, nil
}

// ApplyReset implements kafka.GroupAdmin: it refuses unless the group is
// Empty and commits the plan's offsets.
func (f *Fake) ApplyReset(ctx context.Context, group string, plan []kafka.OffsetChange) error {
	if err := f.begin(ctx, "ApplyReset"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	g := f.group(group)
	switch {
	case g == nil:
		return &kafka.NotEmptyError{Group: group, State: kafka.StateDead}
	case g.state != kafka.StateEmpty:
		return &kafka.NotEmptyError{Group: group, State: g.state, Members: len(g.members)}
	}
	for _, ch := range plan {
		if ch.Skip != "" {
			continue
		}
		for i := range g.parts {
			if p := &g.parts[i]; p.topic == ch.Topic && p.partition == ch.Partition {
				p.committed = ch.New
			}
		}
	}
	return nil
}
