package kafka

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
)

// ResetTarget is where an offset reset moves a group (SPEC §6.6).
type ResetTarget int

// Reset targets.
const (
	// ResetEarliest moves to the log start of each partition.
	ResetEarliest ResetTarget = iota
	// ResetLatest moves to the end of each partition (skip everything).
	ResetLatest
	// ResetTimestamp moves to the first record at or after a time.
	ResetTimestamp
	// ResetOffset moves to an exact offset.
	ResetOffset
	// ResetShift moves the committed offset by ±N.
	ResetShift
)

// ResetTargets lists the targets in wizard order.
var ResetTargets = []ResetTarget{ResetEarliest, ResetLatest, ResetTimestamp, ResetOffset, ResetShift}

// String returns the target's name as the wizard shows it.
func (t ResetTarget) String() string {
	switch t {
	case ResetLatest:
		return "latest"
	case ResetTimestamp:
		return "timestamp"
	case ResetOffset:
		return "offset"
	case ResetShift:
		return "shift ±N"
	default:
		return "earliest"
	}
}

// ResetSpec says which partitions of a group move where.
type ResetSpec struct {
	// Topic is one topic, or "" for every topic the group has committed
	// offsets for (only those partitions, like kafka-consumer-groups
	// --all-topics).
	Topic string
	// Partition is one partition of Topic, or AllPartitions.
	Partition int32
	Target    ResetTarget
	// N is the offset of ResetOffset or the shift of ResetShift (negative
	// moves back).
	N int64
	// Time is the instant of ResetTimestamp.
	Time time.Time
	// Label is how the user wrote the value ("-15m"), for display.
	Label string
}

// TargetString describes the target: "earliest", "latest", "offset 1000",
// "shift -100", "timestamp -15m".
func (s ResetSpec) TargetString() string {
	switch s.Target {
	case ResetLatest:
		return "latest"
	case ResetTimestamp:
		if s.Label != "" {
			return "timestamp " + s.Label
		}
		return "timestamp " + s.Time.Local().Format("2006-01-02 15:04:05")
	case ResetOffset:
		return "offset " + thousands(s.N)
	case ResetShift:
		if s.N >= 0 {
			return "shift +" + thousands(s.N)
		}
		return "shift -" + thousands(-s.N)
	default:
		return "earliest"
	}
}

// ScopeString describes the scope: "all topics", "lode.orders",
// "lode.orders p3".
func (s ResetSpec) ScopeString() string {
	switch {
	case s.Topic == "":
		return "all topics"
	case s.Partition == AllPartitions:
		return s.Topic
	default:
		return fmt.Sprintf("%s p%d", s.Topic, s.Partition)
	}
}

// ParseReset builds the target part of a spec from the value the user
// typed: an offset, a shift (+50, -100) or a time (see ParseTime);
// earliest and latest take no value.
func ParseReset(t ResetTarget, value string, now time.Time) (ResetSpec, error) {
	value = strings.TrimSpace(value)
	s := ResetSpec{Partition: AllPartitions, Target: t}
	switch t {
	case ResetEarliest, ResetLatest:
		return s, nil
	case ResetOffset:
		n, err := parseCount(value)
		if err != nil {
			return s, fmt.Errorf("offset: %w", err)
		}
		s.N = n
	case ResetShift:
		neg := strings.HasPrefix(value, "-")
		n, err := parseCount(strings.TrimLeft(value, "+-"))
		if err != nil || strings.Count(value, "-")+strings.Count(value, "+") > 1 {
			return s, errors.New("shift: enter a whole number such as -100 or +50")
		}
		if n == 0 {
			return s, errors.New("shift: must not be 0")
		}
		if neg {
			n = -n
		}
		s.N = n
	case ResetTimestamp:
		at, err := ParseTime(value, now)
		if err != nil {
			return s, err
		}
		s.Time, s.Label = at, value
	default:
		return s, fmt.Errorf("unknown reset target %d", t)
	}
	return s, nil
}

