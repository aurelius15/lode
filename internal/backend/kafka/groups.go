package kafka

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
)

// GroupAdmin is the part of the SPEC §8 Kafka interface built in M5:
// consumer groups, their lag and offset resets. Reading groups never joins
// one; only ApplyReset commits offsets.
type GroupAdmin interface {
	// Groups lists the consumer groups with their state and total lag.
	Groups(ctx context.Context) ([]GroupSummary, error)
	// GroupDetail describes one group: members and per-partition lag.
	GroupDetail(ctx context.Context, id string) (*GroupDetail, error)
	// PlanReset computes an offset reset without committing anything (the
	// dry run). It fails for a group that is not Empty.
	PlanReset(ctx context.Context, group string, spec ResetSpec) ([]OffsetChange, error)
	// ApplyReset commits a plan. It refuses unless the group is Empty,
	// checked right before committing, and on read-only connections.
	ApplyReset(ctx context.Context, group string, plan []OffsetChange) error
}

// Group states as Kafka reports them (classic and KIP-848 groups).
const (
	StateEmpty  = "Empty"
	StateStable = "Stable"
	StateDead   = "Dead"
)

// NoOffset marks a partition without a committed offset.
const NoOffset int64 = -1

// Group kinds: the classic protocol or the KIP-848 consumer protocol.
const (
	KindClassic  = "classic"
	KindConsumer = "consumer"
)

// ErrGroupNotFound is returned for a group the cluster does not have.
var ErrGroupNotFound = errors.New("group not found")

// ErrGroupNotEmpty is the error class of NotEmptyError.
var ErrGroupNotEmpty = errors.New("group is not Empty")

// NotEmptyError refuses an offset reset of a group that has members (or is
// rebalancing, or does not exist): Kafka only accepts offset commits from
// outside a group while it is Empty.
type NotEmptyError struct {
	Group   string
	State   string
	Members int
}

func (e *NotEmptyError) Error() string {
	if e.State == StateDead {
		return fmt.Sprintf("group %s does not exist (Dead): there are no offsets to reset", e.Group)
	}
	return fmt.Sprintf("group %s is %s with %d member(s): Kafka resets offsets only of an Empty group — stop its consumers first",
		e.Group, e.State, e.Members)
}

// Is makes errors.Is(err, ErrGroupNotEmpty) work.
func (e *NotEmptyError) Is(target error) bool { return target == ErrGroupNotEmpty }

// GroupSummary is one row of the Groups tab.
type GroupSummary struct {
	ID string
	// State: Empty, Stable, PreparingRebalance, CompletingRebalance, Dead
	// (classic), or Assigning, Reconciling, … (KIP-848).
	State string
	// Kind is KindClassic or KindConsumer.
	Kind string
	// ProtocolType is "consumer" for consumers, "connect" for Kafka
	// Connect, "" for groups that only committed offsets.
	ProtocolType string
	Members      int
	// Topics are the topics the group committed offsets for, is assigned
	// or subscribes to, sorted.
	Topics []string
	// Lag is Σ(end − committed) over the partitions with a commit, or
	// Unknown when no partition's lag is known.
	Lag int64
	// Err is set when the group could not be described or its offsets
	// could not be fetched.
	Err error
	// NotDescribed is set for a group beyond Groups' lag limit: it was
	// listed, not described, so only ID, State (empty before Kafka 2.6),
	// Kind and ProtocolType are known; Members is Unknown, Lag Unknown
	// and Topics nil. GroupDetail describes it in full.
	NotDescribed bool
}

// GroupMember is a member of a group.
type GroupMember struct {
	ID         string
	InstanceID string // static membership (KIP-345); "" when none
	ClientID   string
	Host       string
	// Assigned maps topics to the partitions assigned to the member.
	Assigned map[string][]int32
}

// GroupPartition is the lag of one topic partition of a group.
type GroupPartition struct {
	Topic     string
	Partition int32
	// Committed is the group's committed offset, or NoOffset.
	Committed int64
	// End is the partition's high watermark, or Unknown.
	End int64
	// Lag is End − Committed (at least 0), or Unknown without a commit or
	// an end offset.
	Lag int64
	// Member, ClientID and Host say who is assigned the partition; empty
	// when nobody is.
	Member, ClientID, Host string
	// Err is set when the commit or the end offset could not be read.
	Err error
}

