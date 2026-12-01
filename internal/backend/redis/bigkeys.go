package redis

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// Big keys defaults (SPEC §6.5).
const (
	// DefaultBigKeysLimit is how many keys a big-keys run samples.
	DefaultBigKeysLimit = 50_000
	// DefaultBigKeysTop is how many of the largest keys it keeps.
	DefaultBigKeysTop = 20
	// DefaultBigKeysRate caps the keys measured per second, so a run
	// adds at most ten small pipelines a second (SCAN COUNT 500 plus one
	// MEMORY USAGE per key) to a production server: 50,000 keys take at
	// least 10 s.
	DefaultBigKeysRate = 5_000
)

// BigKeysOptions configures BigKeys.
type BigKeysOptions struct {
	// Limit is how many keys to sample (DefaultBigKeysLimit when 0).
	Limit int
	// Top is how many of the largest keys to keep (DefaultBigKeysTop when
	// 0).
	Top int
	// Rate caps the keys measured per second (DefaultBigKeysRate when 0;
	// negative means no cap, for tests).
	Rate int
}

// BigKey is one of the largest keys found.
type BigKey struct {
	Key string
	// Type is the TYPE reply; "" while it is being read.
	Type string
	// Size is MEMORY USAGE in bytes (an estimate: nested values are
	// sampled, SAMPLES 5).
	Size int64
}

// BigKeysReport is a big-keys run's progress or result.
type BigKeysReport struct {
	// Scanned is how many keys were measured; Limit the sample size.
	Scanned int
	Limit   int
	Elapsed time.Duration
	// Complete is set when the scan covered every key (the keyspace is
	// smaller than the limit).
	Complete bool
	// Top are the largest keys so far, largest first.
	Top []BigKey
}

// bigKeysBatch is the SCAN COUNT of a big-keys run (as the Keys tab).
const bigKeysBatch = 500

// BigKeys implements Admin. It walks the keyspace (the current DB in
// standalone mode, every master in cluster mode) with M6's Scan — never
// KEYS — up to o.Limit keys, measures each batch with pipelined MEMORY
// USAGE (the server's default SAMPLES 5: SAMPLES 0 would read every
// element of a large collection), keeps the o.Top largest and reads TYPE
// for keys entering the top. Batches are paced to o.Rate keys a second.
// It runs in the caller's goroutine; ctx ends it.
func (c *Client) BigKeys(ctx context.Context, o BigKeysOptions, progress func(BigKeysReport)) (BigKeysReport, error) {
	if o.Limit <= 0 {
		o.Limit = DefaultBigKeysLimit
	}
	if o.Top <= 0 {
		o.Top = DefaultBigKeysTop
	}
	if o.Rate == 0 {
		o.Rate = DefaultBigKeysRate
	}
	if progress == nil {
		progress = func(BigKeysReport) {}
	}
	start := time.Now()
	rep := BigKeysReport{Limit: o.Limit}
	var (
		cur ScanCursor
		top []BigKey
		cut bool // keys of the last batch were left out at the limit
	)
	snapshot := func() BigKeysReport {
		rep.Elapsed = time.Since(start)
		rep.Top = slices.Clone(top)
		return rep
	}
	for !cur.Done() && rep.Scanned < o.Limit {
		keys, next, err := c.Scan(ctx, cur, "*", bigKeysBatch)
		if err != nil {
			return snapshot(), classify("SCAN", err)
		}
		cur = next
		if room := o.Limit - rep.Scanned; len(keys) > room {
			keys, cut = keys[:room], true
		}
		sizes, err := c.memoryUsage(ctx, keys)
		if err != nil {
			return snapshot(), err
		}
		rep.Scanned += len(keys)
		top = addBig(top, sizes, o.Top)
		if err := c.readTypes(ctx, top); err != nil {
			return snapshot(), err
		}
		top = slices.DeleteFunc(top, func(k BigKey) bool { return k.Type == "none" })
		rep.Complete = cur.Done() && !cut
		progress(snapshot())
		if !cur.Done() && rep.Scanned < o.Limit {
			if err := pace(ctx, start, rep.Scanned, o.Rate); err != nil {
				return snapshot(), err
			}
		}
	}
	return snapshot(), nil
}

// pace waits until n keys at rate keys a second have had their time since
// start; rate < 0 does not wait.
func pace(ctx context.Context, start time.Time, n, rate int) error {
	if rate <= 0 {
		return ctx.Err()
	}
	due := start.Add(time.Duration(float64(n) / float64(rate) * float64(time.Second)))
	wait := time.Until(due)
	if wait <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// memoryUsage reads MEMORY USAGE of keys in one pipeline. Keys that are
// gone are left out; a refusal (NOPERM, unknown command) fails the run.
func (c *Client) memoryUsage(ctx context.Context, keys []string) ([]BigKey, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	pipe := c.client().Pipeline()
	cmds := make([]*goredis.Cmd, len(keys))
	for i, k := range keys {
		cmds[i] = goredis.NewCmd(ctx, "memory", "usage", k)
		cmds[i].SetFirstKeyPos(2)
		_ = pipe.Process(ctx, cmds[i])
	}
	_, _ = pipe.Exec(ctx) // per-command errors are read below
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([]BigKey, 0, len(keys))
	for i, cmd := range cmds {
		n, err := cmd.Int64()
		switch {
		case err == nil:
			out = append(out, BigKey{Key: keys[i], Size: n})
		case errors.Is(err, goredis.Nil):
			// The key expired or was deleted since SCAN returned it.
		case isRedisError(err) && !refused(err):
			// A per-key error (a key moved mid-resharding): skip it.
		default:
			return nil, classify("MEMORY USAGE", err)
		}
	}
	return out, nil
}

// refused reports whether a server error refuses the command itself.
func refused(err error) bool {
	msg := err.Error()
	return strings.HasPrefix(msg, "NOPERM") || strings.HasPrefix(msg, "ERR unknown")
}

// addBig merges measured keys into top (largest first, by name on ties;
// a key seen again keeps its type) and keeps n.
func addBig(top, sizes []BigKey, n int) []BigKey {
	have := len(top)
	for _, k := range sizes {
		if i := slices.IndexFunc(top[:have], func(t BigKey) bool { return t.Key == k.Key }); i >= 0 {
			top[i].Size = k.Size
			continue
		}
		top = append(top, k)
	}
	slices.SortFunc(top, func(a, b BigKey) int {
		if c := cmp.Compare(b.Size, a.Size); c != 0 {
			return c
		}
		return strings.Compare(a.Key, b.Key)
	})
	// SCAN may return a key twice within a batch.
	top = slices.CompactFunc(top, func(a, b BigKey) bool { return a.Key == b.Key })
	return top[:min(len(top), n)]
}

// readTypes reads TYPE of the keys in top that lack one, in one
// pipeline; a key that is gone gets "none".
func (c *Client) readTypes(ctx context.Context, top []BigKey) error {
	var idx []int
	for i, k := range top {
		if k.Type == "" {
			idx = append(idx, i)
		}
	}
	if len(idx) == 0 {
		return nil
	}
	pipe := c.client().Pipeline()
	cmds := make([]*goredis.StatusCmd, len(idx))
	for j, i := range idx {
		cmds[j] = pipe.Type(ctx, top[i].Key)
	}
	_, _ = pipe.Exec(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	for j, i := range idx {
		t, err := cmds[j].Result()
		switch {
		case err == nil:
			top[i].Type = t
		case isRedisError(err) && refused(err):
			return classify("TYPE", err)
		}
	}
	return nil
}
