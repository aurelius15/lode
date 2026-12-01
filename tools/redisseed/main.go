// Command redisseed loads lode's Redis sample data (SPEC §9) into a Redis
// or Valkey server, standalone or cluster: `make seed` runs it for the
// compose services. Keys of every type, large ones (a 12,000-field hash
// and zset, a 50,000-element list), a stream with a consumer group, keys
// with TTLs and enough keys under ":" prefixes for the tree view; a JSON
// document when a JSON module is loaded (skipped otherwise).
//
// It is idempotent: every key it owns is removed and written again, so
// changes made while trying lode (TTLs, deletes) are undone.
//
//	go run ./tools/redisseed -url redis://localhost:16379/0
//	go run ./tools/redisseed -url redis://default@localhost:16380/0 -password-env LODE_TEST_PASSWORD
//	go run ./tools/redisseed -url redis://localhost:17000 -cluster
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// Seeded shapes; the integration tests assert them.
const (
	Users      = 600    // user:<n>:session (hash), :cart (string), :feed (zset)
	Orders     = 300    // order:<n> (string JSON)
	Tokens     = 200    // session:token:<n> (strings with TTLs)
	BigHash    = 12_000 // fields of big:hash
	BigZSet    = 12_000 // members of big:zset
	BigList    = 50_000 // elements of big:list
	BigSet     = 5_000  // members of big:set
	Stream     = 1_000  // entries of events:orders
	StreamRead = 100    // entries the group read
	StreamAck  = 40     // of which acknowledged
	Group      = "lode-seed-workers"
)

// StreamID returns the ID of the i-th seeded stream entry.
func StreamID(i int) string { return fmt.Sprintf("1764500000000-%d", i) }

func main() {
	url := flag.String("url", "redis://localhost:16379/0", "server URL (seed node in cluster mode)")
	cluster := flag.Bool("cluster", false, "the URL is a cluster seed node")
	pwEnv := flag.String("password-env", "", "read the password from this environment variable")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	err := run(ctx, *url, *cluster, *pwEnv)
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, "redisseed:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, url string, cluster bool, pwEnv string) error {
	opts, err := goredis.ParseURL(url)
	if err != nil {
		return fmt.Errorf("invalid url")
	}
	if pwEnv != "" {
		opts.Password = os.Getenv(pwEnv)
	}
	var c goredis.UniversalClient
	if cluster {
		c = goredis.NewClusterClient(&goredis.ClusterOptions{Addrs: []string{opts.Addr}, Username: opts.Username, Password: opts.Password})
	} else {
		c = goredis.NewClient(opts)
	}
	defer c.Close()
	if err := c.Ping(ctx).Err(); err != nil {
		return err
	}
	start := time.Now()
	keys := ownedKeys()
	if err := batch(ctx, c, keys, func(p goredis.Pipeliner, k string) { p.Unlink(ctx, k) }); err != nil {
		return fmt.Errorf("remove old keys: %w", err)
	}
	if err := seed(ctx, c); err != nil {
		return err
	}
	written, json := len(keys), "with a JSON document"
	if err := c.Do(ctx, "JSON.SET", "json:doc", "$", `{"name":"lode","tags":["tui","redis"],"stars":42,"nested":{"ok":true}}`).Err(); err != nil {
		if !strings.Contains(strings.ToLower(err.Error()), "unknown command") {
			return fmt.Errorf("JSON.SET: %w", err)
		}
		written, json = written-1, "no JSON module: json:doc skipped"
	}
	fmt.Printf("redisseed: %s: %d keys in %s (%s)\n", opts.Addr, written, time.Since(start).Round(time.Millisecond), json)
	return nil
}

