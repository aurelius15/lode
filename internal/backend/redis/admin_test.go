package redis

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Recorded replies (Redis 7.4 and 6.2, Valkey 8).
const (
	clientList74 = "id=12530 addr=172.18.0.1:40592 laddr=172.18.0.8:6379 fd=12 name=lode age=7 idle=0 flags=N db=0 sub=0 psub=0 ssub=0 multi=-1 watch=0 qbuf=26 qbuf-free=20448 argv-mem=10 multi-mem=0 rbs=16384 rbp=16384 obl=0 oll=0 omem=0 tot-mem=37786 events=r cmd=client|list user=default redir=-1 resp=3 lib-name=go-redis(,go1.27.4) lib-ver=9.24.1\n" +
		"id=7 addr=10.0.4.17:51522 laddr=172.18.0.8:6379 fd=9 name= age=3600 idle=61 flags=N db=3 sub=0 psub=0 ssub=0 multi=-1 watch=0 qbuf=0 qbuf-free=0 argv-mem=0 multi-mem=0 rbs=1024 rbp=0 obl=0 oll=0 omem=0 tot-mem=1928 events=r cmd=get user=app redir=-1 resp=2 lib-name= lib-ver=\n"
	// Redis 6.2: no lib-name / lib-ver / ssub.
	clientList62 = "id=3 addr=127.0.0.1:50000 laddr=127.0.0.1:6379 fd=8 name=worker age=12 idle=5 flags=N db=0 sub=0 psub=0 multi=-1 qbuf=0 qbuf-free=0 argv-mem=0 obl=0 oll=0 omem=0 tot-mem=20504 events=r cmd=blpop user=default redir=-1\r\n"
)

func TestParseClientList(t *testing.T) {
	cs := parseClientList(clientList74)
	if len(cs) != 2 {
		t.Fatalf("%d clients", len(cs))
	}
	c := cs[0]
	if c.ID != 12530 || c.Addr != "172.18.0.1:40592" || c.LAddr != "172.18.0.8:6379" || c.Name != "lode" || c.DB != 0 ||
		c.Age != 7*time.Second || c.Idle != 0 || c.Cmd != "client|list" || c.User != "default" ||
		c.LibName != "go-redis(,go1.27.4)" || c.LibVer != "9.24.1" || c.Flags != "N" {
		t.Fatalf("client: %+v", c)
	}
	// Every field, in the server's order.
	if len(c.Fields) != 31 || c.Fields[0] != (Field{"id", "12530"}) || c.Fields[30] != (Field{"lib-ver", "9.24.1"}) {
		t.Fatalf("fields: %d %v", len(c.Fields), c.Fields)
	}
	if cs[1].Name != "" || cs[1].Idle != 61*time.Second || cs[1].DB != 3 || cs[1].LibName != "" {
		t.Fatalf("second: %+v", cs[1])
	}
	old := parseClientList(clientList62)
	if len(old) != 1 || old[0].Name != "worker" || old[0].LibName != "" || old[0].Cmd != "blpop" || old[0].Idle != 5*time.Second {
		t.Fatalf("6.2: %+v", old)
	}
	if bad := parseClientList("id=x age=-3 db=y\n\n"); len(bad) != 1 || bad[0].Age != -1 || bad[0].DB != -1 || bad[0].Idle != -1 {
		t.Fatalf("unknown values: %+v", bad)
	}
}

func TestParseSlowLog(t *testing.T) {
	raw := []any{
		[]any{int64(12), int64(1764525482), int64(15_230), []any{"KEYS", "*"}, "10.0.4.17:51522", "worker"},
		[]any{int64(11), int64(1764525400), int64(10_100), []any{"HGETALL", "big:hash"}, "10.0.4.18:40000", ""},
		// Before Redis 4: no client fields.
		[]any{int64(3), int64(1764525000), int64(20_000), []any{"SORT", "l"}},
		"garbage",
	}
	es := parseSlowLog(raw)
	if len(es) != 3 {
		t.Fatalf("%d entries", len(es))
	}
	e := es[0]
	if e.ID != 12 || !e.Time.Equal(time.Unix(1764525482, 0)) || e.Duration != 15230*time.Microsecond ||
		fmt.Sprint(e.Args) != "[KEYS *]" || e.ClientAddr != "10.0.4.17:51522" || e.ClientName != "worker" {
		t.Fatalf("entry: %+v", e)
	}
	if es[2].ClientAddr != "" || es[2].Duration != 20*time.Millisecond {
		t.Fatalf("old entry: %+v", es[2])
	}
	if got := parseSlowLog([]any{}); len(got) != 0 {
		t.Fatalf("empty: %v", got)
	}
}

