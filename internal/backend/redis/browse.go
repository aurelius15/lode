package redis

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// Scan implements Browser. In cluster mode every master not finished yet
// runs one SCAN step in parallel; the keys are merged.
func (c *Client) Scan(ctx context.Context, cur ScanCursor, match string, count int) ([]string, ScanCursor, error) {
	if match == "" {
		match = "*"
	}
	if count <= 0 {
		count = 500
	}
	next := ScanCursor{started: true, next: maps.Clone(cur.next), done: maps.Clone(cur.done)}
	if next.next == nil {
		next.next, next.done = map[string]uint64{}, map[string]bool{}
	}
	nodes, err := c.scanNodes(ctx)
	if err != nil {
		return nil, cur, err
	}
	type result struct {
		addr string
		keys []string
		next uint64
		err  error
	}
	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		res []result
	)
	for addr, node := range nodes {
		if next.done[addr] {
			continue
		}
		if _, ok := next.next[addr]; !ok {
			next.next[addr] = 0 // a node that joined (or the first call)
		}
		wg.Add(1)
		go func(addr string, node goredis.UniversalClient, from uint64) {
			defer wg.Done()
			keys, to, err := node.Scan(ctx, from, match, int64(count)).Result()
			mu.Lock()
			res = append(res, result{addr: addr, keys: keys, next: to, err: err})
			mu.Unlock()
		}(addr, node, next.next[addr])
	}
	wg.Wait()
	// Nodes that left the cluster cannot be continued.
	for addr := range next.next {
		if _, ok := nodes[addr]; !ok {
			next.done[addr] = true
		}
	}
	sort.Slice(res, func(i, j int) bool { return res[i].addr < res[j].addr })
	var keys []string
	for _, r := range res {
		if r.err != nil {
			return nil, cur, r.err
		}
		keys = append(keys, r.keys...)
		next.next[r.addr] = r.next
		if r.next == 0 {
			next.done[r.addr] = true
		}
	}
	return keys, next, nil
}

// scanNodes returns the clients to scan, by address: the masters in
// cluster mode, the client itself ("") otherwise.
func (c *Client) scanNodes(ctx context.Context) (map[string]goredis.UniversalClient, error) {
	cl := c.client()
	cc, ok := cl.(*goredis.ClusterClient)
	if !ok {
		return map[string]goredis.UniversalClient{"": cl}, nil
	}
	var mu sync.Mutex
	out := map[string]goredis.UniversalClient{}
	err := cc.ForEachMaster(ctx, func(_ context.Context, node *goredis.Client) error {
		mu.Lock()
		out[node.Options().Addr] = node
		mu.Unlock()
		return nil
	})
	return out, err
}

// Meta implements Browser.
func (c *Client) Meta(ctx context.Context, keys []string) ([]KeyMeta, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	pipe := c.client().Pipeline()
	types := make([]*goredis.StatusCmd, len(keys))
	ttls := make([]*goredis.DurationCmd, len(keys))
	mems := make([]*goredis.Cmd, len(keys))
	for i, k := range keys {
		types[i] = pipe.Type(ctx, k)
		ttls[i] = pipe.PTTL(ctx, k)
		mems[i] = goredis.NewCmd(ctx, "memory", "usage", k, "samples", "0")
		mems[i].SetFirstKeyPos(2)
		_ = pipe.Process(ctx, mems[i])
	}
	_, _ = pipe.Exec(ctx) // per-command errors are read below
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([]KeyMeta, len(keys))
	failed := 0
	var first error
	for i, k := range keys {
		m := KeyMeta{Key: k, TTL: NoTTL, Size: -1}
		t, err := types[i].Result()
		if err == nil {
			m.Type = t
			var ttl time.Duration
			ttl, err = ttls[i].Result()
			switch {
			case err != nil:
			case ttl == -2:
				m.Type = "none"
			case ttl >= 0:
				m.TTL = ttl
			}
		}
		if err != nil {
			m.Err = err
			failed++
			if first == nil {
				first = err
			}
		}
		if n, err := mems[i].Int64(); err == nil {
			m.Size = n
		}
		out[i] = m
	}
	// Nothing could be read (connection lost, NOPERM on TYPE): an error.
	if failed == len(keys) && !isRedisError(first) {
		return nil, first
	}
	return out, nil
}

