package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/exp/golden"
	"github.com/charmbracelet/x/exp/teatest"
	"github.com/muesli/termenv"

	"github.com/aurelius15/lode/internal/backend/redis"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/tui/redisws"
)

// adminState is the deterministic Activity / Info data of adminFake, and
// what the tabs asked of it.
type adminState struct {
	mu       sync.Mutex
	cluster  bool
	readOnly bool
	clients  []redis.ClientEntry
	errs     map[string]error // by method
	calls    map[string]int
	nodesArg []string // the node argument of Clients
	kills    []string // node/id
	// bigBlock makes BigKeys wait for its context after the first report.
	bigBlock     bool
	bigCancelled bool
}

func newAdminState() *adminState {
	return &adminState{errs: map[string]error{}, calls: map[string]int{}}
}

func (s *adminState) call(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls[name]++
	return s.errs[name]
}

func (s *adminState) setErr(name string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.errs[name] = err
}

func (s *adminState) count(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[name]
}

// adminFake is the real backend on miniredis with the Admin methods
// (which miniredis cannot answer) replaced by fixed data.
type adminFake struct {
	redis.Redis
	st *adminState
}

// adminOpener opens adminFakes; cluster connections get three masters and
// a replica.
func adminOpener(s *miniredis.Miniredis, st *adminState) redisws.OpenFunc {
	return func(ctx context.Context, c config.Connection, timeout time.Duration) (redis.Redis, error) {
		b, err := miniOpener(s)(ctx, c, timeout)
		if err != nil {
			return nil, err
		}
		st.mu.Lock()
		st.cluster, st.readOnly = c.IsCluster(), c.IsReadOnly()
		if st.clients == nil {
			st.clients = fakeClients(st.cluster)
		}
		st.mu.Unlock()
		return adminFake{Redis: b, st: st}, nil
	}
}

var fakeNodes = []redis.Node{
	{Addr: "127.0.0.1:7000", Role: redis.RoleMaster},
	{Addr: "127.0.0.1:7001", Role: redis.RoleMaster},
	{Addr: "127.0.0.1:7002", Role: redis.RoleMaster},
	{Addr: "127.0.0.1:7003", Role: redis.RoleReplica},
}

// fakeClient builds a CLIENT LIST entry with its fields in Redis 7.4's
// order.
func fakeClient(node string, id int64, addr, name, lib, ver string, db int, age, idle time.Duration, cmd string) redis.ClientEntry {
	c := redis.ClientEntry{Node: node, ID: id, Addr: addr, LAddr: "10.0.4.2:6379", Name: name, LibName: lib, LibVer: ver,
		User: "default", Cmd: cmd, Flags: "N", DB: db, Age: age, Idle: idle}
	secs := func(d time.Duration) string { return fmt.Sprint(int64(d / time.Second)) }
	for _, f := range [][2]string{
		{"id", fmt.Sprint(id)}, {"addr", addr}, {"laddr", c.LAddr}, {"fd", "12"}, {"name", name},
		{"age", secs(age)}, {"idle", secs(idle)}, {"flags", "N"}, {"db", fmt.Sprint(db)}, {"sub", "0"}, {"psub", "0"},
		{"multi", "-1"}, {"watch", "0"}, {"qbuf", "0"}, {"obl", "0"}, {"oll", "0"}, {"omem", "0"}, {"tot-mem", "22400"},
		{"events", "r"}, {"cmd", cmd}, {"user", "default"}, {"redir", "-1"}, {"resp", "3"}, {"lib-name", lib}, {"lib-ver", ver},
	} {
		c.Fields = append(c.Fields, redis.Field{Name: f[0], Value: f[1]})
	}
	return c
}

func fakeClients(cluster bool) []redis.ClientEntry {
	n := func(i int) string {
		if !cluster {
			return ""
		}
		return fakeNodes[i].Addr
	}
	return []redis.ClientEntry{
		fakeClient(n(0), 12530, "10.0.4.5:40592", "lode", "go-redis(,go1.25.4)", "9.24.1", 0, 7*time.Second, 0, "client|list"),
		fakeClient(n(0), 7, "10.0.4.17:51522", "worker-1", "redis-py", "5.0.1", 0, time.Hour, 2*time.Second, "blpop"),
		fakeClient(n(1), 8, "10.0.4.17:51523", "worker-2", "redis-py", "5.0.1", 0, time.Hour, time.Second, "hgetall"),
		fakeClient(n(1), 42, "10.0.4.30:41210", "", "", "", 3, 50*time.Hour, 125*time.Second, "get"),
		fakeClient(n(2), 99, "10.0.4.31:41999", "cron", "jedis", "5.1.0", 0, 90*time.Minute, 15*time.Minute, "set"),
	}
}