func TestParseLatency(t *testing.T) {
	raw := []any{
		[]any{"command", int64(1764525482), int64(250), int64(1020)},
		[]any{"fork", int64(1764525000), int64(12), int64(40), int64(99)}, // extra fields are ignored
		[]any{"short"},
	}
	es := parseLatency(raw)
	if len(es) != 2 || es[0].Event != "command" || es[0].Latest != 250*time.Millisecond || es[0].Max != 1020*time.Millisecond ||
		!es[0].Time.Equal(time.Unix(1764525482, 0)) || es[1].Event != "fork" {
		t.Fatalf("events: %+v", es)
	}
}

const infoMaster = "# Server\r\nredis_version:7.2.4\r\nserver_name:valkey\r\nvalkey_version:8.0.1\r\nredis_mode:standalone\r\nuptime_in_seconds:31503\r\n\r\n" +
	"# Clients\r\nconnected_clients:12\r\nblocked_clients:2\r\n\r\n" +
	"# Memory\r\nused_memory:5629048\r\nused_memory_human:5.37M\r\nmaxmemory:1073741824\r\nmaxmemory_human:1.00G\r\nmaxmemory_policy:allkeys-lru\r\nmem_fragmentation_ratio:1.23\r\n\r\n" +
	"# Persistence\r\nrdb_changes_since_last_save:463360\r\nrdb_bgsave_in_progress:0\r\nrdb_last_save_time:1764525482\r\nrdb_last_bgsave_status:ok\r\naof_enabled:1\r\naof_rewrite_in_progress:1\r\naof_last_bgrewrite_status:err\r\naof_last_write_status:ok\r\n\r\n" +
	"# Stats\r\ninstantaneous_ops_per_sec:1532\r\nexpired_keys:169\r\nevicted_keys:7\r\nkeyspace_hits:5185\r\nkeyspace_misses:21\r\n\r\n" +
	"# Replication\r\nrole:master\r\nconnected_slaves:2\r\nslave0:ip=10.0.4.21,port=6379,state=online,offset=4242,lag=0\r\nslave1:ip=10.0.4.22,port=6379,state=wait_bgsave,offset=0,lag=12\r\nmaster_repl_offset:4242\r\n\r\n" +
	"# Keyspace\r\ndb3:keys=7,expires=0,avg_ttl=0\r\ndb0:keys=2146,expires=492,avg_ttl=72816915,subexpiry=0\r\n"

const infoReplica = "# Server\r\nredis_version:6.2.14\r\nredis_mode:standalone\r\nuptime_in_seconds:60\r\n# Replication\r\nrole:slave\r\nmaster_host:10.0.4.20\r\nmaster_port:6379\r\nmaster_link_status:down\r\n# Memory\r\nmaxmemory:0\r\nmaxmemory_policy:noeviction\r\n"