// Value implements Browser.
func (c *Client) Value(ctx context.Context, key string, page ValuePage) (Value, ValuePage, error) {
	cl := c.client()
	if page.Count <= 0 {
		page.Count = DefaultPage
	}
	v := Value{Key: key, Type: page.Type, Total: -1}
	if v.Type == "" {
		t, err := cl.Type(ctx, key).Result()
		if err != nil {
			return v, page, err
		}
		v.Type = t
		page.Type = t
	}
	next := page
	next.Done = true
	var err error
	switch v.Type {
	case "none":
		return v, next, ErrNoKey
	case TypeString:
		err = c.readString(ctx, cl, &v)
	case TypeJSON:
		var s string
		s, err = cl.Do(ctx, "JSON.GET", key).Text()
		v.Bytes = []byte(s)
		v.Total = int64(len(s))
	case TypeHash, TypeSet:
		next, err = c.readScanned(ctx, cl, &v, page)
	case TypeList:
		next, err = c.readList(ctx, cl, &v, page)
	case TypeZSet:
		next, err = c.readZSet(ctx, cl, &v, page)
	case TypeStream:
		next, err = c.readStream(ctx, cl, &v, page)
	default:
		return v, next, fmt.Errorf("%s values are not shown here; use the Console", v.Type)
	}
	if errors.Is(err, goredis.Nil) {
		err = ErrNoKey
	}
	return v, next, err
}

func (c *Client) readString(ctx context.Context, cl goredis.UniversalClient, v *Value) error {
	pipe := cl.Pipeline()
	n := pipe.StrLen(ctx, v.Key)
	s := pipe.GetRange(ctx, v.Key, 0, MaxString-1)
	if _, err := pipe.Exec(ctx); err != nil {
		return err
	}
	v.Total = n.Val()
	v.Bytes = []byte(s.Val())
	v.Truncated = int64(len(v.Bytes)) < v.Total
	return nil
}

// maxScanSteps bounds the HSCAN / SSCAN calls of one page: a sparse
// hash table can return nothing for many steps.
const maxScanSteps = 32

// readScanned reads a hash (HSCAN) or set (SSCAN) page: steps until a
// page is full or the cursor is back at 0. Small (listpack) values come
// back whole in one step, which may exceed the page size.
func (c *Client) readScanned(ctx context.Context, cl goredis.UniversalClient, v *Value, page ValuePage) (ValuePage, error) {
	hash := v.Type == TypeHash
	var total int64
	var err error
	if hash {
		total, err = cl.HLen(ctx, v.Key).Result()
	} else {
		total, err = cl.SCard(ctx, v.Key).Result()
	}
	if err != nil {
		return page, err
	}
	if total == 0 {
		return page, ErrNoKey
	}
	v.Total = total
	next := page
	cur := page.Cursor
	for step := 0; step < maxScanSteps; step++ {
		var items []string
		if hash {
			items, cur, err = cl.HScan(ctx, v.Key, cur, "*", int64(page.Count)).Result()
		} else {
			items, cur, err = cl.SScan(ctx, v.Key, cur, "*", int64(page.Count)).Result()
		}
		if err != nil {
			return page, err
		}
		if hash {
			for i := 0; i+1 < len(items); i += 2 {
				v.Items = append(v.Items, Item{Field: items[i], Value: []byte(items[i+1])})
			}
		} else {
			for _, m := range items {
				v.Items = append(v.Items, Item{Field: m})
			}
		}
		if cur == 0 || len(v.Items) >= page.Count {
			break
		}
	}
	next.Cursor = cur
	next.Done = cur == 0
	return next, nil
}

