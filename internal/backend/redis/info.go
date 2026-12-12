package redis

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// ServerInfo is the content of the Info tab: one node's INFO (the default
// sections, which every version since 6.2 answers to a bare INFO) and, in
// cluster mode, the topology. Numbers are -1 when the server did not
// report them.
type ServerInfo struct {
	// Node is the node read in cluster mode ("" in standalone mode).
	Node string
	// Version is "7.4.1" or "valkey 8.0.1".
	Version string
	// Mode is redis_mode: standalone, cluster or sentinel.
	Mode string
	// Role is "master" or "replica".
	Role string
	// Primary is a replica's master (host:port), PrimaryLink its link
	// status (up / down).
	Primary     string
	PrimaryLink string
	// Replicas are a master's connected replicas.
	Replicas []Replica
	Uptime   time.Duration

	UsedMemory      int64
	UsedMemoryHuman string
	// MaxMemory is 0 when there is no limit.
	MaxMemory       int64
	MaxMemoryPolicy string
	// Fragmentation is mem_fragmentation_ratio; -1 when unknown.
	Fragmentation float64

	OpsPerSec        int64
	ConnectedClients int64
	BlockedClients   int64
	Hits             int64
	Misses           int64
	Evicted          int64
	Expired          int64

	// Keyspace has one entry per database with keys.
	Keyspace []DBInfo

	// RDBLastSave is the last successful save (zero when unknown).
	RDBLastSave time.Time
	// RDBStatus is rdb_last_bgsave_status (ok / err).
	RDBStatus string
	// RDBChanges are the writes since the last save.
	RDBChanges int64
	RDBSaving  bool
	AOFEnabled bool
	// AOFStatus is the last write's status, or the last rewrite's when
	// writes are ok.
	AOFStatus    string
	AOFRewriting bool

	// Topology lists the cluster's nodes (cluster mode); TopologyErr says
	// why it could not be read.
	Topology    []ClusterNode
	TopologyErr error
}

// Replica is a connected replica of a master (INFO replication).
type Replica struct {
	Addr   string
	State  string
	Offset int64
	// Lag is seconds since the replica's last ACK; -1 when unknown.
	Lag int64
}

// DBInfo is one database of INFO keyspace.
type DBInfo struct {
	DB      int
	Keys    int64
	Expires int64
	// AvgTTL is the average TTL of keys with an expiry (0 when none).
	AvgTTL time.Duration
}

// ClusterNode is one node of the cluster topology.
type ClusterNode struct {
	ID   string
	Addr string
	// Role is "master" or "replica".
	Role string
	// Primary is a replica's master address.
	Primary string
	Slots   []SlotRange
	// Health is "online", "failed" or "loading" (CLUSTER SHARDS); from
	// CLUSTER NODES "online", "failed", "suspected" or "disconnected".
	Health string
}

// SlotRange is an inclusive range of hash slots.
type SlotRange struct{ From, To int }

// Info implements Admin.
func (c *Client) Info(ctx context.Context, node string) (*ServerInfo, error) {
	n, err := c.pick(ctx, node)
	if err != nil {
		return nil, err
	}
	s, err := n.cl.Do(ctx, "info").Text()
	if err != nil {
		return nil, classify("INFO", err)
	}
	in := parseInfo(s)
	in.Node = n.addr
	if c.cluster {
		in.Topology, in.TopologyErr = topology(ctx, n.cl)
	}
	return in, nil
}

// parseInfo reads the INFO reply.
func parseInfo(s string) *ServerInfo {
	f := map[string]string{}
	in := &ServerInfo{}
	sc := bufio.NewScanner(strings.NewReader(s))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		if db, ok := dbIndex(k); ok {
			in.Keyspace = append(in.Keyspace, parseKeyspace(db, v))
			continue
		}
		if isReplicaLine(k) {
			in.Replicas = append(in.Replicas, parseReplica(v))
			continue
		}
		f[k] = v
	}
	num := func(k string) int64 {
		n, err := strconv.ParseInt(f[k], 10, 64)
		if err != nil {
			return -1
		}
		return n
	}
	in.Version = f["redis_version"]
	if v := f["valkey_version"]; v != "" {
		in.Version = "valkey " + v
	}
	in.Mode = cmp.Or(f["redis_mode"], f["server_mode"])
	switch f["role"] {
	case "master":
		in.Role = RoleMaster
	case "slave":
		in.Role = RoleReplica
		if h := f["master_host"]; h != "" {
			in.Primary = net.JoinHostPort(h, f["master_port"])
		}
		in.PrimaryLink = f["master_link_status"]
	}
	in.Uptime = -1
	if n := num("uptime_in_seconds"); n >= 0 {
		in.Uptime = time.Duration(n) * time.Second
	}
	in.UsedMemory = num("used_memory")
	in.UsedMemoryHuman = f["used_memory_human"]
	in.MaxMemory = num("maxmemory")
	in.MaxMemoryPolicy = f["maxmemory_policy"]
	in.Fragmentation = -1
	if r, err := strconv.ParseFloat(f["mem_fragmentation_ratio"], 64); err == nil {
		in.Fragmentation = r
	}
	in.OpsPerSec = num("instantaneous_ops_per_sec")
	in.ConnectedClients = num("connected_clients")
	in.BlockedClients = num("blocked_clients")
	in.Hits = num("keyspace_hits")
	in.Misses = num("keyspace_misses")
	in.Evicted = num("evicted_keys")
	in.Expired = num("expired_keys")
	if t := num("rdb_last_save_time"); t > 0 {
		in.RDBLastSave = time.Unix(t, 0)
	}
	in.RDBStatus = f["rdb_last_bgsave_status"]
	in.RDBChanges = num("rdb_changes_since_last_save")
	in.RDBSaving = f["rdb_bgsave_in_progress"] == "1"
	in.AOFEnabled = f["aof_enabled"] == "1"
	in.AOFStatus = f["aof_last_write_status"]
	if in.AOFStatus == "ok" || in.AOFStatus == "" {
		in.AOFStatus = cmp.Or(f["aof_last_bgrewrite_status"], in.AOFStatus)
	}
	in.AOFRewriting = f["aof_rewrite_in_progress"] == "1"
	slices.SortFunc(in.Keyspace, func(a, b DBInfo) int { return a.DB - b.DB })
	return in
}