// GroupDetail is a group's side panel and details view.
type GroupDetail struct {
	GroupSummary
	// Protocol is the partition assignor (range, cooperative-sticky, …).
	Protocol   string
	MemberList []GroupMember
	Partitions []GroupPartition
}

// groupLagLimit caps the groups one Groups call describes and computes
// lag for. Describing a group, fetching its commits and the end offsets
// of its topics costs requests and memory per group; on a cluster with
// thousands of groups a refresh every few seconds would describe them all.
// A var so tests can lower it.
var groupLagLimit = 500

// Groups implements GroupAdmin. Share and streams groups are not listed.
// With more than groupLagLimit groups, that many are described and get
// their lag — groups with members or rebalancing first, then Empty, then
// Dead ones, by id within each — and the rest are returned from
// ListGroups alone, marked NotDescribed.
func (c *Client) Groups(ctx context.Context) ([]GroupSummary, error) {
	listed, err := c.listGroups(ctx, nil)
	if err != nil {
		return nil, err
	}
	ds, err := c.loadListed(ctx, lagSubset(listed, groupLagLimit))
	if err != nil {
		return nil, err
	}
	out := make([]GroupSummary, 0, len(listed))
	for _, id := range slices.Sorted(maps.Keys(listed)) {
		if d, ok := ds[id]; ok {
			out = append(out, d.GroupSummary)
			continue
		}
		l := listed[id]
		out = append(out, GroupSummary{
			ID: id, State: l.state, Kind: l.kind, ProtocolType: l.protocolType,
			Members: Unknown, Lag: Unknown, NotDescribed: true,
		})
	}
	return out, nil
}

// lagRank orders groups for the lag limit: groups with members (or
// rebalancing, or of unknown state) first — their lag moves between
// refreshes —, then Empty ones (stopped consumers, possibly lagging),
// then Dead ones.
func lagRank(state string) int {
	switch state {
	case StateEmpty:
		return 1
	case StateDead:
		return 2
	}
	return 0
}

// lagSubset returns the groups to describe: all of listed when they are
// at most limit, else the limit first by lagRank, then id.
func lagSubset(listed map[string]listedGroup, limit int) map[string]listedGroup {
	if len(listed) <= limit {
		return listed
	}
	ids := slices.SortedFunc(maps.Keys(listed), func(a, b string) int {
		if c := lagRank(listed[a].state) - lagRank(listed[b].state); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	out := make(map[string]listedGroup, limit)
	for _, id := range ids[:limit] {
		out[id] = listed[id]
	}
	return out
}

// GroupDetail implements GroupAdmin.
func (c *Client) GroupDetail(ctx context.Context, id string) (*GroupDetail, error) {
	ds, err := c.loadGroups(ctx, []string{id})
	if err != nil {
		return nil, err
	}
	d, ok := ds[id]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrGroupNotFound, id)
	}
	return d, nil
}

// groupInfo is what describing a group tells.
type groupInfo struct {
	state, kind, protocolType, protocol string
	members                             []GroupMember
	subscribed                          []string // topics members want
	err                                 error
}

// partial reports whether err leaves usable results: none, or shard
// errors from some brokers only.
func partial(err error) bool {
	var se *kadm.ShardErrors
	return err == nil || errors.As(err, &se) && !se.AllFailed
}

// listedGroup is what ListGroups tells about a group.
type listedGroup struct {
	// kind is KindClassic or KindConsumer.
	kind string
	// state is empty before Kafka 2.6 (ListGroups v4).
	state, protocolType string
}

// listGroups lists the groups to show (classic and consumer protocol);
// only ids when given.
func (c *Client) listGroups(ctx context.Context, ids []string) (map[string]listedGroup, error) {
	listed, err := c.adm.ListGroups(ctx)
	if !partial(err) {
		return nil, err
	}
	out := map[string]listedGroup{}
	for _, g := range listed {
		if ids != nil && !slices.Contains(ids, g.Group) {
			continue
		}
		l := listedGroup{state: g.State, protocolType: g.ProtocolType}
		switch g.GroupType {
		case "", KindClassic:
			l.kind = KindClassic
		case KindConsumer:
			l.kind = KindConsumer
		default:
			continue
		}
		out[g.Group] = l
	}
	return out, nil
}

