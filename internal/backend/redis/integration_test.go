//go:build integration

// Integration tests against the seeded Redis, Valkey and cluster of
// testdata/docker-compose.yml (`make it`; tools/redisseed).

package redis

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

// Seeded shapes (tools/redisseed).
const (
	seedUsers  = 600
	seedKeys   = 2315 // without the JSON document (no module in compose)
	seedHash   = 12_000
	seedZSet   = 12_000
	seedList   = 50_000
	seedStream = 1_000
)

type target struct {
	name    string
	url     string
	cluster bool
	pw      bool
}

var targets = []target{
	{name: "redis", url: "redis://localhost:16379/0"},
	{name: "valkey", url: "redis://default@localhost:16380/0", pw: true},
	{name: "cluster", url: "redis://localhost:17000", cluster: true},
}

func itOpen(t *testing.T, tg target, readOnly bool) *Client {
	t.Helper()
	if os.Getenv("LODE_TEST_PASSWORD") == "" {
		t.Skip("LODE_TEST_PASSWORD not set (run via make it)")
	}
	c := &config.Connection{Name: tg.name, Type: config.TypeRedis, URL: tg.url, Valid: true}
	if tg.cluster {
		c.Mode = config.ModeCluster
	}
	var pw secret.Value
	if tg.pw {
		pw = secret.New(os.Getenv("LODE_TEST_PASSWORD"))
	}
	cl, err := Open(c, Options{Password: pw, Timeout: 5 * time.Second, ReadOnly: readOnly})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cl.Close() })
	return cl
}