func TestParseInfo(t *testing.T) {
	in := parseInfo(infoMaster)
	if in.Version != "valkey 8.0.1" || in.Mode != "standalone" || in.Role != RoleMaster || in.Uptime != 31503*time.Second {
		t.Fatalf("server: %+v", in)
	}
	if in.UsedMemory != 5629048 || in.UsedMemoryHuman != "5.37M" || in.MaxMemory != 1<<30 || in.MaxMemoryPolicy != "allkeys-lru" || in.Fragmentation != 1.23 {
		t.Fatalf("memory: %+v", in)
	}
	if in.OpsPerSec != 1532 || in.ConnectedClients != 12 || in.BlockedClients != 2 || in.Hits != 5185 || in.Misses != 21 || in.Evicted != 7 || in.Expired != 169 {
		t.Fatalf("stats: %+v", in)
	}
	if len(in.Replicas) != 2 || in.Replicas[0] != (Replica{Addr: "10.0.4.21:6379", State: "online", Offset: 4242, Lag: 0}) || in.Replicas[1].State != "wait_bgsave" || in.Replicas[1].Lag != 12 {
		t.Fatalf("replicas: %+v", in.Replicas)
	}
	if len(in.Keyspace) != 2 || in.Keyspace[0] != (DBInfo{DB: 0, Keys: 2146, Expires: 492, AvgTTL: 72816915 * time.Millisecond}) || in.Keyspace[1].DB != 3 {
		t.Fatalf("keyspace: %+v", in.Keyspace)
	}
	if !in.RDBLastSave.Equal(time.Unix(1764525482, 0)) || in.RDBStatus != "ok" || in.RDBChanges != 463360 || in.RDBSaving ||
		!in.AOFEnabled || !in.AOFRewriting || in.AOFStatus != "err" {
		t.Fatalf("persistence: %+v", in)
	}
	r := parseInfo(infoReplica)
	if r.Version != "6.2.14" || r.Role != RoleReplica || r.Primary != "10.0.4.20:6379" || r.PrimaryLink != "down" || r.MaxMemory != 0 ||
		r.Fragmentation != -1 || r.OpsPerSec != -1 || !r.RDBLastSave.IsZero() || r.AOFEnabled || len(r.Keyspace) != 0 {
		t.Fatalf("replica: %+v", r)
	}
}

func TestParseShards(t *testing.T) {
	node := func(id, ip string, port int64, role, health string) any {
		return map[any]any{"id": id, "endpoint": ip, "ip": ip, "port": port, "role": role, "health": health, "replication-offset": int64(0)}
	}
	raw := []any{
		map[any]any{"slots": []any{int64(10923), int64(16383)}, "nodes": []any{node("c", "127.0.0.1", 17002, "master", "online")}},
		map[any]any{"slots": []any{int64(0), int64(5460)}, "nodes": []any{
			node("d", "127.0.0.1", 17003, "replica", "loading"), node("a", "127.0.0.1", 17000, "master", "online"),
		}},
		// RESP2: flat lists; "?" endpoint falls back to the IP.
		[]any{"slots", []any{int64(5461), int64(10922)}, "nodes", []any{
			[]any{"id", "b", "endpoint", "?", "ip", "10.0.0.2", "port", int64(17001), "role", "master", "health", "online"},
		}},
	}
	got := sortTopology(parseShards(raw))
	want := []ClusterNode{
		{ID: "a", Addr: "127.0.0.1:17000", Role: RoleMaster, Slots: []SlotRange{{0, 5460}}, Health: "online"},
		{ID: "d", Addr: "127.0.0.1:17003", Role: RoleReplica, Primary: "127.0.0.1:17000", Health: "loading"},
		{ID: "b", Addr: "10.0.0.2:17001", Role: RoleMaster, Slots: []SlotRange{{5461, 10922}}, Health: "online"},
		{ID: "c", Addr: "127.0.0.1:17002", Role: RoleMaster, Slots: []SlotRange{{10923, 16383}}, Health: "online"},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("topology:\n%v\nwant\n%v", got, want)
	}
}