// OffsetChange is one line of a reset plan (the dry run).
type OffsetChange struct {
	Topic     string
	Partition int32
	// Current is the committed offset, or NoOffset.
	Current int64
	// New is the offset to commit.
	New int64
	// Low and High are the partition's watermarks when planned.
	Low, High int64
	// Skip, when set, says why the partition is left alone (a shift
	// without a committed offset); ApplyReset does not commit it.
	Skip string
}

// Delta is New − Current; ok is false without a current commit or when
// the partition is skipped.
func (c OffsetChange) Delta() (delta int64, ok bool) {
	if c.Skip != "" || c.Current < 0 {
		return 0, false
	}
	return c.New - c.Current, true
}

// PlanReset implements GroupAdmin: it reads the group's commits and the
// partitions' watermarks and computes the new offsets, clamped to each
// partition's [low, high]. It commits nothing.
func (c *Client) PlanReset(ctx context.Context, group string, spec ResetSpec) ([]OffsetChange, error) {
	d, err := c.GroupDetail(ctx, group)
	switch {
	case errors.Is(err, ErrGroupNotFound):
		return nil, &NotEmptyError{Group: group, State: StateDead}
	case err != nil:
		return nil, err
	case d.Err != nil:
		// Not described (its state is unknown) or offsets not fetched.
		return nil, d.Err
	case d.State != StateEmpty:
		return nil, &NotEmptyError{Group: group, State: d.State, Members: d.Members}
	}
	current := map[string]map[int32]int64{}
	for _, p := range d.Partitions {
		if p.Committed >= 0 {
			if current[p.Topic] == nil {
				current[p.Topic] = map[int32]int64{}
			}
			current[p.Topic][p.Partition] = p.Committed
		}
	}

	// The partitions in scope.
	scope := map[string][]int32{}
	switch {
	case spec.Topic == "" && spec.Partition != AllPartitions:
		return nil, errors.New("a single partition needs a topic")
	case spec.Topic == "":
		for t, ps := range current {
			scope[t] = slices.Sorted(maps.Keys(ps))
		}
		if len(scope) == 0 {
			return nil, fmt.Errorf("group %s has no committed offsets: choose a topic to reset", group)
		}
	default:
		ends, err := c.adm.ListEndOffsets(ctx, spec.Topic)
		if err != nil {
			return nil, fmt.Errorf("list end offsets: %w", err)
		}
		var parts []int32
		for p, o := range ends[spec.Topic] {
			switch {
			case p < 0: // the topic does not exist
			case o.Err != nil:
				// Never leave a partition out of "all partitions".
				return nil, fmt.Errorf("cannot read %s p%d: %w", spec.Topic, p, o.Err)
			default:
				parts = append(parts, p)
			}
		}
		if len(parts) == 0 {
			return nil, fmt.Errorf("%w: %s", ErrTopicNotFound, spec.Topic)
		}
		slices.Sort(parts)
		if spec.Partition != AllPartitions {
			if !slices.Contains(parts, spec.Partition) {
				return nil, fmt.Errorf("topic %s has no partition %d (0–%d)", spec.Topic, spec.Partition, len(parts)-1)
			}
			parts = []int32{spec.Partition}
		}
		scope[spec.Topic] = parts
	}
	if err := unreadable(d.Partitions, spec, scope); err != nil {
		return nil, err
	}

	topics := slices.Sorted(maps.Keys(scope))
	lows, err := c.adm.ListStartOffsets(ctx, topics...)
	if !partial(err) {
		return nil, fmt.Errorf("list start offsets: %w", err)
	}
	highs, err := c.adm.ListEndOffsets(ctx, topics...)
	if !partial(err) {
		return nil, fmt.Errorf("list end offsets: %w", err)
	}
	var at kadm.ListedOffsets
	if spec.Target == ResetTimestamp {
		if at, err = c.adm.ListOffsetsAfterMilli(ctx, spec.Time.UnixMilli(), topics...); !partial(err) {
			return nil, fmt.Errorf("list offsets by time: %w", err)
		}
	}

	var plan []OffsetChange
	for _, t := range topics {
		for _, p := range scope[t] {
			lo, err := listed(lows, t, p)
			if err != nil {
				return nil, fmt.Errorf("%s %w", t, err)
			}
			hi, err := listed(highs, t, p)
			if err != nil {
				return nil, fmt.Errorf("%s %w", t, err)
			}
			ch := OffsetChange{Topic: t, Partition: p, Current: NoOffset, Low: lo, High: hi}
			if cur, ok := current[t][p]; ok {
				ch.Current = cur
			}
			switch spec.Target {
			case ResetEarliest:
				ch.New = lo
			case ResetLatest:
				ch.New = hi
			case ResetOffset:
				ch.New = spec.N
			case ResetTimestamp:
				if ch.New, err = listed(at, t, p); err != nil {
					return nil, fmt.Errorf("%s %w", t, err)
				}
			case ResetShift:
				if ch.Current < 0 {
					ch.New, ch.Skip = NoOffset, "no committed offset to shift"
					plan = append(plan, ch)
					continue
				}
				ch.New = ch.Current + spec.N
			}
			ch.New = min(max(ch.New, lo), hi)
			plan = append(plan, ch)
		}
	}
	if !slices.ContainsFunc(plan, func(c OffsetChange) bool { return c.Skip == "" }) {
		return nil, errors.New("nothing to reset: no partition in scope has a committed offset to shift")
	}
	return plan, nil
}