// keysCalls sums cmdstat_keys calls over the nodes (INFO commandstats).
func keysCalls(t *testing.T, cl *Client, cmd string) int {
	t.Helper()
	ctx := context.Background()
	re := regexp.MustCompile(`cmdstat_` + cmd + `:calls=(\d+)`)
	total := 0
	var mu sync.Mutex
	count := func(info string) {
		if m := re.FindStringSubmatch(info); m != nil {
			n, _ := strconv.Atoi(m[1])
			mu.Lock()
			total += n
			mu.Unlock()
		}
	}
	if cc, ok := cl.client().(*goredis.ClusterClient); ok {
		err := cc.ForEachMaster(ctx, func(ctx context.Context, n *goredis.Client) error {
			info, err := n.Info(ctx, "commandstats").Result()
			count(info)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return total
	}
	info, err := cl.client().Info(ctx, "commandstats").Result()
	if err != nil {
		t.Fatal(err)
	}
	count(info)
	return total
}

func TestIntegrationBrowse(t *testing.T) {
	for _, tg := range targets {
		t.Run(tg.name, func(t *testing.T) {
			cl := itOpen(t, tg, false)
			ctx := context.Background()
			keysBefore := keysCalls(t, cl, "keys")

			// A full scan pages (COUNT 500) and, in cluster mode, merges
			// every master.
			var cur ScanCursor
			seen := map[string]bool{}
			steps := 0
			for !cur.Done() {
				keys, next, err := cl.Scan(ctx, cur, "*", 500)
				if err != nil {
					t.Fatal(err)
				}
				for _, k := range keys {
					seen[k] = true
				}
				cur = next
				steps++
			}
			if len(seen) < seedKeys || steps < 2 {
				t.Fatalf("scanned %d keys in %d steps", len(seen), steps)
			}
			if tg.cluster && len(cur.next) != 3 {
				t.Fatalf("cluster scan visited %d masters", len(cur.next))
			}
			users := 0
			for k := range seen {
				if strings.HasPrefix(k, "user:") && strings.HasSuffix(k, ":session") {
					users++
				}
			}
			if users != seedUsers {
				t.Fatalf("%d user sessions, want %d", users, seedUsers)
			}
			// MATCH is applied by the server.
			keys, _, err := cl.Scan(ctx, ScanCursor{}, "order:*", 5000)
			if err != nil || len(keys) == 0 {
				t.Fatalf("MATCH order:*: %d keys, %v", len(keys), err)
			}
			for _, k := range keys {
				if !strings.HasPrefix(k, "order:") {
					t.Fatalf("MATCH returned %q", k)
				}
			}

			// TYPE, PTTL and MEMORY USAGE in one pipeline, across slots.
			ms, err := cl.Meta(ctx, []string{"big:hash", "session:token:1", "user:1:session", "events:orders", "nope"})
			if err != nil {
				t.Fatal(err)
			}
			if ms[0].Type != TypeHash || ms[0].Size <= 0 || ms[0].TTL != NoTTL {
				t.Errorf("big:hash meta: %+v", ms[0])
			}
			if ms[1].TTL <= 0 || ms[1].Size <= 0 {
				t.Errorf("token meta: %+v", ms[1])
			}
			if ms[3].Type != TypeStream || !ms[4].Gone() {
				t.Errorf("meta: %+v %+v", ms[3], ms[4])
			}

			// Paging through every type.
			readAllPages := func(key string) (Value, int) {
				t.Helper()
				var first Value
				page := ValuePage{}
				seen := map[string]bool{}
				n := 0
				for i := 0; !page.Done; i++ {
					if i > 1000 {
						t.Fatalf("%s: paging does not end", key)
					}
					v, next, err := cl.Value(ctx, key, page)
					if err != nil {
						t.Fatalf("%s: %v", key, err)
					}
					if i == 0 {
						first = v
					}
					for _, it := range v.Items {
						id := it.Field
						if v.Type == TypeList {
							id = strconv.FormatInt(it.Index, 10)
						}
						if !seen[id] {
							seen[id] = true
							n++
						}
					}
					page = next
				}
				return first, n
			}
			if v, n := readAllPages("big:hash"); v.Total != seedHash || n != seedHash {
				t.Errorf("big:hash: total %d, read %d", v.Total, n)
			}
			if v, n := readAllPages("big:zset"); v.Total != seedZSet || n != seedZSet || v.Items[1].Score != 0.25 {
				t.Errorf("big:zset: total %d, read %d", v.Total, n)
			}
			v, next, err := cl.Value(ctx, "big:list", ValuePage{})
			if err != nil || v.Total != seedList || len(v.Items) != DefaultPage || next.Offset != DefaultPage || string(v.Items[5].Value) != "item-00005" {
				t.Errorf("big:list: %+v next %+v err %v", v.Total, next, err)
			}
			if v, n := readAllPages("tags:popular"); v.Type != TypeSet || n != 7 {
				t.Errorf("set: %d", n)
			}
			v, n := readAllPages("events:orders")
			if v.Total != seedStream || n != seedStream || v.Items[0].Field != "1764500000000-1000" {
				t.Errorf("stream: total %d, read %d, first %q", v.Total, n, v.Items[0].Field)
			}
			if len(v.Groups) != 1 || v.Groups[0].Name != "lode-seed-workers" || v.Groups[0].Pending != 60 || v.Groups[0].Lag != 900 {
				t.Errorf("groups: %+v (%v)", v.Groups, v.GroupsErr)
			}
			v, _, err = cl.Value(ctx, "blob:binary", ValuePage{})
			if err != nil || v.Bytes[0] != 0 || v.Total != 13 {
				t.Errorf("binary: %q %v", v.Bytes, err)
			}

			// Acceptance (SPEC §11): browsing never sent KEYS.
			if after := keysCalls(t, cl, "keys"); after != keysBefore {
				t.Fatalf("KEYS was called %d times while browsing", after-keysBefore)
			}
		})
	}
}

func TestIntegrationTTLDeleteSelect(t *testing.T) {
	for _, tg := range targets {
		t.Run(tg.name, func(t *testing.T) {
			cl := itOpen(t, tg, false)
			ctx := context.Background()
			key := fmt.Sprintf("lode-it:tmp:%d", time.Now().UnixNano())
			if err := cl.client().Set(ctx, key, "v", 0).Err(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { cl.client().Del(context.Background(), key) })
			if err := cl.SetTTL(ctx, key, time.Hour); err != nil {
				t.Fatal(err)
			}
			if ttl := cl.client().TTL(ctx, key).Val(); ttl < 59*time.Minute {
				t.Fatalf("ttl = %v", ttl)
			}
			if err := cl.SetTTL(ctx, key, 0); err != nil {
				t.Fatal(err)
			}
			if ttl := cl.client().TTL(ctx, key).Val(); ttl != -1 {
				t.Fatalf("persist: ttl = %v", ttl)
			}
			if err := cl.Delete(ctx, key); err != nil {
				t.Fatal(err)
			}
			if err := cl.Delete(ctx, key); !errors.Is(err, ErrNoKey) {
				t.Fatalf("second delete: %v", err)
			}
			if tg.cluster {
				if err := cl.SelectDB(ctx, 1); !errors.Is(err, ErrCluster) {
					t.Fatalf("SelectDB in cluster mode: %v", err)
				}
				return
			}
			if err := cl.SelectDB(ctx, 2); err != nil {
				t.Fatal(err)
			}
			if r, err := cl.Exec(ctx, []string{"SET", key, "db2"}); err != nil || r.Kind != ReplyStatus {
				t.Fatalf("SET in db2: %+v %v", r, err)
			}
			t.Cleanup(func() { _, _ = cl.Exec(context.Background(), []string{"DEL", key}) })
			if err := cl.SelectDB(ctx, 0); err != nil {
				t.Fatal(err)
			}
			if r, _ := cl.Exec(ctx, []string{"GET", key}); r.Kind != ReplyNil {
				t.Fatalf("db0 sees the db2 key: %+v", r)
			}
			if err := cl.SelectDB(ctx, 99); err == nil {
				t.Fatal("SELECT 99 accepted")
			}
			if cl.DB() != 0 {
				t.Fatalf("a failed switch changed the DB to %d", cl.DB())
			}
		})
	}
}

// Acceptance (SPEC §11): on a read-only connection SET, DEL and FLUSHDB
// are refused before they reach the server.
func TestIntegrationReadOnlyConsole(t *testing.T) {
	for _, tg := range targets {
		t.Run(tg.name, func(t *testing.T) {
			cl := itOpen(t, tg, true)
			ctx := context.Background()
			before := map[string]int{}
			for _, c := range []string{"set", "del", "flushdb", "script|flush", "config|get"} {
				before[c] = keysCalls(t, cl, c)
			}
			for _, line := range []string{"SET counter:views 0", "DEL counter:views", "FLUSHDB", "SCRIPT FLUSH", "CONFIG GET maxmemory", "EVAL 'return 1' 0", "CLIENT KILL ID 1"} {
				args, _ := SplitArgs(line)
				p, err := cl.Check(ctx, args)
				if err != nil || p.Kind != PlanReadOnly {
					t.Errorf("%s: %+v %v", line, p, err)
				}
				if _, err := cl.Exec(ctx, args); !errors.Is(err, ErrReadOnly) {
					t.Errorf("Exec(%s): %v", line, err)
				}
			}
			for c, n := range before {
				if after := keysCalls(t, cl, c); after != n {
					t.Errorf("%s reached the server (%d calls)", c, after-n)
				}
			}
			// Reads run; container commands are checked per subcommand.
			for _, line := range []string{"GET counter:views", "HGETALL user:1:session", "XINFO GROUPS events:orders", "PUBLISH lode-it:nobody x", "TTL session:token:1"} {
				args, _ := SplitArgs(line)
				p, err := cl.Check(ctx, args)
				if err != nil || p.Kind != PlanRun {
					t.Errorf("%s: %+v %v", line, p, err)
					continue
				}
				r, err := cl.Exec(ctx, args)
				if err != nil || r.Kind == ReplyError {
					t.Errorf("%s: %+v %v", line, r, err)
				}
			}
			f, err := cl.Flags(ctx, []string{"config", "set"})
			if err != nil || f.Name != "config|set" || !f.Has("admin") {
				t.Errorf("CONFIG SET flags: %+v %v", f, err)
			}
			r, err := cl.Exec(ctx, []string{"HGETALL", "user:1:session"})
			if err != nil || r.Kind != ReplyMap || len(r.Elems) != 10 {
				t.Errorf("HGETALL (RESP3 map): %+v %v", r, err)
			}
			r, err = cl.Exec(ctx, []string{"ZSCORE", "big:zset", "member:00001"})
			if err != nil || r.Kind != ReplyDouble || r.Float != 0.25 {
				t.Errorf("ZSCORE (RESP3 double): %+v %v", r, err)
			}
		})
	}
}

func TestIntegrationPubSub(t *testing.T) {
	for _, tg := range targets {
		t.Run(tg.name, func(t *testing.T) {
			cl := itOpen(t, tg, false)
			pub := itOpen(t, tg, false)
			channel := fmt.Sprintf("lode-it:%d", time.Now().UnixNano())
			kinds := []struct {
				kind    SubKind
				sub     string
				publish string
			}{
				{SubChannels, channel, "PUBLISH"},
				{SubPatterns, channel[:8] + "*", "PUBLISH"},
				{SubShard, channel, "SPUBLISH"},
			}
			for _, k := range kinds {
				ctx, cancel := context.WithCancel(context.Background())
				ch, err := cl.Subscribe(ctx, k.kind, []string{k.sub})
				if err != nil {
					cancel()
					t.Fatalf("%v: %v", k.kind, err)
				}
				if r, err := pub.Exec(context.Background(), []string{k.publish, channel, "hello"}); err != nil || r.Kind != ReplyInt {
					cancel()
					t.Fatalf("%s: %+v %v", k.publish, r, err)
				}
				select {
				case m := <-ch:
					if m.Channel != channel || string(m.Payload) != "hello" {
						t.Errorf("%v: %+v", k.kind, m)
					}
				case <-time.After(5 * time.Second):
					t.Errorf("%v: no message", k.kind)
				}
				cancel()
				select {
				case _, ok := <-ch:
					for ok {
						_, ok = <-ch
					}
				case <-time.After(5 * time.Second):
					t.Fatalf("%v: the channel did not close after cancel", k.kind)
				}
			}
		})
	}
}

// Review finding: keyless commands ran on one random master in cluster
// mode (FLUSHDB flushed a third of the keys, DBSIZE varied).
func TestIntegrationClusterFanOut(t *testing.T) {
	cl := itOpen(t, targets[2], false)
	ctx := context.Background()
	p, err := cl.Check(ctx, []string{"FLUSHDB"})
	if err != nil || p.Kind != PlanConfirm || !p.AllNodes {
		t.Fatalf("FLUSHDB plan: %+v %v", p, err)
	}
	if p, _ := cl.Check(ctx, []string{"GET", "views"}); p.AllNodes {
		t.Fatalf("GET fans out: %+v", p)
	}
	for range 3 {
		r, err := cl.Exec(ctx, []string{"DBSIZE"})
		if err != nil || r.Kind != ReplyInt || r.Int < seedKeys {
			t.Fatalf("DBSIZE over the masters: %+v %v", r, err)
		}
	}
	// A reply that cannot be merged comes back per node.
	r, err := cl.Exec(ctx, []string{"INFO", "keyspace"})
	if err != nil || r.Kind != ReplyMap || len(r.Elems) != 6 {
		t.Fatalf("INFO per node: %+v %v", r, err)
	}
}

// Completion: COMMAND's names, subcommands and key positions, and the
// bounded prefix search of keys (SCAN MATCH, never KEYS) on each server.
func TestIntegrationCompletion(t *testing.T) {
	for _, tg := range targets {
		t.Run(tg.name, func(t *testing.T) {
			cl := itOpen(t, tg, true)
			ctx := context.Background()
			keysBefore := keysCalls(t, cl, "keys")

			specs, err := cl.Commands(ctx)
			if err != nil {
				t.Fatal(err)
			}
			byName := map[string]CommandSpec{}
			for _, s := range specs {
				byName[s.Name] = s
			}
			if s := byName["HGETALL"]; s.FirstKey != 1 || s.LastKey != 1 || s.KeyStep != 1 {
				t.Errorf("HGETALL: %+v", s)
			}
			if s := byName["MSET"]; s.FirstKey != 1 || s.LastKey != -1 || s.KeyStep != 2 {
				t.Errorf("MSET: %+v", s)
			}
			// OBJECT ENCODING's key is its own spec's (the subcommand counts
			// as argument 1).
			var enc *CommandSpec
			for i, s := range byName["OBJECT"].Subcommands {
				if s.Name == "ENCODING" {
					enc = &byName["OBJECT"].Subcommands[i]
				}
			}
			if enc == nil || enc.FirstKey != 2 {
				t.Errorf("OBJECT ENCODING: %+v", byName["OBJECT"].Subcommands)
			}

			// user:12 and user:120–129, three keys each.
			keys, complete, err := KeysWithPrefix(ctx, cl, "user:12")
			if err != nil {
				t.Fatal(err)
			}
			if !complete || len(keys) != 33 || keys[0] != "user:120:cart" || keys[32] != "user:12:session" {
				t.Errorf("user:12: complete %v, %d keys %v", complete, len(keys), keys)
			}
			// Glob characters in the prefix match themselves.
			if keys, _, err := KeysWithPrefix(ctx, cl, "user:1?"); err != nil || len(keys) != 0 {
				t.Errorf("user:1?: %v %v", keys, err)
			}
			// A broad prefix stops early.
			keys, complete, err = KeysWithPrefix(ctx, cl, "user:")
			if err != nil || complete || len(keys) < PrefixMax {
				t.Errorf("user: complete %v, %d keys, %v", complete, len(keys), err)
			}
			if after := keysCalls(t, cl, "keys"); after != keysBefore {
				t.Errorf("KEYS ran %d times", after-keysBefore)
			}
		})
	}
}
