//go:build integration

// Integration tests of the Activity and Info reads (Admin) against the
// seeded Redis, Valkey and cluster of testdata/docker-compose.yml. They
// change no server configuration and kill only clients they opened.

package redis

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// rawClient opens a plain go-redis client on addr (one node) named name,
// as some other application would.
func rawClient(t *testing.T, tg target, addr, name string) *goredis.Client {
	t.Helper()
	o := &goredis.Options{Addr: addr, ClientName: name, DialTimeout: 5 * time.Second}
	if tg.pw {
		o.Password = os.Getenv("LODE_TEST_PASSWORD")
	}
	c := goredis.NewClient(o)
	t.Cleanup(func() { _ = c.Close() })
	if err := c.Ping(context.Background()).Err(); err != nil {
		t.Fatal(err)
	}
	return c
}

// targetAddr is the address of a target's first node.
func targetAddr(tg target) string {
	s := strings.TrimPrefix(tg.url, "redis://")
	if _, rest, ok := strings.Cut(s, "@"); ok {
		s = rest
	}
	s, _, _ = strings.Cut(s, "/")
	return s
}

// seedLasting is a lower bound of the seeded keys without a TTL (the
// sessions and tokens that expire are gone after a while).
const seedLasting = 1500

func findClient(cs []ClientEntry, name string) (ClientEntry, bool) {
	for _, c := range cs {
		if c.Name == name {
			return c, true
		}
	}
	return ClientEntry{}, false
}