// ownedKeys lists every key the seed writes, so a re-run removes them
// first.
func ownedKeys() []string {
	keys := []string{
		"big:hash", "big:zset", "big:list", "big:set", "events:orders", "queue:jobs", "tags:popular",
		"counter:views", "blob:binary", "text:multiline", "json:doc", "geo:cities", "hll:visitors",
		"empty:stream", "escape:\x1b[2Jclear", "unicode:ключ:🔑",
	}
	for i := 1; i <= Users; i++ {
		keys = append(keys, fmt.Sprintf("user:%d:session", i), fmt.Sprintf("user:%d:cart", i), fmt.Sprintf("user:%d:feed", i))
	}
	for i := 1; i <= Orders; i++ {
		keys = append(keys, fmt.Sprintf("order:%d", i))
	}
	for i := 1; i <= Tokens; i++ {
		keys = append(keys, fmt.Sprintf("session:token:%d", i))
	}
	return keys
}

// batch runs fn for each item in pipelines of 500 commands (go-redis
// splits them by slot in cluster mode).
func batch[T any](ctx context.Context, c goredis.UniversalClient, items []T, fn func(p goredis.Pipeliner, item T)) error {
	for i := 0; i < len(items); i += 500 {
		p := c.Pipeline()
		for _, it := range items[i:min(i+500, len(items))] {
			fn(p, it)
		}
		if _, err := p.Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}

func ints(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i + 1
	}
	return out
}