func TestParseClusterNodes(t *testing.T) {
	s := "66e7 127.0.0.1:17000@27000 myself,master - 0 0 1 connected 0-5460 [5461->-bcdc]\n" +
		"bcdc 127.0.0.1:17001@27001,node-b master - 0 1796097500952 2 connected 5461-10922 12000\n" +
		"a18c 127.0.0.1:17002@27002 master,fail - 0 1796097501961 3 disconnected 10923-11999 12001-16383\n" +
		"e5f1 127.0.0.1:17003@27003 slave 66e7 0 1796097501961 1 connected\n" +
		"f001 127.0.0.1:17004@27004 slave,fail? bcdc 0 0 2 connected\n"
	got := sortTopology(parseClusterNodes(s))
	want := []ClusterNode{
		{ID: "66e7", Addr: "127.0.0.1:17000", Role: RoleMaster, Slots: []SlotRange{{0, 5460}}, Health: "online"},
		{ID: "e5f1", Addr: "127.0.0.1:17003", Role: RoleReplica, Primary: "127.0.0.1:17000", Health: "online"},
		{ID: "bcdc", Addr: "127.0.0.1:17001", Role: RoleMaster, Slots: []SlotRange{{5461, 10922}, {12000, 12000}}, Health: "online"},
		{ID: "f001", Addr: "127.0.0.1:17004", Role: RoleReplica, Primary: "127.0.0.1:17001", Health: "suspected"},
		{ID: "a18c", Addr: "127.0.0.1:17002", Role: RoleMaster, Slots: []SlotRange{{10923, 11999}, {12001, 16383}}, Health: "failed"},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("topology:\n%v\nwant\n%v", got, want)
	}
}

// TestParseTopologyDropsBadSlots: a slot range outside the cluster's
// 16384 slots, or one that ends before it starts, is dropped by both
// parsers; the node and its good ranges stay.
func TestParseTopologyDropsBadSlots(t *testing.T) {
	want := []SlotRange{{0, 0}, {16383, 16383}}

	flat := []any{
		int64(0), int64(0),
		int64(1 << 40), int64(1<<40 + 5), // beyond int32 and the slots
		int64(-1), int64(3),
		int64(20), int64(10),
		int64(16000), int64(16384),
		int64(16383), int64(16383),
	}
	raw := []any{map[any]any{"slots": flat, "nodes": []any{
		map[any]any{"id": "a", "endpoint": "127.0.0.1", "port": int64(17000), "role": "master", "health": "online"},
	}}}
	got := sortTopology(parseShards(raw))
	if len(got) != 1 || fmt.Sprint(got[0].Slots) != fmt.Sprint(want) {
		t.Fatalf("CLUSTER SHARDS: %+v, want slots %v", got, want)
	}

	s := "66e7 127.0.0.1:17000@27000 myself,master - 0 0 1 connected " +
		"0 1099511627776-1099511627781 -1-3 20-10 16000-16384 99999999999999999999 16383\n"
	got = sortTopology(parseClusterNodes(s))
	if len(got) != 1 || fmt.Sprint(got[0].Slots) != fmt.Sprint(want) {
		t.Fatalf("CLUSTER NODES: %+v, want slots %v", got, want)
	}
}

// fakeReplyErr is a server error reply (go-redis's Error interface).
type fakeReplyErr string

func (e fakeReplyErr) Error() string { return string(e) }
func (fakeReplyErr) RedisError()     {}

func TestClassifyRefusals(t *testing.T) {
	cases := []struct {
		err  error
		is   error
		want string
	}{
		{fakeReplyErr("NOPERM User lode-ro has no permissions to run the 'slowlog|get' command"), ErrNoPerm, "the ACL user may not run SLOWLOG"},
		{fakeReplyErr("NOPERM this user has no permissions to run the 'slowlog' command or its subcommand"), ErrNoPerm, "the ACL user may not run SLOWLOG"},
		{fakeReplyErr("ERR unknown command 'LATENCY', with args beginning with: 'latest' "), ErrUnsupported, "SLOWLOG is not supported by this server"},
		{fakeReplyErr("ERR unknown subcommand 'shards'. Try CLUSTER HELP."), ErrUnsupported, "SLOWLOG is not supported by this server"},
	}
	for _, c := range cases {
		err := classify("SLOWLOG", c.err)
		if !errors.Is(err, c.is) || err.Error() != c.want || !errors.Is(err, c.err) {
			t.Errorf("classify(%q) = %v", c.err, err)
		}
	}
	other := fakeReplyErr("ERR syntax error")
	if err := classify("X", other); !errors.Is(err, other) || err.Error() != string(other) {
		t.Errorf("other error changed: %v", err)
	}
	if err := classify("X", context.Canceled); !errors.Is(err, context.Canceled) || err.Error() != context.Canceled.Error() {
		t.Errorf("network error changed: %v", err)
	}
}