// unreadable refuses a plan when a partition in scope has an error: its
// commit or end offset could not be read, so it would be planned from a
// wrong current offset or silently left out of "all topics".
func unreadable(parts []GroupPartition, spec ResetSpec, scope map[string][]int32) error {
	for _, p := range parts {
		inScope := spec.Topic == "" || p.Topic == spec.Topic && slices.Contains(scope[p.Topic], p.Partition)
		if p.Err != nil && inScope {
			return fmt.Errorf("cannot read %s p%d: %w", p.Topic, p.Partition, p.Err)
		}
	}
	return nil
}

// ApplyReset implements GroupAdmin. It refuses on read-only connections
// and unless the group is Empty right before committing (a consumer that
// joined since the dry run makes it refuse; Kafka itself also rejects
// commits from outside a group that has members). Skipped changes are not
// committed.
func (c *Client) ApplyReset(ctx context.Context, group string, plan []OffsetChange) error {
	if c.readOnly {
		return ErrReadOnly
	}
	var offs kadm.Offsets
	n := 0
	for _, ch := range plan {
		if ch.Skip != "" {
			continue
		}
		if ch.New < 0 {
			return fmt.Errorf("%s p%d: invalid offset %d", ch.Topic, ch.Partition, ch.New)
		}
		offs.AddOffset(ch.Topic, ch.Partition, ch.New, -1)
		n++
	}
	if n == 0 {
		return errors.New("nothing to reset")
	}
	state, members, err := c.groupState(ctx, group)
	if err != nil {
		return fmt.Errorf("check group state: %w", err)
	}
	if state != StateEmpty {
		return &NotEmptyError{Group: group, State: state, Members: members}
	}
	resp, err := c.adm.CommitOffsets(ctx, group, offs)
	if err != nil {
		return err
	}
	var errs []error
	resp.Each(func(o kadm.OffsetResponse) {
		if o.Err != nil {
			errs = append(errs, fmt.Errorf("%s p%d: %w", o.Topic, o.Partition, o.Err))
		}
	})
	slices.SortFunc(errs, func(a, b error) int { return strings.Compare(a.Error(), b.Error()) })
	return errors.Join(errs...)
}

// thousands formats a non-negative n with separators: 1,000.
func thousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