// describe describes groups with the API of their kind.
func (c *Client) describe(ctx context.Context, listed map[string]listedGroup) map[string]*groupInfo {
	var classic, consumer []string
	out := make(map[string]*groupInfo, len(listed))
	for id, l := range listed {
		k := l.kind
		out[id] = &groupInfo{kind: k, state: "Unknown"}
		if k == KindConsumer {
			consumer = append(consumer, id)
		} else {
			classic = append(classic, id)
		}
	}
	if len(classic) > 0 {
		ds, err := c.adm.DescribeGroups(ctx, classic...)
		for _, id := range classic {
			gi := out[id]
			d, ok := ds[id]
			switch {
			case !ok:
				gi.err = cmpErr(err, "not described")
				continue
			case d.Err != nil:
				gi.err = d.Err
			}
			gi.state, gi.protocolType, gi.protocol = d.State, d.ProtocolType, d.Protocol
			for _, m := range d.Members {
				gm := GroupMember{ID: m.MemberID, ClientID: m.ClientID, Host: m.ClientHost, Assigned: map[string][]int32{}}
				if m.InstanceID != nil {
					gm.InstanceID = *m.InstanceID
				}
				if a, ok := m.Assigned.AsConsumer(); ok {
					for _, t := range a.Topics {
						gm.Assigned[t.Topic] = append(gm.Assigned[t.Topic], t.Partitions...)
					}
				}
				if j, ok := m.Join.AsConsumer(); ok {
					gi.subscribed = append(gi.subscribed, j.Topics...)
				}
				gi.members = append(gi.members, gm)
			}
		}
	}
	if len(consumer) > 0 {
		ds, err := c.adm.DescribeConsumerGroups(ctx, consumer...)
		for _, id := range consumer {
			gi := out[id]
			d, ok := ds[id]
			switch {
			case !ok:
				gi.err = cmpErr(err, "not described")
				continue
			case d.Err != nil:
				gi.err = d.Err
			}
			gi.state, gi.protocolType, gi.protocol = d.State, KindConsumer, d.AssignorName
			for _, m := range d.Members {
				gm := GroupMember{ID: m.MemberID, ClientID: m.ClientID, Host: m.ClientHost, Assigned: map[string][]int32{}}
				if m.InstanceID != nil {
					gm.InstanceID = *m.InstanceID
				}
				m.Assignment.EachPartitions(func(t string, ps []int32) {
					gm.Assigned[t] = append(gm.Assigned[t], ps...)
				})
				gi.subscribed = append(gi.subscribed, m.SubscribedTopics...)
				gi.members = append(gi.members, gm)
			}
		}
	}
	for _, gi := range out {
		for _, m := range gi.members {
			for _, ps := range m.Assigned {
				slices.Sort(ps)
			}
		}
	}
	return out
}

func cmpErr(err error, fallback string) error {
	if err != nil {
		return err
	}
	return errors.New(fallback)
}

// loadGroups lists and loads groups (all when ids is nil; see loadListed).
func (c *Client) loadGroups(ctx context.Context, ids []string) (map[string]*GroupDetail, error) {
	listed, err := c.listGroups(ctx, ids)
	if err != nil {
		return nil, err
	}
	return c.loadListed(ctx, listed)
}