// dbIndex reports whether k is a keyspace line ("db3") and its number.
func dbIndex(k string) (int, bool) {
	rest, ok := strings.CutPrefix(k, "db")
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(rest)
	return n, err == nil && n >= 0
}

// isReplicaLine reports whether k is "slave0", "slave1", ….
func isReplicaLine(k string) bool {
	rest, ok := strings.CutPrefix(k, "slave")
	if !ok || rest == "" {
		return false
	}
	_, err := strconv.Atoi(rest)
	return err == nil
}

// attrs parses "a=1,b=2".
func attrs(v string) map[string]string {
	out := map[string]string{}
	for p := range strings.SplitSeq(v, ",") {
		k, val, _ := strings.Cut(p, "=")
		out[k] = val
	}
	return out
}

// parseKeyspace reads "keys=2146,expires=492,avg_ttl=72816915".
func parseKeyspace(db int, v string) DBInfo {
	a := attrs(v)
	d := DBInfo{DB: db}
	d.Keys, _ = strconv.ParseInt(a["keys"], 10, 64)
	d.Expires, _ = strconv.ParseInt(a["expires"], 10, 64)
	ms, _ := strconv.ParseInt(a["avg_ttl"], 10, 64)
	d.AvgTTL = time.Duration(ms) * time.Millisecond
	return d
}

// parseReplica reads "ip=10.0.0.2,port=6379,state=online,offset=…,lag=0".
func parseReplica(v string) Replica {
	a := attrs(v)
	r := Replica{State: a["state"], Offset: -1, Lag: -1}
	if a["ip"] != "" {
		r.Addr = net.JoinHostPort(a["ip"], a["port"])
	}
	if n, err := strconv.ParseInt(a["offset"], 10, 64); err == nil {
		r.Offset = n
	}
	if n, err := strconv.ParseInt(a["lag"], 10, 64); err == nil {
		r.Lag = n
	}
	return r
}

// topology reads the cluster's nodes from cl: CLUSTER SHARDS (Redis 7+),
// CLUSTER NODES on older servers.
func topology(ctx context.Context, cl goredis.UniversalClient) ([]ClusterNode, error) {
	raw, err := cl.Do(ctx, "cluster", "shards").Result()
	if err == nil {
		return sortTopology(parseShards(raw)), nil
	}
	if err = classify("CLUSTER SHARDS", err); !errors.Is(err, ErrUnsupported) {
		return nil, err
	}
	s, err := cl.Do(ctx, "cluster", "nodes").Text()
	if err != nil {
		return nil, classify("CLUSTER NODES", err)
	}
	return sortTopology(parseClusterNodes(s)), nil
}

// fields reads a RESP3 map or a RESP2 flat list of names and values.
func fields(v any) map[string]any {
	out := map[string]any{}
	switch x := v.(type) {
	case map[any]any:
		for k, val := range x {
			out[toString(k)] = val
		}
	case map[string]any:
		return x
	case []any:
		for i := 0; i+1 < len(x); i += 2 {
			out[toString(x[i])] = x[i+1]
		}
	}
	return out
}

