package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aurelius15/lode/internal/backend/redis"
)

// Redis limits (SPEC §7.4).
const (
	defaultScanKeys = 100
	maxScanKeys     = 1000
	// scanCount is the COUNT hint of each SCAN step.
	scanCount = 1000
	// defaultItems / maxItems bound the items redis_get returns.
	defaultItems = redis.DefaultPage
	maxItems     = 1000
	// defaultSlowLog / maxSlowLog bound redis_slowlog.
	defaultSlowLog = 32
	maxSlowLog     = redis.DefaultSlowLog
)

// sideEffects are commands the read-only console policy lets through
// (their flags say neither write nor admin) that still act on the server
// or other clients: publishing reaches live subscribers, read-only scripts
// may publish, SCRIPT LOAD caches a script. lode mcp refuses them by name.
var sideEffects = map[string]string{
	"publish":    "publishes to subscribers",
	"spublish":   "publishes to subscribers",
	"eval_ro":    "runs a script",
	"evalsha_ro": "runs a script",
	"fcall_ro":   "runs a function",
	"script":     "manages scripts",
}

// instead names the tool to use for a console command lode mcp refuses.
var instead = map[string]string{
	"info":    " (use redis_info)",
	"slowlog": " (use redis_slowlog)",
}

// dbArg picks a Redis database.
type dbArg struct {
	DB *int `json:"db,omitempty" jsonschema:"database number (standalone servers only); default: the one in the connection's URL"`
}

type scanIn struct {
	connArg
	dbArg
	Match string `json:"match,omitempty" jsonschema:"glob pattern (SCAN MATCH), e.g. user:*; default *"`
	Limit int    `json:"limit,omitempty" jsonschema:"keys to return (default 100, at most 1000)"`
}

type keyOut struct {
	Key       string `json:"key"`
	Type      string `json:"type,omitempty" jsonschema:"string, list, set, zset, hash, stream, ReJSON-RL, ...; none when the key is gone"`
	TTLMs     *int64 `json:"ttl_ms,omitempty" jsonschema:"time to live; absent when the key does not expire"`
	SizeBytes *int64 `json:"size_bytes,omitempty" jsonschema:"MEMORY USAGE; absent when unknown"`
	Error     string `json:"error,omitempty"`
}

type scanOut struct {
	Keys []keyOut `json:"keys"`
	// Complete is set when the scan walked every key.
	Complete bool `json:"complete" jsonschema:"true when every matching key is listed; false when the limit or the time ran out"`
}

type getIn struct {
	connArg
	dbArg
	Key   string `json:"key"`
	Count int    `json:"count,omitempty" jsonschema:"items of a list, set, sorted set, hash or stream to return (default 100, at most 1000)"`
}

type itemOut struct {
	Index  *int64   `json:"index,omitempty" jsonschema:"list element index"`
	Field  string   `json:"field,omitempty" jsonschema:"hash field"`
	Member string   `json:"member,omitempty" jsonschema:"set or sorted set member"`
	Score  *float64 `json:"score,omitempty" jsonschema:"sorted set score"`
	ID     string   `json:"id,omitempty" jsonschema:"stream entry ID"`
	Value  string   `json:"value,omitempty" jsonschema:"list element or hash value"`
	Fields []string `json:"fields,omitempty" jsonschema:"stream entry fields and values, alternating"`
}

type streamGroupOut struct {
	Name          string `json:"name"`
	Consumers     int64  `json:"consumers"`
	Pending       int64  `json:"pending"`
	LastDelivered string `json:"last_delivered"`
	Lag           *int64 `json:"lag,omitempty"`
}

type getOut struct {
	Key  string `json:"key"`
	Type string `json:"type"`
	// Total is the number of items, or a string's length in bytes.
	Total *int64 `json:"total,omitempty" jsonschema:"items in the collection, or the string's length in bytes"`
	// Value is a string's or a JSON document's value.
	Value     string           `json:"value,omitempty" jsonschema:"a string's value (0x... hex when binary) or a JSON document"`
	Items     []itemOut        `json:"items,omitempty"`
	Groups    []streamGroupOut `json:"groups,omitempty" jsonschema:"a stream's consumer groups"`
	Truncated bool             `json:"truncated,omitempty" jsonschema:"more items exist than returned, or long values were cut"`
}

type commandIn struct {
	connArg
	dbArg
	Args []string `json:"args" jsonschema:"the command and its arguments, e.g. [\"HGETALL\", \"user:1\"]"`
}

