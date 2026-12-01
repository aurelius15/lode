// Command kafkaseed loads lode's Kafka sample data (SPEC §9) into the
// compose Kafka: `make seed` runs it. It is idempotent: topics are created
// when missing and filled only while empty, and the consumer groups'
// offsets are committed to the same values every time (which also undoes
// offset resets tried on them).
//
//	go run ./tools/kafkaseed -brokers localhost:19092
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
)

// Consumer groups without members (state Empty), for the Groups tab and
// the offset reset wizard (M5).
const (
	// LaggingGroup has committed offsets half-way through lode.orders.
	LaggingGroup = "lode-seed-lagging"
	// ResetGroup has commits on two topics: a quarter of the way through
	// lode.orders (lagging) and at the end of lode.logs (caught up).
	ResetGroup = "lode-seed-reset"
)

type topic struct {
	name       string
	partitions int32
	configs    map[string]*string
	records    func(now time.Time) []*kgo.Record
}

func str(s string) *string { return &s }

// span spreads n records over the two hours before now, oldest first, so
// relative start positions such as -15m land inside the data.
func span(now time.Time, i, n int) time.Time {
	return now.Add(-2 * time.Hour).Add(time.Duration(i) * (2 * time.Hour) / time.Duration(n))
}

var topics = []topic{
	{
		// JSON values with keys and headers.
		name: "lode.orders", partitions: 6,
		records: func(now time.Time) []*kgo.Record {
			types := []string{"created", "paid", "shipped", "refunded"}
			var out []*kgo.Record
			for i := range 600 {
				out = append(out, &kgo.Record{
					Partition: int32(i % 6),
					Timestamp: span(now, i, 600),
					Key:       fmt.Appendf(nil, "order-%d", 88000+i),
					Value: fmt.Appendf(nil, `{"type":%q,"order":%d,"amount":%d.%02d,"items":[{"sku":"sku-%d","qty":%d}]}`,
						types[i%4], 88000+i, 10+i%200, i%100, i%37, 1+i%3),
					Headers: []kgo.RecordHeader{
						{Key: "trace-id", Value: fmt.Appendf(nil, "%016x", uint64(i)*0x9e3779b97f4a7c15)},
						{Key: "source", Value: []byte("lode-seed")},
					},
				})
			}
			return out
		},
	},
	{
		// UTF-8 text, some without keys, some multi-line.
		name: "lode.logs", partitions: 3,
		records: func(now time.Time) []*kgo.Record {
			levels := []string{"INFO", "WARN", "ERROR", "DEBUG"}
			var out []*kgo.Record
			for i := range 300 {
				r := &kgo.Record{
					Partition: int32(i % 3),
					Timestamp: span(now, i, 300),
					Value:     fmt.Appendf(nil, "%s request %d served in %d ms", levels[i%4], i, 3+i%250),
				}
				if i%10 == 0 {
					r.Value = fmt.Appendf(nil, "ERROR request %d failed\n\tat handler.go:%d\n\tat server.go:88", i, 40+i%60)
				}
				if i%2 == 0 {
					r.Key = fmt.Appendf(nil, "host-%d", i%5)
				}
				out = append(out, r)
			}
			return out
		},
	},
	{
		// Binary keys and values (hex dump preview).
		name: "lode.binary", partitions: 1,
		records: func(now time.Time) []*kgo.Record {
			var out []*kgo.Record
			for i := range 50 {
				v := make([]byte, 16+i)
				for j := range v {
					v[j] = byte((i*31 + j*17) % 256)
				}
				out = append(out, &kgo.Record{Timestamp: span(now, i, 50), Key: []byte{0x00, byte(i)}, Value: v})
			}
			return out
		},
	},
	{
		// A compacted changelog with repeated keys and tombstones.
		name: "lode.users.cdc", partitions: 3,
		configs: map[string]*string{"cleanup.policy": str("compact"), "min.cleanable.dirty.ratio": str("0.1")},
		records: func(now time.Time) []*kgo.Record {
			var out []*kgo.Record
			for i := range 200 {
				key := fmt.Appendf(nil, "user-%d", i%50)
				r := &kgo.Record{Partition: int32(i % 50 % 3), Timestamp: span(now, i, 200), Key: key,
					Value: fmt.Appendf(nil, `{"user":%d,"version":%d,"email":"user%d@example.com"}`, i%50, i/50, i%50)}
				if i >= 190 {
					r.Value = nil // tombstone
				}
				out = append(out, r)
			}
			return out
		},
	},
	{
		// More messages than the default 5,000 ring buffer.
		name: "lode.paging", partitions: 1,
		configs: map[string]*string{"retention.ms": str("-1")},
		records: func(now time.Time) []*kgo.Record {
			var out []*kgo.Record
			for i := range 6000 {
				out = append(out, &kgo.Record{Timestamp: span(now, i, 6000), Key: fmt.Appendf(nil, "%d", i), Value: fmt.Appendf(nil, `{"n":%d}`, i)})
			}
			return out
		},
	},
}