// byNode keeps the entries of node ("" keeps all).
func byNode[T any](xs []T, node string, of func(T) string) []T {
	if node == "" {
		return xs
	}
	var out []T
	for _, x := range xs {
		if of(x) == node {
			out = append(out, x)
		}
	}
	return out
}

func (f adminFake) Nodes(context.Context) ([]redis.Node, error) {
	if err := f.st.call("Nodes"); err != nil {
		return nil, err
	}
	if !f.st.cluster {
		return []redis.Node{{Addr: "localhost:6379"}}, nil
	}
	return fakeNodes, nil
}

func (f adminFake) Clients(_ context.Context, node string) ([]redis.ClientEntry, error) {
	err := f.st.call("Clients")
	f.st.mu.Lock()
	defer f.st.mu.Unlock()
	f.st.nodesArg = append(f.st.nodesArg, node)
	if err != nil {
		return nil, err
	}
	return byNode(append([]redis.ClientEntry(nil), f.st.clients...), node, func(c redis.ClientEntry) string { return c.Node }), nil
}

func (f adminFake) SlowLog(_ context.Context, node string, n int) ([]redis.SlowEntry, error) {
	if err := f.st.call("SlowLog"); err != nil {
		return nil, err
	}
	nd := func(i int) string {
		if !f.st.cluster {
			return ""
		}
		return fakeNodes[i].Addr
	}
	now := fixedNow()
	es := []redis.SlowEntry{
		{Node: nd(0), ID: 12, Time: now.Add(-3 * time.Minute), Duration: 15230 * time.Microsecond,
			Args: []string{"HGETALL", "big:hash"}, ClientAddr: "10.0.4.17:51522", ClientName: "worker-1"},
		{Node: nd(1), ID: 11, Time: now.Add(-22*time.Minute - 41*time.Second), Duration: 120500 * time.Microsecond,
			Args: []string{"SORT", "big:list", "ALPHA", "LIMIT", "0", "10"}, ClientAddr: "10.0.4.30:41210"},
		{Node: nd(0), ID: 10, Time: now.Add(-19*time.Hour - 14*time.Minute), Duration: 1034 * time.Millisecond,
			Args: []string{"EVAL", "local n = 0\nfor i = 1, 1e6 do n = n + i end\nreturn n", "0"}, ClientAddr: "10.0.4.31:41999", ClientName: "cron"},
	}
	return byNode(es, node, func(e redis.SlowEntry) string { return e.Node }), nil
}

func (f adminFake) Latency(_ context.Context, node string) ([]redis.LatencyEvent, error) {
	if err := f.st.call("Latency"); err != nil {
		return nil, err
	}
	now := fixedNow()
	return []redis.LatencyEvent{
		{Event: "command", Time: now.Add(-4*time.Minute - 51*time.Second), Latest: 250 * time.Millisecond, Max: 1020 * time.Millisecond},
		{Event: "fork", Time: now.Add(-84 * time.Minute), Latest: 12 * time.Millisecond, Max: 40 * time.Millisecond},
	}, nil
}

func (f adminFake) KillClient(_ context.Context, node string, id int64) error {
	if err := f.st.call("KillClient"); err != nil {
		return err
	}
	f.st.mu.Lock()
	defer f.st.mu.Unlock()
	if f.st.readOnly {
		return redis.ErrReadOnly
	}
	f.st.kills = append(f.st.kills, fmt.Sprintf("%s/%d", node, id))
	for i, c := range f.st.clients {
		if c.ID == id && c.Node == node {
			f.st.clients = append(f.st.clients[:i], f.st.clients[i+1:]...)
			return nil
		}
	}
	return fmt.Errorf("client %d not found", id)
}