type commandOut struct {
	// Reply is the command's reply: null, a number, a boolean, text or
	// an array; maps are arrays of [key, value] pairs.
	Reply     any  `json:"reply" jsonschema:"the reply: null, number, boolean, text or array (maps as [key, value] pairs)"`
	Truncated bool `json:"truncated,omitempty" jsonschema:"the reply was cut to fit"`
}

type nodeArg struct {
	Node string `json:"node,omitempty" jsonschema:"cluster node (host:port); default: one master"`
}

type infoIn struct {
	connArg
	nodeArg
}

type replicaOut struct {
	Addr   string `json:"addr"`
	State  string `json:"state"`
	Offset int64  `json:"offset"`
	LagS   *int64 `json:"lag_s,omitempty"`
}

type dbInfoOut struct {
	DB       int   `json:"db"`
	Keys     int64 `json:"keys"`
	Expires  int64 `json:"expires"`
	AvgTTLMs int64 `json:"avg_ttl_ms"`
}

type clusterNodeOut struct {
	ID      string   `json:"id"`
	Addr    string   `json:"addr"`
	Role    string   `json:"role"`
	Primary string   `json:"primary,omitempty"`
	Slots   []string `json:"slots,omitempty"`
	Health  string   `json:"health,omitempty"`
}

type infoOut struct {
	Node             string           `json:"node,omitempty"`
	Version          string           `json:"version"`
	Mode             string           `json:"mode"`
	Role             string           `json:"role"`
	Primary          string           `json:"primary,omitempty"`
	PrimaryLink      string           `json:"primary_link,omitempty"`
	Replicas         []replicaOut     `json:"replicas,omitempty"`
	UptimeS          int64            `json:"uptime_s"`
	UsedMemoryBytes  int64            `json:"used_memory_bytes"`
	MaxMemoryBytes   int64            `json:"max_memory_bytes" jsonschema:"0 when there is no limit"`
	MaxMemoryPolicy  string           `json:"max_memory_policy,omitempty"`
	Fragmentation    *float64         `json:"fragmentation,omitempty"`
	OpsPerSec        int64            `json:"ops_per_sec"`
	ConnectedClients int64            `json:"connected_clients"`
	BlockedClients   int64            `json:"blocked_clients"`
	KeyspaceHits     int64            `json:"keyspace_hits"`
	KeyspaceMisses   int64            `json:"keyspace_misses"`
	EvictedKeys      int64            `json:"evicted_keys"`
	ExpiredKeys      int64            `json:"expired_keys"`
	Keyspace         []dbInfoOut      `json:"keyspace,omitempty"`
	RDBLastSave      string           `json:"rdb_last_save,omitempty"`
	RDBStatus        string           `json:"rdb_status,omitempty"`
	RDBChanges       int64            `json:"rdb_changes_since_save"`
	RDBSaving        bool             `json:"rdb_saving,omitempty"`
	AOFEnabled       bool             `json:"aof_enabled"`
	AOFStatus        string           `json:"aof_status,omitempty"`
	AOFRewriting     bool             `json:"aof_rewriting,omitempty"`
	Cluster          []clusterNodeOut `json:"cluster,omitempty"`
	ClusterError     string           `json:"cluster_error,omitempty"`
}

type slowLogIn struct {
	connArg
	nodeArg
	Count int `json:"count,omitempty" jsonschema:"entries per node (default 32, at most 128)"`
}

type slowEntryOut struct {
	Node       string   `json:"node,omitempty"`
	ID         int64    `json:"id"`
	Time       string   `json:"time"`
	DurationUs int64    `json:"duration_us"`
	Args       []string `json:"args"`
	ClientAddr string   `json:"client_addr,omitempty"`
	ClientName string   `json:"client_name,omitempty"`
}

type slowLogOut struct {
	Entries   []slowEntryOut `json:"entries"`
	Truncated bool           `json:"truncated,omitempty" jsonschema:"more entries exist than listed"`
}