func (c *Client) readList(ctx context.Context, cl goredis.UniversalClient, v *Value, page ValuePage) (ValuePage, error) {
	pipe := cl.Pipeline()
	n := pipe.LLen(ctx, v.Key)
	r := pipe.LRange(ctx, v.Key, page.Offset, page.Offset+int64(page.Count)-1)
	if _, err := pipe.Exec(ctx); err != nil {
		return page, err
	}
	v.Total = n.Val()
	if v.Total == 0 {
		return page, ErrNoKey
	}
	for i, e := range r.Val() {
		v.Items = append(v.Items, Item{Index: page.Offset + int64(i), Value: []byte(e)})
	}
	next := page
	next.Offset = page.Offset + int64(len(v.Items))
	next.Done = len(v.Items) == 0 || next.Offset >= v.Total
	return next, nil
}

func (c *Client) readZSet(ctx context.Context, cl goredis.UniversalClient, v *Value, page ValuePage) (ValuePage, error) {
	pipe := cl.Pipeline()
	n := pipe.ZCard(ctx, v.Key)
	r := pipe.ZRangeWithScores(ctx, v.Key, page.Offset, page.Offset+int64(page.Count)-1)
	if _, err := pipe.Exec(ctx); err != nil {
		return page, err
	}
	v.Total = n.Val()
	if v.Total == 0 {
		return page, ErrNoKey
	}
	for _, z := range r.Val() {
		m, _ := z.Member.(string)
		v.Items = append(v.Items, Item{Field: m, Score: z.Score})
	}
	next := page
	next.Offset = page.Offset + int64(len(v.Items))
	next.Done = len(v.Items) == 0 || next.Offset >= v.Total
	return next, nil
}

// readStream reads entries newest first (XREVRANGE); the first page also
// reads the consumer groups.
func (c *Client) readStream(ctx context.Context, cl goredis.UniversalClient, v *Value, page ValuePage) (ValuePage, error) {
	first := page.Before == ""
	end := "+"
	if !first {
		end = "(" + page.Before
	}
	pipe := cl.Pipeline()
	n := pipe.XLen(ctx, v.Key)
	r := pipe.Do(ctx, "XREVRANGE", v.Key, end, "-", "COUNT", page.Count)
	if _, err := pipe.Exec(ctx); err != nil {
		return page, err
	}
	v.Total = n.Val() // 0 is an existing, empty stream
	entries, _ := r.Val().([]any)
	for _, e := range entries {
		it, ok := streamEntry(e)
		if ok {
			v.Items = append(v.Items, it)
		}
	}
	if first {
		// Read raw: before Redis 7 there is no lag field, which the typed
		// go-redis reply would show as 0 ("caught up").
		cmd := goredis.NewCmd(ctx, "xinfo", "groups", v.Key)
		cmd.SetFirstKeyPos(2)
		_ = cl.Process(ctx, cmd)
		if raw, err := cmd.Result(); err != nil {
			v.GroupsErr = err
		} else {
			v.Groups = parseGroups(raw)
		}
	}
	next := page
	next.Done = len(v.Items) < page.Count
	if len(v.Items) > 0 {
		next.Before = v.Items[len(v.Items)-1].Field
	}
	return next, nil
}