func TestNodeErrorsMessage(t *testing.T) {
	err := &NodeErrors{Nodes: 3, Failed: map[string]error{"b:2": errors.New("refused"), "a:1": errors.New("timeout")}}
	if got := err.Error(); got != "2 of 3 nodes failed: a:1: timeout (and 1 more)" {
		t.Fatalf("%q", got)
	}
	if !errors.Is(err, err.Failed["b:2"]) {
		t.Fatal("does not unwrap")
	}
}

// miniredis answers neither CLIENT LIST nor SLOWLOG / LATENCY: the
// refusals read clearly, and a NOPERM says which command.
func TestAdminRefusalsOnMiniredis(t *testing.T) {
	s, cl, _ := newMini(t, false)
	ctx := context.Background()
	must(t, cl.Ping(ctx))
	if _, err := cl.Clients(ctx, ""); !errors.Is(err, ErrUnsupported) || err.Error() != "CLIENT LIST is not supported by this server" {
		t.Fatalf("CLIENT LIST: %v", err)
	}
	if _, err := cl.Latency(ctx, ""); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("LATENCY: %v", err)
	}
	s.SetError("NOPERM User lode-ro has no permissions to run the 'slowlog|get' command")
	if _, err := cl.SlowLog(ctx, "", 128); !errors.Is(err, ErrNoPerm) || err.Error() != "the ACL user may not run SLOWLOG" {
		t.Fatalf("SLOWLOG: %v", err)
	}
	s.SetError("NOPERM User lode-ro has no permissions to run the 'info' command")
	if _, err := cl.Info(ctx, ""); !errors.Is(err, ErrNoPerm) || err.Error() != "the ACL user may not run INFO" {
		t.Fatalf("INFO: %v", err)
	}
	s.SetError("")
	// miniredis answers INFO with a few sections.
	in, err := cl.Info(ctx, "")
	if err != nil || in.Node != "" || in.Topology != nil {
		t.Fatalf("INFO: %+v %v", in, err)
	}
}

func TestKillClientReadOnly(t *testing.T) {
	_, cl, rec := newMini(t, true)
	if err := cl.KillClient(context.Background(), "", 7); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("err = %v", err)
	}
	if n := rec.names(); len(n) != 0 {
		t.Fatalf("commands sent: %v", n)
	}
}