func (s *Server) addRedisTools() {
	addTool(s, "redis_scan",
		"Find Redis keys with SCAN (never KEYS, so the server is not blocked) and show each key's "+
			"type, TTL and memory size. In cluster mode every master is scanned.",
		func(ctx context.Context, in scanIn) (scanOut, error) {
			r, err := s.redisClient(ctx, in.Connection, in.DB)
			if err != nil {
				return scanOut{}, err
			}
			match := in.Match
			if match == "" {
				match = "*"
			}
			limit := clamp(in.Limit, defaultScanKeys, maxScanKeys)
			keys, complete, err := s.scan(ctx, r, match, limit)
			if err != nil {
				return scanOut{}, err
			}
			out := scanOut{Keys: []keyOut{}, Complete: complete}
			if len(keys) == 0 {
				return out, nil
			}
			mctx, cancel := s.withTimeout(ctx)
			defer cancel()
			metas, err := r.Meta(mctx, keys)
			if err != nil {
				return scanOut{}, timeoutErr(mctx, err, s.timeout)
			}
			var b budget
			for _, m := range metas {
				k := keyOut{Key: m.Key, Type: m.Type, SizeBytes: known(m.Size), Error: errText(m.Err)}
				k.Key, _ = capText(k.Key)
				if m.TTL != redis.NoTTL && m.TTL >= 0 {
					ms := m.TTL.Milliseconds()
					k.TTLMs = &ms
				}
				if !b.fits(k) {
					out.Complete = false
					break
				}
				out.Keys = append(out.Keys, k)
			}
			return out, nil
		})

	addTool(s, "redis_get",
		"Read a Redis key's value, by type: a string or JSON document, or the first items of a list, "+
			"set, sorted set (with scores), hash or stream (with its consumer groups).",
		func(ctx context.Context, in getIn) (getOut, error) {
			r, err := s.redisClient(ctx, in.Connection, in.DB)
			if err != nil {
				return getOut{}, err
			}
			ctx, cancel := s.withTimeout(ctx)
			defer cancel()
			v, next, err := r.Value(ctx, in.Key, redis.ValuePage{Count: clamp(in.Count, defaultItems, maxItems)})
			if err != nil {
				if errors.Is(err, redis.ErrNoKey) {
					return getOut{}, fmt.Errorf("no such key")
				}
				return getOut{}, timeoutErr(ctx, err, s.timeout)
			}
			return value(v, next), nil
		})

	addTool(s, "redis_command",
		"Run one Redis command, as in redis-cli, through lode's console policy: commands flagged "+
			"write, admin or dangerous are refused, and so are blocking or connection-state commands "+
			"(KEYS, MONITOR, MULTI, SUBSCRIBE, SELECT, ...). Use the db argument instead of SELECT, "+
			"redis_scan instead of KEYS, redis_info and redis_slowlog for INFO and SLOWLOG.",
		func(ctx context.Context, in commandIn) (commandOut, error) {
			if len(in.Args) == 0 {
				return commandOut{}, errors.New("args is empty: give the command and its arguments")
			}
			if what, ok := sideEffects[strings.ToLower(in.Args[0])]; ok {
				return commandOut{}, fmt.Errorf("%s is refused: it %s, and lode mcp is read-only", redis.CommandName(in.Args), what)
			}
			r, err := s.redisClient(ctx, in.Connection, in.DB)
			if err != nil {
				return commandOut{}, err
			}
			ctx, cancel := s.withTimeout(ctx)
			defer cancel()
			p, err := r.Check(ctx, in.Args)
			if err != nil {
				return commandOut{}, timeoutErr(ctx, err, s.timeout)
			}
			switch p.Kind {
			case redis.PlanBlocked:
				return commandOut{}, errors.New(p.Reason)
			case redis.PlanReadOnly, redis.PlanConfirm:
				return commandOut{}, fmt.Errorf("%s is refused: lode mcp is read-only, and commands that "+
					"may write, administer the server or need a confirmation never run%s", p.Name, instead[strings.ToLower(in.Args[0])])
			case redis.PlanSubscribe:
				return commandOut{}, fmt.Errorf("%s streams messages, which lode mcp does not support", p.Name)
			case redis.PlanSelect:
				return commandOut{}, errors.New("SELECT is not supported: pass the database as the db argument")
			}
			rep, err := r.Exec(ctx, in.Args)
			if err != nil {
				return commandOut{}, timeoutErr(ctx, err, s.timeout)
			}
			if rep.Kind == redis.ReplyError {
				return commandOut{}, errors.New(rep.Str)
			}
			v, cut := reply(rep)
			v, dropped := fitReply(v)
			return commandOut{Reply: v, Truncated: cut || dropped}, nil
		})

	addTool(s, "redis_info",
		"Read a Redis server's INFO, parsed: version, role and replication, memory, clients, hit "+
			"rate, keyspace, persistence and, in cluster mode, the topology.",
		func(ctx context.Context, in infoIn) (infoOut, error) {
			r, err := s.redisClient(ctx, in.Connection, nil)
			if err != nil {
				return infoOut{}, err
			}
			ctx, cancel := s.withTimeout(ctx)
			defer cancel()
			si, err := r.Info(ctx, in.Node)
			if err != nil {
				return infoOut{}, timeoutErr(ctx, err, s.timeout)
			}
			return info(si), nil
		})

	addTool(s, "redis_slowlog",
		"Read the Redis slow log (SLOWLOG GET): the slowest recent commands with their duration and "+
			"client, newest first; every master in cluster mode.",
		func(ctx context.Context, in slowLogIn) (slowLogOut, error) {
			r, err := s.redisClient(ctx, in.Connection, nil)
			if err != nil {
				return slowLogOut{}, err
			}
			ctx, cancel := s.withTimeout(ctx)
			defer cancel()
			es, err := r.SlowLog(ctx, in.Node, clamp(in.Count, defaultSlowLog, maxSlowLog))
			if err != nil {
				return slowLogOut{}, timeoutErr(ctx, err, s.timeout)
			}
			out := slowLogOut{Entries: []slowEntryOut{}}
			var b budget
			for _, e := range es {
				args := make([]string, len(e.Args))
				for i, a := range e.Args {
					args[i], _ = bytesText([]byte(a))
				}
				se := slowEntryOut{
					Node: e.Node, ID: e.ID, Time: e.Time.UTC().Format(time.RFC3339), DurationUs: e.Duration.Microseconds(),
					Args: args, ClientAddr: e.ClientAddr, ClientName: e.ClientName,
				}
				if !b.fits(se) {
					out.Truncated = true
					break
				}
				out.Entries = append(out.Entries, se)
			}
			return out, nil
		})
}