// Clients, slowlog and latency are lode's own reads: they work on
// read-only connections.
func TestIntegrationAdminActivity(t *testing.T) {
	for _, tg := range targets {
		t.Run(tg.name, func(t *testing.T) {
			cl := itOpen(t, tg, true)
			ctx := context.Background()
			name := fmt.Sprintf("lode-it-%d", time.Now().UnixNano())
			raw := rawClient(t, tg, targetAddr(tg), name)

			nodes, err := cl.Nodes(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if tg.cluster {
				if len(nodes) != 3 || nodes[0].Role != RoleMaster || nodes[0].Addr != "127.0.0.1:17000" {
					t.Fatalf("nodes: %+v", nodes)
				}
			} else if len(nodes) != 1 || nodes[0].Role != "" {
				t.Fatalf("nodes: %+v", nodes)
			}

			cs, err := cl.Clients(ctx, "")
			if err != nil {
				t.Fatal(err)
			}
			// lode's own connection that sent CLIENT LIST.
			i := slices.IndexFunc(cs, func(c ClientEntry) bool { return c.Name == ClientName && c.Cmd == "client|list" })
			if i < 0 {
				t.Fatalf("lode's own client is not listed: %+v", cs)
			}
			if own := cs[i]; own.Idle < 0 || own.Age < 0 || own.ID <= 0 || len(own.Fields) < 10 || own.User != "default" {
				t.Fatalf("lode's own client: %+v", own)
			}
			other, ok := findClient(cs, name)
			if !ok || other.Cmd != "ping" || other.Addr == "" || other.DB != 0 {
				t.Fatalf("the test's client: %+v", other)
			}
			if tg.cluster {
				nodesSeen := map[string]bool{}
				for _, c := range cs {
					nodesSeen[c.Node] = true
				}
				if len(nodesSeen) != 3 || other.Node != "127.0.0.1:17000" {
					t.Fatalf("merged clients from %v; test client on %q", nodesSeen, other.Node)
				}
				// One node only.
				one, err := cl.Clients(ctx, "127.0.0.1:17001")
				if err != nil {
					t.Fatal(err)
				}
				for _, c := range one {
					if c.Node != "127.0.0.1:17001" {
						t.Fatalf("client of another node: %+v", c)
					}
				}
				if _, ok := findClient(one, name); ok {
					t.Fatal("the test's client is not on 17001")
				}
				if _, err := cl.Clients(ctx, "127.0.0.1:1"); err == nil {
					t.Fatal("an unknown node did not fail")
				}
			} else if other.Node != "" {
				t.Fatalf("standalone node %q", other.Node)
			}

			// A slow read (safe: SORT … LIMIT returns one element) usually
			// lands in the slowlog (10 ms by default); the slowlog may
			// hold anything else too.
			for range 3 {
				_ = raw.Do(ctx, "sort", "big:list", "alpha", "limit", "0", "1").Err()
			}
			es, err := cl.SlowLog(ctx, "", DefaultSlowLog)
			if err != nil {
				t.Fatal(err)
			}
			for i, e := range es {
				if i > 0 && e.Time.After(es[i-1].Time) {
					t.Fatalf("slowlog not newest first: %v after %v", e.Time, es[i-1].Time)
				}
				if len(e.Args) == 0 || e.Duration <= 0 || e.Time.IsZero() || tg.cluster != (e.Node != "") {
					t.Fatalf("slowlog entry: %+v", e)
				}
			}
			found := false
			for _, e := range es {
				if strings.EqualFold(e.Args[0], "sort") && e.ClientName == name {
					found = e.ClientAddr == other.Addr && slices.Equal(e.Args[1:], []string{"big:list", "alpha", "limit", "0", "1"})
					if !found {
						t.Fatalf("slowlog entry of the test's SORT: %+v", e)
					}
					break
				}
			}
			t.Logf("%d slowlog entries; the test's SORT logged: %v", len(es), found)

			// The latency monitor is off by default: no events, no error.
			if _, err := cl.Latency(ctx, ""); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// KillClient closes a client the test opened; read-only connections
// refuse it.
func TestIntegrationAdminKillClient(t *testing.T) {
	for _, tg := range targets {
		t.Run(tg.name, func(t *testing.T) {
			ctx := context.Background()
			ro := itOpen(t, tg, true)
			cl := itOpen(t, tg, false)
			name := fmt.Sprintf("lode-it-kill-%d", time.Now().UnixNano())
			rawClient(t, tg, targetAddr(tg), name)
			cs, err := cl.Clients(ctx, "")
			if err != nil {
				t.Fatal(err)
			}
			victim, ok := findClient(cs, name)
			if !ok {
				t.Fatal("the test's client is not listed")
			}
			if err := ro.KillClient(ctx, victim.Node, victim.ID); !errors.Is(err, ErrReadOnly) {
				t.Fatalf("read-only kill: %v", err)
			}
			if err := cl.KillClient(ctx, victim.Node, victim.ID); err != nil {
				t.Fatal(err)
			}
			cs, err = cl.Clients(ctx, victim.Node)
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range cs {
				if c.ID == victim.ID {
					t.Fatalf("client %d still connected", victim.ID)
				}
			}
			if err := cl.KillClient(ctx, victim.Node, victim.ID); err == nil || err.Error() != fmt.Sprintf("client %d not found", victim.ID) {
				t.Fatalf("killing it again: %v", err)
			}
		})
	}
}

func TestIntegrationAdminInfo(t *testing.T) {
	for _, tg := range targets {
		t.Run(tg.name, func(t *testing.T) {
			cl := itOpen(t, tg, true)
			ctx := context.Background()
			in, err := cl.Info(ctx, "")
			if err != nil {
				t.Fatal(err)
			}
			if in.Version == "" || in.Role != RoleMaster || in.Uptime <= 0 || in.UsedMemory <= 0 || in.UsedMemoryHuman == "" ||
				in.MaxMemoryPolicy == "" || in.ConnectedClients < 1 || in.Hits < 0 || in.OpsPerSec < 0 || in.RDBStatus == "" {
				t.Fatalf("info: %+v", in)
			}
			if tg.name == "valkey" != strings.HasPrefix(in.Version, "valkey ") {
				t.Fatalf("version %q", in.Version)
			}
			keys := int64(0)
			for _, db := range in.Keyspace {
				if db.DB == 0 {
					keys = db.Keys
				}
			}
			if !tg.cluster {
				if in.Mode != "standalone" || in.Node != "" || in.Topology != nil || keys < seedLasting {
					t.Fatalf("standalone info: mode %q node %q topology %v keys %d", in.Mode, in.Node, in.Topology, keys)
				}
				return
			}
			if in.Mode != "cluster" || in.Node != "127.0.0.1:17000" || in.TopologyErr != nil || keys == 0 {
				t.Fatalf("cluster info: mode %q node %q keys %d err %v", in.Mode, in.Node, keys, in.TopologyErr)
			}
			slots := 0
			for _, n := range in.Topology {
				if n.Role != RoleMaster || n.Health != "online" || n.ID == "" {
					t.Fatalf("topology node: %+v", n)
				}
				for _, r := range n.Slots {
					slots += r.To - r.From + 1
				}
			}
			if len(in.Topology) != 3 || slots != 16384 || in.Topology[0].Addr != "127.0.0.1:17000" || in.Topology[0].Slots[0].From != 0 {
				t.Fatalf("topology: %+v", in.Topology)
			}
			// Every node, through the selector's addresses; the keys add
			// up to the seeded ones.
			nodes, err := cl.Nodes(ctx)
			if err != nil {
				t.Fatal(err)
			}
			total := int64(0)
			for _, n := range nodes {
				ni, err := cl.Info(ctx, n.Addr)
				if err != nil || ni.Node != n.Addr {
					t.Fatalf("%s: %+v %v", n.Addr, ni, err)
				}
				for _, db := range ni.Keyspace {
					total += db.Keys
				}
			}
			if total < seedLasting {
				t.Fatalf("%d keys over the nodes, want ≥ %d", total, seedLasting)
			}
			// CLUSTER NODES (the fallback before Redis 7) gives the same
			// topology.
			s, err := cl.client().Do(ctx, "cluster", "nodes").Text()
			if err != nil {
				t.Fatal(err)
			}
			if old := sortTopology(parseClusterNodes(s)); fmt.Sprint(old) != fmt.Sprint(in.Topology) {
				t.Fatalf("CLUSTER NODES:\n%v\nCLUSTER SHARDS:\n%v", old, in.Topology)
			}
		})
	}
}

// Big keys finds the seeded large values with SCAN and MEMORY USAGE —
// never KEYS — paced and on read-only connections.
func TestIntegrationAdminBigKeys(t *testing.T) {
	for _, tg := range targets {
		t.Run(tg.name, func(t *testing.T) {
			cl := itOpen(t, tg, true)
			ctx := context.Background()
			keysBefore := keysCalls(t, cl, "keys")
			reports := 0
			start := time.Now()
			rep, err := cl.BigKeys(ctx, BigKeysOptions{}, func(BigKeysReport) { reports++ })
			if err != nil {
				t.Fatal(err)
			}
			took := time.Since(start)
			if rep.Scanned < seedLasting || !rep.Complete || len(rep.Top) != DefaultBigKeysTop || reports < 2 {
				t.Fatalf("report: scanned %d complete %v top %d reports %d", rep.Scanned, rep.Complete, len(rep.Top), reports)
			}
			// Paced: about Scanned / 5,000 keys a second (the last batch
			// is not waited for).
			if min := time.Duration(float64(rep.Scanned-1500) / DefaultBigKeysRate * float64(time.Second)); took < min {
				t.Fatalf("%d keys in %s: not paced (≥ %s)", rep.Scanned, took, min)
			}
			var top []string
			for _, k := range rep.Top[:5] {
				top = append(top, k.Key)
			}
			for _, want := range []string{"big:list", "big:hash", "big:zset"} {
				if !slices.Contains(top, want) {
					t.Fatalf("%s not among the five largest: %v", want, rep.Top[:5])
				}
			}
			for _, k := range rep.Top {
				if k.Type == "" || k.Size <= 0 {
					t.Fatalf("top key: %+v", k)
				}
			}
			if got := keysCalls(t, cl, "keys"); got != keysBefore {
				t.Fatalf("KEYS was sent (%d → %d)", keysBefore, got)
			}
		})
	}
}

// Cancelling between batches keeps what was found and leaves no goroutine
// behind.
func TestIntegrationAdminBigKeysCancel(t *testing.T) {
	cl := itOpen(t, targets[0], true)
	ctx := context.Background()
	if err := cl.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	before := runtime.NumGoroutine()
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	rep, err := cl.BigKeys(cctx, BigKeysOptions{Rate: 100}, func(r BigKeysReport) {
		if r.Scanned > 0 {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) || rep.Scanned == 0 || rep.Scanned >= seedLasting || len(rep.Top) == 0 || rep.Complete {
		t.Fatalf("cancelled run: scanned %d top %d complete %v err %v", rep.Scanned, len(rep.Top), rep.Complete, err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > before {
		t.Fatalf("%d goroutines left behind", n-before)
	}
}