// loadListed describes listed groups, fetches their committed offsets and
// the end offsets of their topics, and computes the lag per partition.
func (c *Client) loadListed(ctx context.Context, listed map[string]listedGroup) (map[string]*GroupDetail, error) {
	if len(listed) == 0 {
		return map[string]*GroupDetail{}, nil
	}
	infos := c.describe(ctx, listed)
	names := slices.Sorted(maps.Keys(listed))
	fetched := c.adm.FetchManyOffsets(ctx, names...)
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// End offsets of every topic any group committed to, is assigned or
	// wants.
	topics := map[string]bool{}
	for id, gi := range infos {
		for t := range fetched[id].Fetched {
			topics[t] = true
		}
		for _, m := range gi.members {
			for t := range m.Assigned {
				topics[t] = true
			}
		}
		for _, t := range gi.subscribed {
			topics[t] = true
		}
	}
	var ends kadm.ListedOffsets
	var endsErr error
	if len(topics) > 0 {
		ends, endsErr = c.adm.ListEndOffsets(ctx, slices.Sorted(maps.Keys(topics))...)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if partial(endsErr) {
			endsErr = nil
		}
	}

	out := make(map[string]*GroupDetail, len(infos))
	for id, gi := range infos {
		f := fetched[id]
		d := &GroupDetail{
			GroupSummary: GroupSummary{
				ID: id, State: gi.state, Kind: gi.kind, ProtocolType: gi.protocolType,
				Members: len(gi.members), Lag: Unknown, Err: gi.err,
			},
			Protocol:   gi.protocol,
			MemberList: gi.members,
		}
		if d.Err == nil {
			d.Err = f.Err
		}
		d.Partitions = groupPartitions(gi, f.Fetched, ends, endsErr)
		seen := map[string]bool{}
		for _, p := range d.Partitions {
			if !seen[p.Topic] {
				seen[p.Topic] = true
				d.Topics = append(d.Topics, p.Topic)
			}
			if p.Lag >= 0 {
				d.Lag = max(d.Lag, 0) + p.Lag
			}
		}
		out[id] = d
	}
	return out, nil
}

// groupPartitions lists every partition of the topics a group committed
// to, is assigned or wants, with its commit, end offset, lag and assigned
// member, sorted by topic and partition.
func groupPartitions(gi *groupInfo, commits kadm.OffsetResponses, ends kadm.ListedOffsets, endsErr error) []GroupPartition {
	type tp struct {
		t string
		p int32
	}
	set := map[tp]bool{}
	topics := map[string]bool{}
	for t, ps := range commits {
		topics[t] = true
		for p := range ps {
			set[tp{t, p}] = true
		}
	}
	owner := map[tp]GroupMember{}
	for _, m := range gi.members {
		for t, ps := range m.Assigned {
			topics[t] = true
			for _, p := range ps {
				set[tp{t, p}] = true
				owner[tp{t, p}] = m
			}
		}
	}
	for _, t := range gi.subscribed {
		topics[t] = true
	}
	for t := range topics {
		for p := range ends[t] {
			if p >= 0 { // -1 marks a topic that does not exist
				set[tp{t, p}] = true
			}
		}
	}

	out := make([]GroupPartition, 0, len(set))
	for k := range set {
		gp := GroupPartition{Topic: k.t, Partition: k.p, Committed: NoOffset, End: Unknown, Lag: Unknown}
		if o, ok := commits.Lookup(k.t, k.p); ok {
			if o.Err != nil {
				gp.Err = o.Err
			} else if o.At >= 0 {
				gp.Committed = o.At
			}
		}
		switch e, ok := ends.Lookup(k.t, k.p); {
		case ok && e.Err == nil:
			gp.End = e.Offset
		case ok && gp.Err == nil:
			gp.Err = e.Err
		case gp.Err == nil && endsErr != nil:
			gp.Err = endsErr
		case gp.Err == nil:
			if m, ok := ends[k.t][-1]; ok && m.Err != nil {
				gp.Err = m.Err
			} else {
				gp.Err = fmt.Errorf("%w: %s", ErrTopicNotFound, k.t)
			}
		}
		if gp.Committed >= 0 && gp.End >= 0 {
			gp.Lag = max(gp.End-gp.Committed, 0)
		}
		if m, ok := owner[k]; ok {
			gp.Member, gp.ClientID, gp.Host = m.ID, m.ClientID, m.Host
		}
		out = append(out, gp)
	}
	slices.SortFunc(out, func(a, b GroupPartition) int {
		if c := strings.Compare(a.Topic, b.Topic); c != 0 {
			return c
		}
		return int(a.Partition - b.Partition)
	})
	return out
}

// groupState describes one group right now (for ApplyReset's re-check).
func (c *Client) groupState(ctx context.Context, id string) (state string, members int, err error) {
	listed, err := c.listGroups(ctx, []string{id})
	if err != nil {
		return "", 0, err
	}
	if _, ok := listed[id]; !ok {
		return StateDead, 0, nil
	}
	gi := c.describe(ctx, listed)[id]
	if gi.err != nil {
		if errors.Is(gi.err, kerr.GroupIDNotFound) {
			return StateDead, 0, nil
		}
		return "", 0, gi.err
	}
	return gi.state, len(gi.members), nil
}