func seed(ctx context.Context, c goredis.UniversalClient) error {
	devices := []string{"ios", "android", "web"}
	if err := batch(ctx, c, ints(Users), func(p goredis.Pipeliner, i int) {
		s := fmt.Sprintf("user:%d:session", i)
		p.HSet(ctx, s, "user_id", i, "created", time.Date(2026, 11, 30, 17, 0, 0, 0, time.UTC).Add(time.Duration(i)*time.Minute).Format(time.RFC3339),
			"device", devices[i%3], "ip", fmt.Sprintf("10.0.%d.%d", i/250, i%250), "plan", []string{"free", "pro"}[i%2])
		if i%3 != 0 {
			p.Expire(ctx, s, time.Duration(30+i%90)*time.Minute)
		}
		p.Set(ctx, fmt.Sprintf("user:%d:cart", i), fmt.Sprintf(`{"user":%d,"items":[{"sku":"sku-%d","qty":%d}],"total":%d.%02d}`, i, i%37, 1+i%3, 10+i%90, i%100), 0)
		feed := fmt.Sprintf("user:%d:feed", i)
		for j := range 10 {
			p.ZAdd(ctx, feed, goredis.Z{Score: float64(1764500000 + j*60), Member: fmt.Sprintf("post:%d", i*10+j)})
		}
	}); err != nil {
		return fmt.Errorf("users: %w", err)
	}
	states := []string{"created", "paid", "shipped", "refunded"}
	if err := batch(ctx, c, ints(Orders), func(p goredis.Pipeliner, i int) {
		ttl := time.Duration(0)
		if i%5 == 0 {
			ttl = 7 * 24 * time.Hour
		}
		p.Set(ctx, fmt.Sprintf("order:%d", i), fmt.Sprintf(`{"order":%d,"state":%q,"amount":%d.%02d}`, 88000+i, states[i%4], 10+i%200, i%100), ttl)
	}); err != nil {
		return fmt.Errorf("orders: %w", err)
	}
	if err := batch(ctx, c, ints(Tokens), func(p goredis.Pipeliner, i int) {
		p.Set(ctx, fmt.Sprintf("session:token:%d", i), fmt.Sprintf("%016x", uint64(i)*0x9e3779b97f4a7c15), time.Duration(30+i)*time.Minute)
	}); err != nil {
		return fmt.Errorf("tokens: %w", err)
	}

	// Large values, written in chunks.
	if err := chunks(BigHash, func(from, to int) error {
		args := make([]any, 0, 2*(to-from))
		for i := from; i < to; i++ {
			args = append(args, fmt.Sprintf("field:%05d", i), fmt.Sprintf(`{"n":%d}`, i))
		}
		return c.HSet(ctx, "big:hash", args...).Err()
	}); err != nil {
		return fmt.Errorf("big:hash: %w", err)
	}
	if err := chunks(BigZSet, func(from, to int) error {
		zs := make([]goredis.Z, 0, to-from)
		for i := from; i < to; i++ {
			zs = append(zs, goredis.Z{Score: float64(i) / 4, Member: fmt.Sprintf("member:%05d", i)})
		}
		return c.ZAdd(ctx, "big:zset", zs...).Err()
	}); err != nil {
		return fmt.Errorf("big:zset: %w", err)
	}
	if err := chunks(BigList, func(from, to int) error {
		vs := make([]any, 0, to-from)
		for i := from; i < to; i++ {
			vs = append(vs, fmt.Sprintf("item-%05d", i))
		}
		return c.RPush(ctx, "big:list", vs...).Err()
	}); err != nil {
		return fmt.Errorf("big:list: %w", err)
	}
	if err := chunks(BigSet, func(from, to int) error {
		vs := make([]any, 0, to-from)
		for i := from; i < to; i++ {
			vs = append(vs, fmt.Sprintf("m%05d", i))
		}
		return c.SAdd(ctx, "big:set", vs...).Err()
	}); err != nil {
		return fmt.Errorf("big:set: %w", err)
	}

	// The stream and its consumer group: StreamRead entries delivered,
	// StreamAck of them acknowledged.
	if err := chunks(Stream, func(from, to int) error {
		p := c.Pipeline()
		for i := from; i < to; i++ {
			p.XAdd(ctx, &goredis.XAddArgs{Stream: "events:orders", ID: StreamID(i + 1),
				Values: []any{"type", states[i%4], "order", 88000 + i, "amount", fmt.Sprintf("%d.%02d", 10+i%200, i%100)}})
		}
		_, err := p.Exec(ctx)
		return err
	}); err != nil {
		return fmt.Errorf("events:orders: %w", err)
	}
	if err := c.XGroupCreate(ctx, "events:orders", Group, "0").Err(); err != nil {
		return fmt.Errorf("group: %w", err)
	}
	read, err := c.XReadGroup(ctx, &goredis.XReadGroupArgs{Group: Group, Consumer: "worker-1", Streams: []string{"events:orders", ">"}, Count: StreamRead}).Result()
	if err != nil {
		return fmt.Errorf("read group: %w", err)
	}
	var ack []string
	for _, m := range read[0].Messages[:StreamAck] {
		ack = append(ack, m.ID)
	}
	if err := c.XAck(ctx, "events:orders", Group, ack...).Err(); err != nil {
		return fmt.Errorf("ack: %w", err)
	}
	if err := c.XGroupCreateMkStream(ctx, "empty:stream", "idle", "$").Err(); err != nil {
		return fmt.Errorf("empty:stream: %w", err)
	}

	// Small values of the remaining shapes.
	p := c.Pipeline()
	for i := range 250 {
		p.RPush(ctx, "queue:jobs", fmt.Sprintf(`{"job":%d,"kind":"email"}`, i))
	}
	p.SAdd(ctx, "tags:popular", "go", "redis", "valkey", "kafka", "postgres", "mysql", "tui")
	p.Set(ctx, "counter:views", 1024, 0)
	p.Set(ctx, "blob:binary", []byte{0x00, 0x01, 0x02, 0xfe, 0xff, 'l', 'o', 'd', 'e', 0x1b, '[', '2', 'J'}, 0)
	p.Set(ctx, "text:multiline", "line one\n\tindented line two\nline three", time.Hour)
	p.GeoAdd(ctx, "geo:cities",
		&goredis.GeoLocation{Name: "berlin", Longitude: 13.405, Latitude: 52.52},
		&goredis.GeoLocation{Name: "lisbon", Longitude: -9.139, Latitude: 38.722})
	p.PFAdd(ctx, "hll:visitors", "a", "b", "c", "d")
	p.Set(ctx, "escape:\x1b[2Jclear", "a key whose name holds an ANSI escape", 0)
	p.Set(ctx, "unicode:ключ:🔑", "unicode key name", 0)
	if _, err := p.Exec(ctx); err != nil {
		return fmt.Errorf("small values: %w", err)
	}
	return nil
}

// chunks calls fn for [from, to) ranges of 1,000 covering n.
func chunks(n int, fn func(from, to int) error) error {
	for i := 0; i < n; i += 1000 {
		if err := fn(i, min(i+1000, n)); err != nil {
			return err
		}
	}
	return nil
}