func (f adminFake) Info(_ context.Context, node string) (*redis.ServerInfo, error) {
	if err := f.st.call("Info"); err != nil {
		return nil, err
	}
	in := &redis.ServerInfo{
		Version: "valkey 8.0.1", Mode: "standalone", Role: redis.RoleMaster,
		Replicas:   []redis.Replica{{Addr: "10.0.4.21:6379", State: "online", Offset: 4242, Lag: 0}},
		Uptime:     76*time.Hour + 12*time.Minute,
		UsedMemory: 5629048, UsedMemoryHuman: "5.37M", MaxMemory: 1 << 30, MaxMemoryPolicy: "allkeys-lru", Fragmentation: 1.23,
		OpsPerSec: 1532, ConnectedClients: 12, BlockedClients: 2, Hits: 5185, Misses: 21, Evicted: 7, Expired: 169,
		Keyspace: []redis.DBInfo{
			{DB: 0, Keys: 2146, Expires: 492, AvgTTL: 20*time.Hour + 13*time.Minute},
			{DB: 3, Keys: 7},
		},
		RDBLastSave: fixedNow().Add(-2 * time.Hour), RDBStatus: "ok", RDBChanges: 463360,
		AOFEnabled: true, AOFStatus: "ok",
	}
	if !f.st.cluster {
		return in, nil
	}
	if node == "" {
		node = fakeNodes[0].Addr
	}
	in.Version, in.Mode, in.Node = "7.4.1", "cluster", node
	in.Keyspace = []redis.DBInfo{{DB: 0, Keys: 712, Expires: 159, AvgTTL: 21 * time.Hour}}
	in.Replicas, in.MaxMemory, in.MaxMemoryPolicy, in.AOFEnabled = nil, 0, "noeviction", false
	switch node {
	case fakeNodes[3].Addr:
		in.Role, in.Primary, in.PrimaryLink = redis.RoleReplica, fakeNodes[0].Addr, "up"
	case fakeNodes[0].Addr:
		in.Replicas = []redis.Replica{{Addr: fakeNodes[3].Addr, State: "online", Offset: 90210, Lag: 1}}
	}
	in.Topology = []redis.ClusterNode{
		{ID: "a", Addr: fakeNodes[0].Addr, Role: redis.RoleMaster, Slots: []redis.SlotRange{{From: 0, To: 5460}}, Health: "online"},
		{ID: "d", Addr: fakeNodes[3].Addr, Role: redis.RoleReplica, Primary: fakeNodes[0].Addr, Health: "online"},
		{ID: "b", Addr: fakeNodes[1].Addr, Role: redis.RoleMaster, Slots: []redis.SlotRange{{From: 5461, To: 10922}}, Health: "online"},
		{ID: "c", Addr: fakeNodes[2].Addr, Role: redis.RoleMaster, Slots: []redis.SlotRange{{From: 10923, To: 16383}}, Health: "loading"},
	}
	return in, nil
}

// fakeBigKeys are the largest keys of the big keys run.
func fakeBigKeys() []redis.BigKey {
	top := []redis.BigKey{
		{Key: "big:list", Type: "list", Size: 3_412_118},
		{Key: "big:hash", Type: "hash", Size: 1_180_771},
		{Key: "big:zset", Type: "zset", Size: 1_003_210},
		{Key: "big:set", Type: "set", Size: 241_960},
		{Key: "events:orders", Type: "stream", Size: 151_302},
		{Key: "geo:shops", Type: "zset", Size: 28_420},
	}
	for i := range 14 {
		top = append(top, redis.BigKey{Key: fmt.Sprintf("user:%d:feed", 120+i*37), Type: "zset", Size: int64(9_800 - i*211)})
	}
	return top
}

func (f adminFake) BigKeys(ctx context.Context, _ redis.BigKeysOptions, progress func(redis.BigKeysReport)) (redis.BigKeysReport, error) {
	if err := f.st.call("BigKeys"); err != nil {
		return redis.BigKeysReport{}, err
	}
	top := fakeBigKeys()
	first := redis.BigKeysReport{Scanned: 25_000, Limit: redis.DefaultBigKeysLimit, Elapsed: 5 * time.Second, Top: top[:8]}
	progress(first)
	f.st.mu.Lock()
	block := f.st.bigBlock
	f.st.mu.Unlock()
	if block {
		<-ctx.Done()
		f.st.mu.Lock()
		f.st.bigCancelled = true
		f.st.mu.Unlock()
		return first, ctx.Err()
	}
	done := redis.BigKeysReport{Scanned: 50_000, Limit: redis.DefaultBigKeysLimit, Elapsed: 10200 * time.Millisecond, Top: top}
	progress(done)
	return done, nil
}

// clusterRedis is a config with a cluster connection that is not
// read-only (env dev).
func clusterRedis(t *testing.T) *config.Config {
	t.Helper()
	cfg := config.Parse("c.yaml", []byte(`connections:
  - name: cache-dev
    type: redis
    url: redis://localhost:7000
    mode: cluster
    env: dev
`))
	for _, p := range cfg.Problems {
		if p.Severity == config.SeverityError {
			t.Fatalf("config: %s", p)
		}
	}
	return cfg
}

// --- golden tests (teatest, 120x30, dark theme) ---

// openRedisTabGolden opens name on tab with the admin fake and an
// auto-refresh that never fires.
func openRedisTabGolden(t *testing.T, opts Options, name, tab string, ready ...string) *teatest.TestModel {
	t.Helper()
	opts.Config = slowRefresh(t, opts.Config)
	opts.OpenRedis = adminOpener(newMiniRedis(t), newAdminState())
	tm := openRedisGolden(t, opts, name)
	sendKeys(tm, tab)
	waitForAll(t, tm, ready...)
	return tm
}

