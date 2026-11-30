package kafka

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kmsg"
)

// Topic configs shown in the Topics list.
const (
	configRetention = "retention.ms"
	configCleanup   = "cleanup.policy"
)

// IsInternal reports whether a topic is hidden by default: topics the
// broker flags as internal (__consumer_offsets, __transaction_state) and,
// by convention, every name starting with "_" (_schemas,
// _confluent-*, __amazon_msk_canary, …).
func IsInternal(name string, flagged bool) bool {
	return flagged || strings.HasPrefix(name, "_")
}

// Topics implements Browser. Metadata errors fail the call; watermarks and
// configs that cannot be read (missing ACLs, a broker down) leave the
// topic's counts Unknown instead.
func (c *Client) Topics(ctx context.Context, includeInternal bool) ([]Topic, error) {
	tds, err := c.adm.ListTopicsWithInternal(ctx)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, td := range tds.Sorted() {
		if td.Topic == "" || !includeInternal && IsInternal(td.Topic, td.IsInternal) {
			continue
		}
		names = append(names, td.Topic)
	}
	if len(names) == 0 {
		return nil, nil
	}

	var (
		wg           sync.WaitGroup
		starts, ends kadm.ListedOffsets
		cfgs         kadm.ResourceConfigs
	)
	// Partial results are fine: a failed shard leaves its partitions out.
	wg.Go(func() { starts, _ = c.adm.ListStartOffsets(ctx, names...) })
	wg.Go(func() { ends, _ = c.adm.ListEndOffsets(ctx, names...) })
	wg.Go(func() { cfgs, _ = c.adm.DescribeTopicConfigs(ctx, names...) })
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	out := make([]Topic, 0, len(names))
	for _, name := range names {
		td := tds[name]
		t := Topic{
			Name:        name,
			Internal:    IsInternal(name, td.IsInternal),
			Partitions:  len(td.Partitions),
			Replication: td.Partitions.NumReplicas(),
			Err:         td.Err,
		}
		t.Messages = messages(td.Partitions.Numbers(), starts[name], ends[name])
		if t.Err != nil {
			t.Messages = Unknown
		}
		applyConfigs(&t, cfgs, name)
		out = append(out, t)
	}
	return out, nil
}

// messages sums high − low over the partitions; Unknown when any
// partition's watermarks are missing.
func messages(parts []int32, starts, ends map[int32]kadm.ListedOffset) int64 {
	if len(parts) == 0 {
		return 0
	}
	var total int64
	for _, p := range parts {
		lo, ok1 := starts[p]
		hi, ok2 := ends[p]
		if !ok1 || !ok2 || lo.Err != nil || hi.Err != nil || lo.Offset < 0 || hi.Offset < 0 {
			return Unknown
		}
		total += max(hi.Offset-lo.Offset, 0)
	}
	return total
}

// applyConfigs sets retention and cleanup policy from the topic's configs.
func applyConfigs(t *Topic, cfgs kadm.ResourceConfigs, name string) {
	rc, err := cfgs.On(name, nil)
	if err != nil || rc.Err != nil {
		return
	}
	for _, cf := range rc.Configs {
		switch cf.Key {
		case configRetention:
			if n, err := strconv.ParseInt(cf.MaybeValue(), 10, 64); err == nil {
				t.RetentionMs, t.RetentionKnown = n, true
				if n < 0 {
					t.RetentionMs = RetentionInfinite
				}
			}
		case configCleanup:
			t.Cleanup = cf.MaybeValue()
		}
	}
}

// TopicDetail implements Browser.
func (c *Client) TopicDetail(ctx context.Context, name string) (*TopicDetail, error) {
	tds, err := c.adm.ListTopicsWithInternal(ctx, name)
	if err != nil {
		return nil, err
	}
	td, ok := tds[name]
	switch {
	case !ok || errors.Is(td.Err, kerr.UnknownTopicOrPartition):
		return nil, fmt.Errorf("%w: %s", ErrTopicNotFound, name)
	case td.Err != nil:
		return nil, td.Err
	}

	var (
		wg           sync.WaitGroup
		starts, ends kadm.ListedOffsets
		cfgs         kadm.ResourceConfigs
		cfgErr       error
	)
	wg.Go(func() { starts, _ = c.adm.ListStartOffsets(ctx, name) })
	wg.Go(func() { ends, _ = c.adm.ListEndOffsets(ctx, name) })
	wg.Go(func() { cfgs, cfgErr = c.adm.DescribeTopicConfigs(ctx, name) })
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	d := &TopicDetail{Topic: Topic{
		Name:        name,
		Internal:    IsInternal(name, td.IsInternal),
		Partitions:  len(td.Partitions),
		Replication: td.Partitions.NumReplicas(),
	}}
	d.Messages = messages(td.Partitions.Numbers(), starts[name], ends[name])
	for _, pd := range td.Partitions.Sorted() {
		p := Partition{
			ID: pd.Partition, Leader: pd.Leader,
			Replicas: pd.Replicas, ISR: pd.ISR, Offline: pd.OfflineReplicas,
			Low: Unknown, High: Unknown, Err: pd.Err,
		}
		if lo, ok := starts[name][p.ID]; ok && lo.Err == nil {
			p.Low = lo.Offset
		}
		if hi, ok := ends[name][p.ID]; ok && hi.Err == nil {
			p.High = hi.Offset
		}
		d.Partitions = append(d.Partitions, p)
	}

	applyConfigs(&d.Topic, cfgs, name)
	rc, err := cfgs.On(name, nil)
	switch {
	case cfgErr != nil:
		d.ConfigErr = cfgErr
	case err != nil:
		d.ConfigErr = err
	case rc.Err != nil:
		d.ConfigErr = rc.Err
	default:
		for _, cf := range rc.Configs {
			if cf.Source == kmsg.ConfigSourceDefaultConfig {
				continue
			}
			d.Configs = append(d.Configs, Config{
				Name: cf.Key, Value: cf.MaybeValue(), Sensitive: cf.Sensitive, Source: sourceName(cf.Source),
			})
		}
		slices.SortFunc(d.Configs, func(a, b Config) int { return strings.Compare(a.Name, b.Name) })
	}
	return d, nil
}

func sourceName(s kmsg.ConfigSource) string {
	switch s {
	case kmsg.ConfigSourceDynamicTopicConfig:
		return "topic"
	case kmsg.ConfigSourceDynamicBrokerConfig:
		return "broker"
	case kmsg.ConfigSourceDynamicDefaultBrokerConfig:
		return "cluster"
	case kmsg.ConfigSourceStaticBrokerConfig:
		return "static"
	case kmsg.ConfigSourceDefaultConfig:
		return "default"
	default:
		return strings.ToLower(s.String())
	}
}