// scan runs SCAN steps until limit keys are found, the scan ends or
// defaults.timeout runs out. complete reports whether it walked every key.
func (s *Server) scan(ctx context.Context, r redis.Redis, match string, limit int) (keys []string, complete bool, err error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	seen := map[string]bool{}
	var cur redis.ScanCursor
	for {
		ks, next, err := r.Scan(ctx, cur, match, scanCount)
		if err != nil {
			if len(keys) > 0 && ctx.Err() != nil {
				// Out of time: return what was found.
				return keys, false, nil
			}
			return nil, false, timeoutErr(ctx, err, s.timeout)
		}
		for _, k := range ks {
			if seen[k] {
				continue
			}
			if len(keys) == limit {
				return keys, false, nil
			}
			seen[k] = true
			keys = append(keys, k)
		}
		cur = next
		if cur.Done() {
			return keys, true, nil
		}
	}
}

// value converts a key's value page.
func value(v redis.Value, next redis.ValuePage) getOut {
	out := getOut{Key: v.Key, Type: v.Type, Total: known(v.Total), Truncated: !next.Done && len(v.Items) > 0}
	if v.Bytes != nil {
		var cut bool
		out.Value, cut = bytesText(v.Bytes)
		out.Truncated = out.Truncated || cut || v.Truncated
	}
	var b budget
	for _, it := range v.Items {
		var o itemOut
		var c1, c2 bool
		switch v.Type {
		case redis.TypeList:
			idx := it.Index
			o.Index = &idx
			o.Value, c1 = bytesText(it.Value)
		case redis.TypeHash:
			o.Field, c1 = capText(it.Field)
			o.Value, c2 = bytesText(it.Value)
		case redis.TypeSet:
			o.Member, c1 = capText(it.Field)
		case redis.TypeZSet:
			o.Member, c1 = capText(it.Field)
			score := it.Score
			o.Score = &score
		case redis.TypeStream:
			o.ID = it.Field
			o.Fields = make([]string, len(it.Entry))
			for i, f := range it.Entry {
				var c bool
				o.Fields[i], c = capText(f)
				c1 = c1 || c
			}
		default:
			o.Field, c1 = capText(it.Field)
			o.Value, c2 = bytesText(it.Value)
		}
		if !b.fits(o) {
			out.Truncated = true
			break
		}
		out.Truncated = out.Truncated || c1 || c2
		out.Items = append(out.Items, o)
	}
	for _, g := range v.Groups {
		out.Groups = append(out.Groups, streamGroupOut{
			Name: g.Name, Consumers: g.Consumers, Pending: g.Pending, LastDelivered: g.LastDelivered, Lag: known(g.Lag),
		})
	}
	return out
}