func TestRedisActivityGolden(t *testing.T) {
	tm := openRedisTabGolden(t, Options{}, "redis-local", "3", "clients · 5", "lib-ver")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestRedisSlowlogGolden(t *testing.T) {
	tm := openRedisTabGolden(t, Options{}, "redis-local", "3", "clients · 5")
	sendKeys(tm, "s")
	waitFor(t, tm, "slowlog · 3")
	sendKeys(tm, "G")
	waitForAll(t, tm, "COMMAND", "return n")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestRedisLatencyGolden(t *testing.T) {
	tm := openRedisTabGolden(t, Options{}, "redis-local", "3", "clients · 5")
	sendKeys(tm, "L")
	waitForAll(t, tm, "latency · 2", "LATENCY HISTORY")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestRedisKillConfirmGolden(t *testing.T) {
	tm := openRedisTabGolden(t, Options{}, "redis-local", "3", "clients · 5")
	sendKeys(tm, "j", "x")
	waitForAll(t, tm, "Kill client 8?", "n/esc cancel")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestRedisActivityReadOnlyGolden(t *testing.T) {
	tm := openRedisTabGolden(t, Options{}, "cache-prod", "3", "clients · all nodes · 5")
	sendKeys(tm, "x")
	waitFor(t, tm, "killing clients is disabled")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestRedisInfoGolden(t *testing.T) {
	tm := openRedisTabGolden(t, Options{}, "redis-local", "4", "PERSISTENCE", "RDB")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestRedisClusterInfoGolden(t *testing.T) {
	tm := openRedisTabGolden(t, Options{}, "cache-prod", "4", "CLUSTER", "10923-16383")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestRedisBigKeysGolden(t *testing.T) {
	tm := openRedisTabGolden(t, Options{}, "redis-local", "4", "PERSISTENCE")
	sendKeys(tm, "b")
	waitForAll(t, tm, "50,000 sampled in 10.2s", "user:601:feed")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

// --- behaviour (synchronous) ---

// redisTabModel opens connection name on tab with the admin fake and an
// hour-long refresh.
func redisTabModel(t *testing.T, opts Options, name, tab string, w, h int) (Model, *adminState) {
	t.Helper()
	opts.Config = slowRefresh(t, opts.Config)
	st := newAdminState()
	opts.OpenRedis = adminOpener(newMiniRedis(t), st)
	m := drive(t, redisModel(t, opts, name, w, h), keyMsg(tab))
	return m, st
}

func TestRedisActivityTab(t *testing.T) {
	var copied string
	m, st := redisTabModel(t, Options{Copy: func(s string) error { copied = s; return nil }}, "redis-local", "3", 160, 30)
	mustContain(t, m, "list", "clients · 5", "idle ▲", "x kill", "a hide idle", "s slowlog", "L latency",
		"12530 10.0.4.5 lode", "0 7s 0s client|list")
	mustNotContain(t, m, "no node selector in standalone mode", "n node", " node ")
	// Sorted by idle, busiest first.
	if got := fmt.Sprint(rowOrder(m, "12530", "8", "7", "42", "99")); got != "[12530 8 7 42 99]" {
		t.Fatalf("order %s", got)
	}
	// Side panel: every field, in the server's order.
	mustContain(t, m, "side panel", "client 12530 · lode", "laddr 10.0.4.2:6379", "tot-mem 22400", "lib-ver 9.24.1")
	m = drive(t, m, keyMsg("j"), keyMsg("y"))
	if copied != "10.0.4.17:51523" {
		t.Fatalf("copied %q", copied)
	}
	// a hides clients idle > 60 s, and says how many.
	m = drive(t, m, keyMsg("a"))
	mustContain(t, m, "idle hidden", "clients · 3 · 2 idle hidden", "a show idle")
	mustNotContain(t, m, "idle hidden", "10.0.4.30", "cron")
	m = drive(t, m, keyMsg("a"))
	mustContain(t, m, "idle shown", "clients · 5", "cron", "2d2h")
	// s, L and esc switch views; each loads at once.
	m = drive(t, m, keyMsg("s"))
	mustContain(t, m, "slowlog", "slowlog · 3", "time ▼", "18:21:51", "15.2ms", "HGETALL big:ha", "10.0.4.30:41210", "name worker-1",
		"Nov 29 23:10", "1.03s", `EVAL "local n = 0\nfor i = 1, 1e6`, "COMMAND", "s clients")
	m = drive(t, m, keyMsg("G"), keyMsg("y"))
	if copied != `EVAL "local n = 0\nfor i = 1, 1e6 do n = n + i end\nreturn n" 0` {
		t.Fatalf("copied %q", copied)
	}
	m = drive(t, m, keyMsg("L"))
	mustContain(t, m, "latency", "latency · 2", "command", "250ms", "1,020ms", "fork")
	m = drive(t, m, keyMsg("esc"))
	mustContain(t, m, "back", "clients · 5")
	if st.count("SlowLog") != 1 || st.count("Latency") != 1 || st.count("Nodes") != 0 {
		t.Fatalf("calls %v", st.calls)
	}
}

// SPEC §6.5: in cluster mode n cycles all nodes → each node → all; the
// node column shows only with all nodes merged.
func TestRedisActivityNodeSelector(t *testing.T) {
	m, st := redisTabModel(t, Options{}, "cache-prod", "3", 140, 30)
	mustContain(t, m, "all", "clients · all nodes · 5", "│   node ", "node 127.0.0.1:7000", "n node")
	m = drive(t, m, keyMsg("n"))
	mustContain(t, m, "first node", "clients · 127.0.0.1:7000 (master) · 2", "12530", "worker-1")
	mustNotContain(t, m, "first node", "worker-2", "127.0.0.1:7000 12530")
	m = drive(t, m, keyMsg("n"), keyMsg("n"), keyMsg("n"))
	mustContain(t, m, "replica", "clients · 127.0.0.1:7003 (replica) · 0", "no clients")
	m = drive(t, m, keyMsg("s"))
	mustContain(t, m, "replica slowlog", "slowlog · 127.0.0.1:7003 (replica) · 0", "the slowlog is empty")
	m = drive(t, m, keyMsg("s"), keyMsg("n"))
	mustContain(t, m, "back to all", "clients · all nodes · 5")
	st.mu.Lock()
	defer st.mu.Unlock()
	if got := fmt.Sprint(st.nodesArg); got != "[ 127.0.0.1:7000 127.0.0.1:7001 127.0.0.1:7002 127.0.0.1:7003 127.0.0.1:7003 ]" {
		t.Fatalf("nodes asked: %s", got)
	}
}

// SPEC §6.5: x asks first; only a confirmed dialog reaches the backend,
// with the client's node and id, and the list refreshes.
func TestRedisActivityKill(t *testing.T) {
	m, st := redisTabModel(t, Options{Config: clusterRedis(t)}, "cache-dev", "3", 120, 30)
	m = drive(t, m, keyMsg("j"), keyMsg("x"))
	mustContain(t, m, "dialog", "Kill client 8?", "addr 10.0.4.17:51523 · name worker-2 · user default", "node 127.0.0.1:7001",
		"last command hgetall · idle 1s", "y kill", "n/esc cancel")
	m = drive(t, m, keyMsg("n"))
	mustContain(t, m, "n", "nothing was sent")
	m = drive(t, m, keyMsg("x"), keyMsg("esc"))
	m = drive(t, m, keyMsg("x"), keyMsg("ctrl+c"))
	if st.count("KillClient") != 0 {
		t.Fatal("kill sent without confirmation")
	}
	before := st.count("Clients")
	m = drive(t, m, keyMsg("x"), keyMsg("y"))
	mustContain(t, m, "killed", "killed client 8", "clients · all nodes · 4")
	mustNotContain(t, m, "killed", "worker-2")
	if fmt.Sprint(st.kills) != "[127.0.0.1:7001/8]" || st.count("Clients") != before+1 {
		t.Fatalf("kills %v, clients calls %d", st.kills, st.count("Clients"))
	}
	// A failure says so.
	st.setErr("KillClient", errors.New("connection reset by peer"))
	m = drive(t, m, keyMsg("x"), keyMsg("y"))
	mustContain(t, m, "failure", "could not kill client 12530: connection reset by peer")
}

// SPEC §7.2: on a prod connection that is not read-only the client id
// must be typed.
func TestRedisActivityKillTyped(t *testing.T) {
	m, st := redisTabModel(t, Options{Config: prodRedis(t, true)}, "cache-prod", "3", 120, 30)
	m = drive(t, m, keyMsg("x"))
	mustContain(t, m, "typed", "Kill client 12530?", "type 12530 to kill")
	m = drive(t, m, keyMsg("y"), keyMsg("enter"))
	mustContain(t, m, "y is text", "type 12530 exactly")
	m = drive(t, m, keyMsg("esc"))
	if st.count("KillClient") != 0 {
		t.Fatal("sent without the typed id")
	}
	m = drive(t, m, keyMsg("x"), paste("12530"), keyMsg("enter"))
	mustContain(t, m, "killed", "killed client 12530")
	if fmt.Sprint(st.kills) != "[/12530]" {
		t.Fatalf("kills %v", st.kills)
	}
}

// SPEC §7.1: no kill on read-only connections: not in the hints or the
// help, refused with a note, never sent; the reads still work.
func TestRedisActivityReadOnly(t *testing.T) {
	m, st := redisTabModel(t, Options{}, "cache-prod", "3", 120, 30)
	mustContain(t, m, "list", "READ-ONLY", "clients · all nodes · 5", "a hide idle")
	mustNotContain(t, m, "hints", "x kill")
	m = drive(t, m, keyMsg("x"))
	mustContain(t, m, "x", "read-only connection: killing clients is disabled (set readonly: false to allow it)")
	mustNotContain(t, m, "no dialog", "Kill client")
	m = drive(t, m, keyMsg("?"))
	mustNotContain(t, m, "help", "kill the client")
	mustContain(t, m, "help", "hide / show clients idle > 60s", "next node")
	if st.count("KillClient") != 0 {
		t.Fatal("a kill reached the backend")
	}
}

// A failed refresh keeps the last rows and says why; the next one clears
// it.
func TestRedisActivityRefreshFailure(t *testing.T) {
	m, st := redisTabModel(t, Options{}, "redis-local", "3", 120, 30)
	st.setErr("Clients", errors.New("connection reset by peer"))
	m = drive(t, m, keyMsg("r"))
	mustContain(t, m, "failed", "refresh failed: connection reset by peer", "clients · 5", "hgetall")
	st.setErr("Clients", nil)
	m = drive(t, m, keyMsg("r"))
	mustNotContain(t, m, "recovered", "refresh failed")
}

// A NOPERM (the README's read-only ACL user) says which command the user
// may not run, per view; an unsupported command is a note, not an error.
func TestRedisActivityNoPerm(t *testing.T) {
	st := newAdminState()
	st.setErr("Clients", noPerm("CLIENT LIST"))
	st.setErr("SlowLog", noPerm("SLOWLOG"))
	st.setErr("Latency", unsupported("LATENCY LATEST"))
	st.setErr("Info", noPerm("INFO"))
	opts := Options{Config: slowRefresh(t, nil), OpenRedis: adminOpener(newMiniRedis(t), st)}
	m := drive(t, redisModel(t, opts, "redis-local", 120, 30), keyMsg("3"))
	mustContain(t, m, "clients", "could not load clients: the ACL user may not run CLIENT LIST", "│ the ACL user may not run CLIENT LIST")
	m = drive(t, m, keyMsg("s"))
	mustContain(t, m, "slowlog", "could not load slowlog: the ACL user may not run SLOWLOG")
	m = drive(t, m, keyMsg("L"))
	mustContain(t, m, "latency", "LATENCY LATEST is not supported by this server")
	mustNotContain(t, m, "latency", "could not load")
	m = drive(t, m, keyMsg("4"))
	mustContain(t, m, "info", "could not load server info: the ACL user may not run INFO")
	// Big keys still works for such a user (SCAN and MEMORY USAGE are
	// @read).
	m = drive(t, m, keyMsg("b"))
	mustContain(t, m, "big keys", "50,000 sampled in 10.2s", "big:list")
}

// noPerm and unsupported mirror the backend's refusals (matching
// redis.ErrNoPerm / redis.ErrUnsupported, with the same text).
func noPerm(cmd string) error { return &permError{cmd} }

func unsupported(cmd string) error { return &unsupportedError{cmd} }

type (
	permError        struct{ cmd string }
	unsupportedError struct{ cmd string }
)

func (e *permError) Error() string               { return "the ACL user may not run " + e.cmd }
func (e *permError) Is(target error) bool        { return errors.Is(target, redis.ErrNoPerm) }
func (e *unsupportedError) Error() string        { return e.cmd + " is not supported by this server" }
func (e *unsupportedError) Is(target error) bool { return errors.Is(target, redis.ErrUnsupported) }

// Leaving the tab stops the auto-refresh; coming back refreshes at once,
// and the view and selection survive.
func TestRedisActivityRefreshOnShow(t *testing.T) {
	m, st := redisTabModel(t, Options{}, "redis-local", "3", 120, 30)
	m = drive(t, m, keyMsg("j"))
	n := st.count("Clients")
	m = drive(t, m, keyMsg("1"))
	if st.count("Clients") != n {
		t.Fatal("refreshed while hidden")
	}
	m = drive(t, m, keyMsg("3"))
	if st.count("Clients") != n+1 {
		t.Fatalf("Clients calls %d, want %d", st.count("Clients"), n+1)
	}
	mustContain(t, m, "state kept", "client 8 · worker-2")
}

func TestRedisInfoTab(t *testing.T) {
	var copied string
	m, st := redisTabModel(t, Options{Copy: func(s string) error { copied = s; return nil }}, "redis-local", "4", 120, 40)
	mustContain(t, m, "info", "server info · valkey 8.0.1", "SERVER", "mode standalone", "role master · 1 replica",
		"10.0.4.21:6379 online · offset 4,242 · lag 0s", "uptime 3d4h", "MEMORY", "used 5.37M", "max 1 GB · policy allkeys-lru",
		"usage 5.4 MB of 1 GB", "1%", "fragmentation 1.23", "THROUGHPUT", "ops/s 1,532", "clients 12 connected · 2 blocked",
		"hit ratio 99.6% · 5,185 hits · 21 misses", "evicted 7 keys", "expired 169 keys", "KEYSPACE",
		"▸ db0 2,146 keys · 492 with a TTL · avg TTL 20h13m", "db3 7 keys · 0 with a TTL", "PERSISTENCE",
		"RDB last save 2026-11-30 16:24:51 · ok · 463,360 changes since", "AOF on · ok", "b big keys")
	mustNotContain(t, m, "standalone", "CLUSTER", "n node")
	m = drive(t, m, keyMsg("y"))
	if copied != "valkey 8.0.1" {
		t.Fatalf("copied %q", copied)
	}
	// A failed reload keeps the page and says so; showing the tab
	// reloads it.
	st.setErr("Info", errors.New("i/o timeout"))
	m = drive(t, m, keyMsg("r"))
	mustContain(t, m, "reload failed", "refresh failed: i/o timeout", "PERSISTENCE")
	st.setErr("Info", nil)
	n := st.count("Info")
	m = drive(t, m, keyMsg("1"), keyMsg("4"))
	if st.count("Info") != n+1 {
		t.Fatal("showing Info did not reload it")
	}
	mustNotContain(t, m, "reloaded", "refresh failed")
	// The keyspace follows the workspace's DB.
	m = drive(t, m, keyMsg("1"), keyMsg("D"), paste("3"), keyMsg("enter"), keyMsg("4"))
	mustContain(t, m, "db3", "▸ db3 7 keys")
}

func TestRedisClusterInfoNodes(t *testing.T) {
	m, st := redisTabModel(t, Options{}, "cache-prod", "4", 120, 40)
	mustContain(t, m, "cluster", "server info · 127.0.0.1:7000 · redis 7.4.1", "mode cluster · 3 masters · 1 replica",
		"node 127.0.0.1:7000", "CLUSTER", "▸ 127.0.0.1:7000 master 0-5460 (5,461 slots) online",
		"127.0.0.1:7003 replica → 127.0.0.1:7000 online", "127.0.0.1:7002 master 10923-16383 (5,461 slots) loading",
		"no limit · policy noeviction", "n node")
	m = drive(t, m, keyMsg("n"), keyMsg("n"), keyMsg("n"))
	mustContain(t, m, "replica", "server info · 127.0.0.1:7003", "role replica of 127.0.0.1:7000 · link up", "▸ 127.0.0.1:7003")
	m = drive(t, m, keyMsg("n"))
	mustContain(t, m, "wrapped", "server info · 127.0.0.1:7000")
	if st.count("Info") != 5 {
		t.Fatalf("Info calls %d", st.count("Info"))
	}
}

// ctrl+c stops a running big keys scan, keeping what it found; esc
// closes the view and r runs again.
func TestRedisBigKeysCancel(t *testing.T) {
	st := newAdminState()
	st.bigBlock = true
	var logBuf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	opts := Options{Config: slowRefresh(t, nil), OpenRedis: adminOpener(newMiniRedis(t), st), Log: log}
	m := drive(t, redisModel(t, opts, "redis-local", 120, 30), keyMsg("4"), keyMsg("b"))
	mustContain(t, m, "running", "big keys · db0 · 25,000 of 50,000 scanned", "big:list", "ctrl+c stop", "scanning 25,000 of 50,000 keys")
	m = drive(t, m, keyMsg("ctrl+c"))
	waitCancelled(t, st, "ctrl+c")
	mustContain(t, m, "stopped", "big keys · db0 · stopped early after 25,000 keys", "big:list",
		"stopped early after 25,000 keys · r runs again")
	// Still in the app (ctrl+c did not quit).
	m = drive(t, m, keyMsg("y"))
	// esc closes; the page is back.
	m = drive(t, m, keyMsg("esc"))
	mustContain(t, m, "closed", "PERSISTENCE", "b big keys")
	// Hiding the tab stops a run too.
	st.mu.Lock()
	st.bigCancelled = false
	st.mu.Unlock()
	m = drive(t, m, keyMsg("b"), keyMsg("1"))
	waitCancelled(t, st, "hiding the tab")
	m = drive(t, m, keyMsg("4"))
	mustContain(t, m, "hidden", "stopped when the tab was hidden after 25,000 keys")
	for _, want := range []string{"redis big keys start", "redis big keys stop"} {
		if !strings.Contains(logBuf.String(), want) {
			t.Fatalf("log lacks %q:\n%s", want, logBuf.String())
		}
	}
	for _, secret := range []string{"big:list", "worker"} {
		if strings.Contains(logBuf.String(), secret) {
			t.Fatalf("log holds %q:\n%s", secret, logBuf.String())
		}
	}
}

// waitCancelled waits for the fake's blocked BigKeys to see its context
// end (it runs in a command drive gave up on).
func waitCancelled(t *testing.T, st *adminState, what string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st.mu.Lock()
		done := st.bigCancelled
		st.mu.Unlock()
		if done {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s did not cancel the scan", what)
}

// Client names and commands reach the screen only through
// decode.SingleLine.
func TestRedisActivityEscapesServerStrings(t *testing.T) {
	st := newAdminState()
	c := fakeClient("", 5, "10.0.4.9:1\x1b[2J", "evil\x1b]0;x\x07", "lib\x1b[31m", "1", 0, 0, 0, "get\x1b[H")
	st.clients = []redis.ClientEntry{c}
	opts := Options{Config: slowRefresh(t, nil), OpenRedis: adminOpener(newMiniRedis(t), st)}
	m := drive(t, redisModel(t, opts, "redis-local", 120, 30), keyMsg("3"))
	for _, s := range []Model{m, drive(t, m, keyMsg("x"))} {
		if v := s.View(); strings.Contains(v, "\x1b[2J") || strings.Contains(v, "\x1b]0") || strings.Contains(v, "\x1b[H") {
			t.Fatalf("raw escape on screen:\n%q", v)
		}
	}
}

// TestRedisActivityViewFitsTerminal renders the Activity and Info screens
// with colours at several sizes and checks every line is exactly the
// terminal width.
func TestRedisActivityViewFitsTerminal(t *testing.T) {
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(termenv.Ascii) })

	// Models share their workspaces: each script drives one model through
	// its screens in order, checking each ("" keys only move on).
	type step struct{ name, keys, want string }
	scripts := []struct {
		conn, tab string
		cfg       func(*testing.T) *config.Config
		steps     []step
	}{
		{"redis-local", "3", nil, []step{
			{"clients", "", ""}, {"clients+hidden", "a", ""}, {"", "a", ""}, {"clients+nopanel", "v", ""}, {"", "v", ""},
			{"clients+help", "?", ""}, {"", "?", ""}, {"clients+kill", "jx", "Kill client 8?"}, {"", "n", ""},
			{"slowlog", "s", "slowlog · 3"}, {"slowlog+eval", "G", ""}, {"slowlog+help", "?", ""}, {"", "?", ""},
			{"latency", "L", "latency · 2"}, {"", "L", ""}, {"clients+filter", "/w", ""},
		}},
		{"cache-prod", "3", nil, []step{
			{"cluster clients", "", ""}, {"cluster refusal", "x", "killing clients is disabled"}, {"cluster help", "?", ""}, {"", "?", ""},
			{"cluster slowlog", "s", ""}, {"", "s", ""}, {"cluster latency", "L", ""}, {"", "L", ""}, {"cluster node", "n", "(master)"},
		}},
		{"redis-local", "4", nil, []step{
			{"info", "", ""}, {"info+help", "?", ""}, {"", "?", ""}, {"info+bottom", "G", "AOF"},
			{"big keys", "b", "big keys · db0"}, {"big keys+help", "?", ""}, {"", "?", ""}, {"big keys+nopanel", "v", ""}, {"", "v", ""}, {"big keys+filter", "/u", ""},
		}},
		{"cache-prod", "4", nil, []step{
			{"cluster info", "", ""}, {"cluster info+help", "?", ""}, {"", "?", ""}, {"cluster info+end", "G", ""}, {"cluster info+node", "n", "127.0.0.1:7001"},
		}},
		{"cache-prod", "3", func(t *testing.T) *config.Config { return prodRedis(t, true) }, []step{{"typed kill", "x12", "Kill client 12530?"}}},
	}
	for _, sz := range [][2]int{{80, 24}, {99, 30}, {120, 30}, {200, 50}} {
		w, h := sz[0], sz[1]
		for _, sc := range scripts {
			var opts Options
			if sc.cfg != nil {
				opts.Config = sc.cfg(t)
			}
			m, _ := redisTabModel(t, opts, sc.conn, sc.tab, w, h)
			for _, st := range sc.steps {
				m = drive(t, m, typeKeys(st.keys)...)
				if st.name != "" {
					checkFits(t, fmt.Sprintf("%dx%d %s", w, h, st.name), m, w, h)
				}
				if st.want != "" {
					mustContain(t, m, fmt.Sprintf("%dx%d %s", w, h, st.name), st.want)
				}
			}
		}
	}
}