func TestBigKeys(t *testing.T) {
	s, cl, rec := newMini(t, false)
	for i := range 1234 {
		must(t, s.Set(fmt.Sprintf("k:%04d", i), "x"))
	}
	must(t, s.Set("big:string", strings.Repeat("x", 100_000)))
	for i := range 3000 {
		_, err := s.Push("big:list", fmt.Sprintf("element-%d", i))
		must(t, err)
	}
	for i := range 500 {
		s.HSet("big:hash", fmt.Sprintf("f%d", i), strings.Repeat("v", 40))
	}
	ctx := context.Background()
	var reports []BigKeysReport
	rep, err := cl.BigKeys(ctx, BigKeysOptions{Rate: -1}, func(r BigKeysReport) { reports = append(reports, r) })
	if err != nil {
		t.Fatal(err)
	}
	if rep.Scanned != 1237 || !rep.Complete || rep.Limit != DefaultBigKeysLimit || len(rep.Top) != DefaultBigKeysTop {
		t.Fatalf("report: scanned %d complete %v limit %d top %d", rep.Scanned, rep.Complete, rep.Limit, len(rep.Top))
	}
	names := []string{}
	for _, k := range rep.Top[:3] {
		names = append(names, k.Key+"/"+k.Type)
	}
	if got := strings.Join(names, " "); got != "big:string/string big:list/list big:hash/hash" &&
		got != "big:list/list big:string/string big:hash/hash" {
		t.Fatalf("largest: %s (%v)", got, rep.Top[:3])
	}
	for i, k := range rep.Top {
		if k.Type == "" || k.Size <= 0 || i > 0 && k.Size > rep.Top[i-1].Size {
			t.Fatalf("top %d: %+v", i, rep.Top)
		}
	}
	if len(reports) == 0 || reports[len(reports)-1].Scanned != rep.Scanned {
		t.Fatalf("progress: %+v", reports)
	}
	// MEMORY USAGE without SAMPLES (the server default, 5); never KEYS.
	scans, mems := 0, 0
	for _, c := range rec.cmds {
		switch {
		case strings.HasPrefix(c, "keys"):
			t.Fatalf("KEYS was sent: %s", c)
		case strings.HasPrefix(c, "scan"):
			scans++
		case strings.HasPrefix(c, "memoryusage"):
			mems++
			if strings.Contains(c, "samples") {
				t.Fatalf("MEMORY USAGE with SAMPLES: %s", c)
			}
		}
	}
	if scans == 0 || mems != 1237 {
		t.Fatalf("%d SCAN, %d MEMORY USAGE", scans, mems)
	}

	// A limit below the keyspace samples that many keys, not complete.
	rep, err = cl.BigKeys(ctx, BigKeysOptions{Limit: 1000, Top: 5, Rate: -1}, nil)
	if err != nil || rep.Scanned != 1000 || rep.Complete || len(rep.Top) != 5 {
		t.Fatalf("limited: %+v %v", rep, err)
	}
}

// A cancelled run stops at once and leaves no goroutine behind (a
// cancel between batches is covered by the integration tests: miniredis
// answers SCAN in one step).
func TestBigKeysCancel(t *testing.T) {
	s, cl, _ := newMini(t, false)
	for i := range 600 {
		must(t, s.Set(fmt.Sprintf("k:%04d", i), "x"))
	}
	ctx := context.Background()
	must(t, cl.Ping(ctx))
	before := runtime.NumGoroutine()
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	rep, err := cl.BigKeys(cctx, BigKeysOptions{}, nil)
	if !errors.Is(err, context.Canceled) || rep.Scanned != 0 {
		t.Fatalf("cancelled: %+v %v", rep, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > before {
		t.Fatalf("%d goroutines left behind", n-before)
	}
}

func TestPace(t *testing.T) {
	ctx := context.Background()
	start := time.Now()
	if err := pace(ctx, start, 500, 10_000); err != nil { // due after 50 ms
		t.Fatal(err)
	}
	if took := time.Since(start); took < 45*time.Millisecond {
		t.Fatalf("paced %s", took)
	}
	// Behind schedule or no cap: no wait.
	t0 := time.Now()
	must(t, pace(ctx, start.Add(-time.Hour), 500, 10_000))
	must(t, pace(ctx, start, 1_000_000, -1))
	if time.Since(t0) > 20*time.Millisecond {
		t.Fatal("waited without need")
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := pace(cctx, time.Now(), 1000, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled pace: %v", err)
	}
}

func TestAddBig(t *testing.T) {
	top := addBig(nil, []BigKey{{Key: "a", Size: 10}, {Key: "b", Size: 30}, {Key: "c", Size: 20}}, 2)
	if fmt.Sprint(top) != "[{b  30} {c  20}]" {
		t.Fatalf("%v", top)
	}
	top[0].Type = "hash"
	// A key seen again keeps its type and takes the new size; ties sort
	// by name.
	top = addBig(top, []BigKey{{Key: "b", Size: 5}, {Key: "d", Size: 20}}, 2)
	if fmt.Sprint(top) != "[{c  20} {d  20}]" {
		t.Fatalf("%v", top)
	}
	top = addBig(top, []BigKey{{Key: "x", Size: 99}, {Key: "x", Size: 99}}, 3)
	if fmt.Sprint(top) != "[{x  99} {c  20} {d  20}]" {
		t.Fatalf("duplicates: %v", top)
	}
}