// parseGroups reads XINFO GROUPS: a list of maps (RESP3) or of flat
// field / value lists (RESP2).
func parseGroups(raw any) []StreamGroup {
	list, _ := raw.([]any)
	out := make([]StreamGroup, 0, len(list))
	for _, g := range list {
		fields := map[string]any{}
		switch x := g.(type) {
		case map[any]any:
			for k, val := range x {
				fields[fmt.Sprint(k)] = val
			}
		case []any:
			for i := 0; i+1 < len(x); i += 2 {
				fields[fmt.Sprint(x[i])] = x[i+1]
			}
		}
		num := func(k string) int64 {
			n, _ := fields[k].(int64)
			return n
		}
		sg := StreamGroup{
			Name: fmt.Sprint(fields["name"]), Consumers: num("consumers"), Pending: num("pending"),
			LastDelivered: fmt.Sprint(fields["last-delivered-id"]), Lag: -1,
		}
		if n, ok := fields["lag"].(int64); ok {
			sg.Lag = n
		}
		out = append(out, sg)
	}
	return out
}

// streamEntry converts one XRANGE element: [id, [field, value, …]].
func streamEntry(e any) (Item, bool) {
	parts, ok := e.([]any)
	if !ok || len(parts) < 2 {
		return Item{}, false
	}
	id, _ := parts[0].(string)
	fields, _ := parts[1].([]any)
	it := Item{Field: id}
	for _, f := range fields {
		it.Entry = append(it.Entry, fmt.Sprint(f))
	}
	return it, true
}

// SetTTL implements Browser.
func (c *Client) SetTTL(ctx context.Context, key string, ttl time.Duration) error {
	if c.readOnly {
		return ErrReadOnly
	}
	cl := c.client()
	var ok bool
	var err error
	if ttl > 0 {
		ok, err = cl.PExpire(ctx, key, ttl).Result()
	} else {
		ok, err = cl.Persist(ctx, key).Result()
		if err == nil && !ok {
			// 0 also means "had no TTL"; only a missing key is an error.
			var n int64
			n, err = cl.Exists(ctx, key).Result()
			ok = n > 0
		}
	}
	if err != nil {
		return err
	}
	if !ok {
		return ErrNoKey
	}
	return nil
}

// Delete implements Browser.
func (c *Client) Delete(ctx context.Context, key string) error {
	if c.readOnly {
		return ErrReadOnly
	}
	n, err := c.client().Unlink(ctx, key).Result()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNoKey
	}
	return nil
}

// MaxTTL bounds TTLs typed in the UI (and keeps them far from overflow).
const MaxTTL = 100 * 365 * 24 * time.Hour

// ParseTTL parses a TTL as typed in the UI: a Go duration (90s, 15m, 2h),
// days (1d, 1d12h), or whole seconds. "0" means no expiry. TTLs below a
// millisecond (PEXPIRE's unit) or above MaxTTL are refused.
func ParseTTL(s string) (time.Duration, error) {
	in := strings.TrimSpace(strings.ToLower(s))
	if in == "" {
		return 0, errors.New("enter a TTL such as 30s, 15m, 2h or 1d (0 removes it)")
	}
	d, err := parseTTL(in)
	switch {
	case err != nil:
		return 0, err
	case d > 0 && d < time.Millisecond:
		return 0, fmt.Errorf("TTL %q is below a millisecond", in)
	case d > MaxTTL:
		return 0, fmt.Errorf("TTL %q is longer than 100 years", in)
	}
	return d, nil
}

func parseTTL(s string) (time.Duration, error) {
	const maxDays = int64(MaxTTL/(24*time.Hour)) + 1
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		if n < 0 {
			return 0, errors.New("the TTL must not be negative")
		}
		if n > maxDays*86400 {
			return MaxTTL + 1, nil
		}
		return time.Duration(n) * time.Second, nil
	}
	var days time.Duration
	if d, rest, ok := strings.Cut(s, "d"); ok {
		n, err := strconv.ParseInt(d, 10, 64)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("invalid TTL %q", s)
		}
		if n > maxDays {
			return MaxTTL + 1, nil
		}
		days = time.Duration(n) * 24 * time.Hour
		s = rest
		if s == "" {
			return days, nil
		}
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("invalid TTL %q: use e.g. 30s, 15m, 2h, 1d", s)
	}
	return days + d, nil
}