// parseShards reads CLUSTER SHARDS: per shard its slot ranges (flat
// start, end pairs) and nodes.
func parseShards(raw any) []ClusterNode {
	list, _ := raw.([]any)
	var out []ClusterNode
	for _, sh := range list {
		f := fields(sh)
		var slots []SlotRange
		flat, _ := f["slots"].([]any)
		for i := 0; i+1 < len(flat); i += 2 {
			if r, ok := slotRange(toInt(flat[i]), toInt(flat[i+1])); ok {
				slots = append(slots, r)
			}
		}
		nodes, _ := f["nodes"].([]any)
		start := len(out)
		master := ""
		for _, n := range nodes {
			nf := fields(n)
			host := toString(nf["endpoint"])
			if host == "" || host == "?" {
				host = toString(nf["ip"])
			}
			port := toInt(nf["port"])
			if port == 0 {
				port = toInt(nf["tls-port"])
			}
			cn := ClusterNode{
				ID:     toString(nf["id"]),
				Addr:   net.JoinHostPort(host, strconv.FormatInt(port, 10)),
				Role:   RoleReplica,
				Health: toString(nf["health"]),
			}
			if toString(nf["role"]) == "master" {
				cn.Role, cn.Slots = RoleMaster, slots
				master = cn.Addr
			}
			out = append(out, cn)
		}
		for i := start; i < len(out); i++ {
			if out[i].Role == RoleReplica {
				out[i].Primary = master
			}
		}
	}
	return out
}

// parseClusterNodes reads CLUSTER NODES: "<id> <ip:port@cport[,host]>
// <flags> <master> <ping> <pong> <epoch> <link> <slot>…" per line.
func parseClusterNodes(s string) []ClusterNode {
	var out []ClusterNode
	masters := map[string]string{} // master id per node index
	byID := map[string]string{}    // id → addr
	for line := range strings.SplitSeq(s, "\n") {
		p := strings.Fields(line)
		if len(p) < 8 {
			continue
		}
		addr, _, _ := strings.Cut(p[1], "@")
		addr, _, _ = strings.Cut(addr, ",")
		flags := strings.Split(p[2], ",")
		cn := ClusterNode{ID: p[0], Addr: addr, Role: RoleReplica, Health: "online"}
		if slices.Contains(flags, "master") {
			cn.Role = RoleMaster
		}
		switch {
		case slices.Contains(flags, "fail"):
			cn.Health = "failed"
		case slices.Contains(flags, "fail?"):
			cn.Health = "suspected"
		case p[7] != "connected":
			cn.Health = "disconnected"
		}
		for _, sl := range p[8:] {
			if strings.HasPrefix(sl, "[") {
				continue // a slot being migrated or imported
			}
			from, to, rng := strings.Cut(sl, "-")
			a, err1 := strconv.ParseInt(from, 10, 64)
			b, err2 := a, error(nil)
			if rng {
				b, err2 = strconv.ParseInt(to, 10, 64)
			}
			if err1 != nil || err2 != nil {
				continue
			}
			if r, ok := slotRange(a, b); ok {
				cn.Slots = append(cn.Slots, r)
			}
		}
		if p[3] != "-" {
			masters[cn.ID] = p[3]
		}
		byID[cn.ID] = cn.Addr
		out = append(out, cn)
	}
	for i := range out {
		if m := masters[out[i].ID]; m != "" {
			out[i].Primary = byID[m]
		}
	}
	return out
}

// maxSlot is the last of a Redis Cluster's 16384 hash slots.
const maxSlot = 16383

// slotRange checks a slot range read from the server before narrowing
// it to int: both ends within 0..maxSlot, from not after to. A range
// outside that is no slot of the cluster and is dropped.
func slotRange(from, to int64) (SlotRange, bool) {
	if from < 0 || from > maxSlot || to < from || to > maxSlot {
		return SlotRange{}, false
	}
	return SlotRange{From: int(from), To: int(to)}, true
}

// sortTopology orders masters by their first slot (slotless ones last),
// each followed by its replicas by address.
func sortTopology(nodes []ClusterNode) []ClusterNode {
	first := func(n ClusterNode) int {
		if len(n.Slots) == 0 {
			return 1 << 20
		}
		return n.Slots[0].From
	}
	for i := range nodes {
		slices.SortFunc(nodes[i].Slots, func(a, b SlotRange) int { return a.From - b.From })
	}
	masterOf := func(n ClusterNode) (ClusterNode, bool) {
		if n.Role == RoleMaster {
			return n, true
		}
		for _, m := range nodes {
			if m.Role == RoleMaster && m.Addr == n.Primary {
				return m, true
			}
		}
		return ClusterNode{}, false
	}
	slices.SortStableFunc(nodes, func(a, b ClusterNode) int {
		ma, okA := masterOf(a)
		mb, okB := masterOf(b)
		switch {
		case okA != okB:
			if okA {
				return -1
			}
			return 1
		case ma.Addr != mb.Addr:
			if c := cmp.Compare(first(ma), first(mb)); c != 0 {
				return c
			}
			return strings.Compare(ma.Addr, mb.Addr)
		case a.Role != b.Role:
			return strings.Compare(a.Role, b.Role) // master first
		}
		return strings.Compare(a.Addr, b.Addr)
	})
	return nodes
}
