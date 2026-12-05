//go:build integration

package kafka

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
)

// itGroup commits offsets for a new group, lode-it-<purpose>-<nanos> (no
// members: Empty), and deletes it when the test ends.
func itGroup(t *testing.T, adm *kadm.Client, purpose string, offs map[string]map[int32]int64) string {
	t.Helper()
	id := fmt.Sprintf("%s%s-%d", itGroupPrefix, purpose, time.Now().UnixNano())
	var os kadm.Offsets
	for tp, ps := range offs {
		for p, o := range ps {
			os.AddOffset(tp, p, o, -1)
		}
	}
	if err := adm.CommitAllOffsets(ctxT(t), id, os); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { deleteGroup(t, adm, id) })
	return id
}

// deleteGroup deletes a group, retrying while its last member leaves.
func deleteGroup(t *testing.T, adm *kadm.Client, id string) {
	deadline := time.Now().Add(15 * time.Second)
	for {
		resp, err := adm.DeleteGroup(context.Background(), id)
		if err == nil {
			err = resp.Err
		}
		if err == nil || time.Now().After(deadline) {
			if err != nil {
				t.Logf("delete group %s: %v", id, err)
			}
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func itCommitted(t *testing.T, adm *kadm.Client, group string) map[string]map[int32]int64 {
	t.Helper()
	got, err := adm.FetchOffsets(ctxT(t), group)
	if err != nil {
		t.Fatal(err)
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

// The seeded groups are listed with their lag; partitions of a topic
// without commits would show Unknown.
func TestIntegrationSeededGroups(t *testing.T) {
	c, adm, _ := itClient(t)
	ctx := ctxT(t)
	groups, err := c.Groups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]GroupSummary{}
	for _, g := range groups {
		byID[g.ID] = g
	}
	lag, ok := byID["lode-seed-lagging"]
	if !ok || lag.State != StateEmpty || lag.Members != 0 || lag.Lag <= 0 || !slices.Equal(lag.Topics, []string{"lode.orders"}) {
		t.Fatalf("lode-seed-lagging = %+v (seeded?)", lag)
	}
	reset, ok := byID["lode-seed-reset"]
	if !ok || reset.State != StateEmpty || !slices.Equal(reset.Topics, []string{"lode.logs", "lode.orders"}) {
		t.Fatalf("lode-seed-reset = %+v (seeded?)", reset)
	}

	d, err := c.GroupDetail(ctx, "lode-seed-lagging")
	if err != nil {
		t.Fatal(err)
	}
	ends, err := adm.ListEndOffsets(ctx, "lode.orders")
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, p := range d.Partitions {
		end, _ := ends.Lookup("lode.orders", p.Partition)
		if p.Topic != "lode.orders" || p.Committed < 0 || p.End != end.Offset || p.Lag != p.End-p.Committed || p.Err != nil {
			t.Fatalf("partition %+v (end %d)", p, end.Offset)
		}
		total += p.Lag
	}
	if len(d.Partitions) != 6 || d.Lag != total {
		t.Fatalf("detail: %d partitions, lag %d (want %d)", len(d.Partitions), d.Lag, total)
	}
}

// M5 done-when: an Empty group's offsets are reset after a dry run, and
// the committed offsets are what the dry run said.
func TestIntegrationResetEmptyGroup(t *testing.T) {
	c, adm, _ := itClient(t)
	ctx := ctxT(t)
	id := itGroup(t, adm, "reset", map[string]map[int32]int64{"lode.orders": {0: 10, 1: 10, 2: 10, 3: 10, 4: 10, 5: 10}})

	plan, err := c.PlanReset(ctx, id, ResetSpec{Topic: "lode.orders", Partition: AllPartitions, Target: ResetShift, N: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan) != 6 {
		t.Fatalf("plan %+v", plan)
	}
	for _, ch := range plan {
		if ch.Current != 10 || ch.New != 15 || ch.Skip != "" {
			t.Fatalf("change %+v", ch)
		}
	}
	// The dry run committed nothing.
	if got := itCommitted(t, adm, id); got["lode.orders"][0] != 10 {
		t.Fatalf("dry run committed: %v", got)
	}
	if err := c.ApplyReset(ctx, id, plan); err != nil {
		t.Fatal(err)
	}
	for p, o := range itCommitted(t, adm, id)["lode.orders"] {
		if o != 15 {
			t.Fatalf("partition %d committed at %d, want 15", p, o)
		}
	}

	// Earliest on one partition, then a relative timestamp past the end.
	plan, err = c.PlanReset(ctx, id, ResetSpec{Topic: "lode.orders", Partition: 3, Target: ResetEarliest})
	if err != nil || len(plan) != 1 || plan[0].New != plan[0].Low {
		t.Fatalf("earliest p3: %+v %v", plan, err)
	}
	if err := c.ApplyReset(ctx, id, plan); err != nil {
		t.Fatal(err)
	}
	if got := itCommitted(t, adm, id)["lode.orders"]; got[3] != plan[0].Low || got[2] != 15 {
		t.Fatalf("after earliest p3: %v", got)
	}
	future, _ := ParseReset(ResetTimestamp, "-1s", time.Now().Add(time.Hour))
	plan, err = c.PlanReset(ctx, id, future)
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range plan {
		if ch.New != ch.High {
			t.Fatalf("a time after the last record must land on the end: %+v", ch)
		}
	}
}

// SPEC §6.6: a group with a member is refused by the dry run and by the
// apply; its offsets stay as they are.
func TestIntegrationResetRefusesNonEmptyGroup(t *testing.T) {
	c, adm, _ := itClient(t)
	ctx := ctxT(t)
	id := itGroup(t, adm, "live", map[string]map[int32]int64{"lode.logs": {0: 7, 1: 7, 2: 7}})

	member, err := kgo.NewClient(kgo.SeedBrokers(itBroker), kgo.ConsumerGroup(id), kgo.ConsumeTopics("lode.logs"),
		kgo.DisableAutoCommit(), kgo.ClientID("lode-it-member"))
	if err != nil {
		t.Fatal(err)
	}
	pctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for pctx.Err() == nil {
			member.PollFetches(pctx)
		}
	}()
	t.Cleanup(func() {
		stop()
		<-done
		member.Close() // leaves the group, so the cleanup can delete it
	})
	deadline := time.Now().Add(30 * time.Second)
	for {
		d, err := c.GroupDetail(ctx, id)
		if err == nil && d.State == StateStable && d.Members == 1 {
			if d.MemberList[0].ClientID != "lode-it-member" {
				t.Fatalf("member %+v", d.MemberList[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("group did not become Stable: %+v %v", d, err)
		}
		time.Sleep(200 * time.Millisecond)
	}

	_, err = c.PlanReset(ctx, id, ResetSpec{Partition: AllPartitions, Target: ResetEarliest})
	if !errors.Is(err, ErrGroupNotEmpty) {
		t.Fatalf("plan: %v", err)
	}
	err = c.ApplyReset(ctx, id, []OffsetChange{{Topic: "lode.logs", Partition: 0, Current: 7, New: 0}})
	if !errors.Is(err, ErrGroupNotEmpty) {
		t.Fatalf("apply: %v", err)
	}
	if got := itCommitted(t, adm, id)["lode.logs"]; got[0] != 7 || got[1] != 7 || got[2] != 7 {
		t.Fatalf("offsets changed: %v", got)
	}
}
