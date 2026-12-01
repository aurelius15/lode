package kafka

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
)

// Consumer tuning.
const (
	// consumeBuffer is the record channel's capacity.
	consumeBuffer = 512
	// pollMax caps the records taken from one poll.
	pollMax = 500
	// minIdle is the least a bounded read (Follow off) waits for the next
	// record before it gives up. Bounded reads normally end exactly, when
	// every partition reached its end offset (transaction markers count,
	// see consume); this only ends reads whose end can no longer be
	// reached, such as a log truncated below it. The first poll also
	// dials, authenticates and loads metadata on a new client.
	minIdle = 10 * time.Second
)

// Resolve implements Browser: it turns start into the first offset to read
// for each selected partition, clamped to the partition's watermarks. An
// exact offset needs a single partition.
func (c *Client) Resolve(ctx context.Context, topic string, partition int32, start Start) (Positions, error) {
	tds, err := c.adm.ListTopicsWithInternal(ctx, topic)
	if err != nil {
		return nil, err
	}
	td, ok := tds[topic]
	switch {
	case !ok || errors.Is(td.Err, kerr.UnknownTopicOrPartition):
		return nil, fmt.Errorf("%w: %s", ErrTopicNotFound, topic)
	case td.Err != nil:
		return nil, td.Err
	}
	parts := td.Partitions.Numbers()
	if partition != AllPartitions {
		if !slices.Contains(parts, partition) {
			return nil, fmt.Errorf("topic %s has no partition %d (0–%d)", topic, partition, len(parts)-1)
		}
		parts = []int32{partition}
	} else if start.Kind == StartOffset {
		return nil, errors.New("an exact offset needs a partition")
	}

	lows, err := c.adm.ListStartOffsets(ctx, topic)
	if err != nil {
		return nil, fmt.Errorf("list start offsets: %w", err)
	}
	highs, err := c.adm.ListEndOffsets(ctx, topic)
	if err != nil {
		return nil, fmt.Errorf("list end offsets: %w", err)
	}
	var at kadm.ListedOffsets
	if start.Kind == StartTimestamp {
		at, err = c.adm.ListOffsetsAfterMilli(ctx, start.Time.UnixMilli(), topic)
		if err != nil {
			return nil, fmt.Errorf("list offsets by time: %w", err)
		}
	}

	pos := make(Positions, len(parts))
	for _, p := range parts {
		lo, err := listed(lows, topic, p)
		if err != nil {
			return nil, err
		}
		hi, err := listed(highs, topic, p)
		if err != nil {
			return nil, err
		}
		r := Range{Low: lo, High: hi}
		switch start.Kind {
		case StartNewest:
			r.Start = hi
		case StartNewestMinus:
			r.Start = hi - start.N
		case StartOldest:
			r.Start = lo
		case StartOffset:
			r.Start = start.N
		case StartTimestamp:
			if r.Start, err = listed(at, topic, p); err != nil {
				return nil, err
			}
		}
		r.Start = min(max(r.Start, lo), hi)
		pos[p] = r
	}
	return pos, nil
}

func listed(l kadm.ListedOffsets, topic string, p int32) (int64, error) {
	o, ok := l.Lookup(topic, p)
	switch {
	case !ok:
		return 0, fmt.Errorf("no offsets for partition %d", p)
	case o.Err != nil:
		return 0, fmt.Errorf("partition %d: %w", p, o.Err)
	}
	return o.Offset, nil
}

// Consume implements Browser. It never joins a consumer group and never
// commits: each call gets its own client with direct partition assignment
// (kgo.ConsumePartitions) and no group ID.
//
// Records arrive on the first channel; the second receives at most one
// error. Both are closed when reading ends: the context is cancelled, a
// bounded read (Follow off or Until set) reached its end, or an error
// occurred. Callers must drain the record channel or cancel the context.
func (c *Client) Consume(ctx context.Context, spec ConsumeSpec) (<-chan Record, <-chan error) {
	out := make(chan Record, consumeBuffer)
	errc := make(chan error, 1)
	go func() {
		defer close(errc)
		defer close(out)
		if err := c.consume(ctx, spec, out); err != nil && ctx.Err() == nil {
			errc <- err
		}
	}()
	return out, errc
}

func (c *Client) consume(ctx context.Context, spec ConsumeSpec, out chan<- Record) error {
	offsets, until := spec.Offsets, spec.Until
	if offsets == nil {
		pos, err := c.Resolve(ctx, spec.Topic, spec.Partition, spec.Start)
		if err != nil {
			return err
		}
		offsets = pos.Starts()
		if !spec.Follow && until == nil {
			until = pos.Highs()
		}
	}
	if !spec.Follow && until == nil {
		ends, err := c.adm.ListEndOffsets(ctx, spec.Topic)
		if err != nil {
			return fmt.Errorf("list end offsets: %w", err)
		}
		until = map[int32]int64{}
		for p := range offsets {
			if until[p], err = listed(ends, spec.Topic, p); err != nil {
				return err
			}
		}
	}

	assign := map[int32]kgo.Offset{}
	for p, o := range offsets {
		if until != nil {
			if end, ok := until[p]; !ok || o >= end {
				continue
			}
		}
		assign[p] = kgo.NewOffset().At(o)
	}
	if len(assign) == 0 {
		return nil
	}

	opts := append(slices.Clone(c.opts),
		kgo.ConsumePartitions(map[string]map[int32]kgo.Offset{spec.Topic: assign}),
		// An offset deleted by retention meanwhile restarts at the log start.
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		// Transaction markers occupy offsets too: seeing them lets a
		// bounded read end exactly at its end offsets. They are never
		// passed on.
		kgo.KeepControlRecords(),
	)
	cl, err := kgo.NewClient(opts...)
	if err != nil {
		return err
	}
	defer cl.Close()

	open := len(assign) // partitions not at their end yet (bounded reads)
	done := map[int32]bool{}
	idle := max(minIdle, 3*c.timeout)
	for {
		pctx, cancel := ctx, context.CancelFunc(func() {})
		if until != nil {
			pctx, cancel = context.WithTimeout(ctx, idle)
		}
		fs := cl.PollRecords(pctx, pollMax)
		timedOut := pctx.Err() != nil
		cancel()
		if ctx.Err() != nil {
			return nil
		}
		var ferr error
		fs.EachError(func(_ string, p int32, err error) {
			if ferr == nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
				ferr = fmt.Errorf("partition %d: %w", p, err)
			}
		})
		if ferr != nil {
			return ferr
		}
		n := 0
		for it := fs.RecordIter(); !it.Done(); {
			r := it.Next()
			n++
			if until != nil {
				if done[r.Partition] {
					continue
				}
				if r.Offset >= until[r.Partition] {
					done[r.Partition] = true
					open--
					continue
				}
			}
			if !r.Attrs.IsControl() {
				select {
				case out <- convert(r):
				case <-ctx.Done():
					return nil
				}
			}
			if until != nil && r.Offset+1 >= until[r.Partition] {
				done[r.Partition] = true
				open--
			}
		}
		if until != nil && (open <= 0 || n == 0 && timedOut) {
			return nil
		}
	}
}

func convert(r *kgo.Record) Record {
	rec := Record{
		Topic:     r.Topic,
		Partition: r.Partition,
		Offset:    r.Offset,
		Timestamp: r.Timestamp,
		Key:       r.Key,
		Value:     r.Value,
	}
	if len(r.Headers) > 0 {
		rec.Headers = make([]Header, len(r.Headers))
		for i, h := range r.Headers {
			rec.Headers[i] = Header{Key: h.Key, Value: h.Value}
		}
	}
	return rec
}