func main() {
	brokers := flag.String("brokers", "localhost:19092", "bootstrap broker")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	err := run(ctx, *brokers)
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, "kafkaseed:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, brokers string) error {
	cl, err := kgo.NewClient(
		kgo.SeedBrokers(brokers),
		kgo.ClientID("lode-seed"),
		kgo.RecordPartitioner(kgo.ManualPartitioner()),
	)
	if err != nil {
		return err
	}
	defer cl.Close()
	adm := kadm.NewClient(cl)
	now := time.Now()

	for _, tp := range topics {
		resp, err := adm.CreateTopic(ctx, tp.partitions, 1, tp.configs, tp.name)
		if err == nil {
			err = resp.Err
		}
		if err != nil && !errors.Is(err, kerr.TopicAlreadyExists) {
			return fmt.Errorf("create %s: %w", tp.name, err)
		}
		ends, err := waitForOffsets(ctx, adm, tp.name, tp.partitions)
		if err != nil {
			return err
		}
		var total int64
		ends.Each(func(o kadm.ListedOffset) { total += o.Offset })
		if total > 0 {
			fmt.Printf("%-16s already seeded (%d messages)\n", tp.name, total)
			continue
		}
		recs := tp.records(now)
		for _, r := range recs {
			r.Topic = tp.name
		}
		if err := cl.ProduceSync(ctx, recs...).FirstErr(); err != nil {
			return fmt.Errorf("produce %s: %w", tp.name, err)
		}
		fmt.Printf("%-16s %d messages\n", tp.name, len(recs))
	}

	// The groups' offsets, relative to what the seed produced (the topics
	// may have grown since, e.g. records produced while trying lode).
	ends, err := adm.ListEndOffsets(ctx, "lode.orders", "lode.logs")
	if err != nil {
		return err
	}
	seeded := map[string]int64{}
	for _, tp := range topics {
		seeded[tp.name] = int64(len(tp.records(now))) / int64(tp.partitions)
	}
	commit := func(group, what string, frac map[string]float64) error {
		var offs kadm.Offsets
		ends.Each(func(o kadm.ListedOffset) {
			if f, ok := frac[o.Topic]; ok {
				offs.AddOffset(o.Topic, o.Partition, min(int64(f*float64(seeded[o.Topic])), o.Offset), -1)
			}
		})
		if err := adm.CommitAllOffsets(ctx, group, offs); err != nil {
			return fmt.Errorf("commit %s: %w", group, err)
		}
		fmt.Printf("%-16s committed %s\n", group, what)
		return nil
	}
	if err := commit(LaggingGroup, "half-way through lode.orders", map[string]float64{"lode.orders": 0.5}); err != nil {
		return err
	}
	return commit(ResetGroup, "a quarter of lode.orders, all of lode.logs", map[string]float64{"lode.orders": 0.25, "lode.logs": 1})
}

// waitForOffsets lists the end offsets of a new topic, retrying while its
// partitions are not ready yet.
func waitForOffsets(ctx context.Context, adm *kadm.Client, name string, parts int32) (kadm.ListedOffsets, error) {
	for {
		ends, err := adm.ListEndOffsets(ctx, name)
		ready := err == nil && len(ends[name]) == int(parts)
		if ready {
			ends.Each(func(o kadm.ListedOffset) {
				if o.Err != nil {
					ready = false
				}
			})
		}
		if ready {
			return ends, nil
		}
		select {
		case <-ctx.Done():
			if err == nil {
				err = ctx.Err()
			}
			return nil, fmt.Errorf("topic %s not ready: %w", name, err)
		case <-time.After(200 * time.Millisecond):
		}
	}
}