// reply converts a console reply; the bool reports whether a long value
// was cut.
func reply(r redis.Reply) (any, bool) {
	switch r.Kind {
	case redis.ReplyNil:
		return nil, false
	case redis.ReplyInt:
		return r.Int, false
	case redis.ReplyDouble:
		return finite(r.Float)
	case redis.ReplyBool:
		return r.Bool, false
	case redis.ReplyArray, redis.ReplySet:
		return elems(r.Elems)
	case redis.ReplyMap:
		pairs := make([]any, 0, len(r.Elems)/2)
		cut := false
		for i := 0; i+1 < len(r.Elems); i += 2 {
			p, c := elems(r.Elems[i : i+2])
			cut = cut || c
			pairs = append(pairs, p)
		}
		return pairs, cut
	default: // status, error, string, big number
		return bytesText([]byte(r.Str))
	}
}

func elems(rs []redis.Reply) ([]any, bool) {
	out := make([]any, len(rs))
	cut := false
	for i, e := range rs {
		var c bool
		out[i], c = reply(e)
		cut = cut || c
	}
	return out, cut
}

// fitReply keeps what of a reply fits the result limit, at any depth (an
// XREAD reply is one element holding every entry); the bool reports
// whether anything was dropped.
func fitReply(v any) (any, bool) {
	var b budget
	return trim(v, &b)
}

// trim keeps the start of v that fits b: whole scalars, and arrays cut
// where the budget ran out.
func trim(v any, b *budget) (any, bool) {
	arr, ok := v.([]any)
	if !ok {
		if !b.fits(v) {
			return nil, true
		}
		return v, false
	}
	out := make([]any, 0, len(arr))
	for _, e := range arr {
		t, full := trim(e, b)
		if full {
			if sub, ok := t.([]any); ok && len(sub) > 0 {
				out = append(out, sub)
			}
			return out, true
		}
		out = append(out, t)
	}
	return out, false
}

// info converts INFO.
func info(si *redis.ServerInfo) infoOut {
	out := infoOut{
		Node: si.Node, Version: si.Version, Mode: si.Mode, Role: si.Role,
		Primary: si.Primary, PrimaryLink: si.PrimaryLink,
		UptimeS:         int64(si.Uptime / time.Second),
		UsedMemoryBytes: si.UsedMemory, MaxMemoryBytes: si.MaxMemory, MaxMemoryPolicy: si.MaxMemoryPolicy,
		OpsPerSec: si.OpsPerSec, ConnectedClients: si.ConnectedClients, BlockedClients: si.BlockedClients,
		KeyspaceHits: si.Hits, KeyspaceMisses: si.Misses, EvictedKeys: si.Evicted, ExpiredKeys: si.Expired,
		RDBStatus: si.RDBStatus, RDBChanges: si.RDBChanges, RDBSaving: si.RDBSaving,
		AOFEnabled: si.AOFEnabled, AOFStatus: si.AOFStatus, AOFRewriting: si.AOFRewriting,
		ClusterError: errText(si.TopologyErr),
	}
	if si.Fragmentation >= 0 {
		f := si.Fragmentation
		out.Fragmentation = &f
	}
	if !si.RDBLastSave.IsZero() {
		out.RDBLastSave = si.RDBLastSave.UTC().Format(time.RFC3339)
	}
	for _, r := range si.Replicas {
		out.Replicas = append(out.Replicas, replicaOut{Addr: r.Addr, State: r.State, Offset: r.Offset, LagS: known(r.Lag)})
	}
	for _, d := range si.Keyspace {
		out.Keyspace = append(out.Keyspace, dbInfoOut{DB: d.DB, Keys: d.Keys, Expires: d.Expires, AvgTTLMs: d.AvgTTL.Milliseconds()})
	}
	for _, n := range si.Topology {
		co := clusterNodeOut{ID: n.ID, Addr: n.Addr, Role: n.Role, Primary: n.Primary, Health: n.Health}
		for _, sr := range n.Slots {
			if sr.From == sr.To {
				co.Slots = append(co.Slots, strconv.Itoa(sr.From))
			} else {
				co.Slots = append(co.Slots, fmt.Sprintf("%d-%d", sr.From, sr.To))
			}
		}
		out.Cluster = append(out.Cluster, co)
	}
	return out
}
