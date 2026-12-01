package redis

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// Admin is the Activity and Info tabs' part of the backend (SPEC §6.5,
// M7). Everything but KillClient only reads, and works on read-only
// connections: these are lode's own read paths, unlike the read-only
// console, which refuses CLIENT LIST, INFO and SLOWLOG (flagged admin /
// dangerous).
//
// node is a node address from Nodes in cluster mode; "" asks every node
// and merges the results (each carries its node). In standalone mode node
// is ignored. A command the ACL user may not run fails with an error
// matching ErrNoPerm ("the ACL user may not run SLOWLOG"); one the server
// does not know matches ErrUnsupported. In cluster mode a merged read that
// some nodes answered returns their results with a *NodeErrors.
type Admin interface {
	// Nodes lists the nodes lode can address: every master and replica
	// known to the cluster client (masters first, by address), or the
	// server itself in standalone mode.
	Nodes(ctx context.Context) ([]Node, error)
	// Clients reads CLIENT LIST.
	Clients(ctx context.Context, node string) ([]ClientEntry, error)
	// SlowLog reads SLOWLOG GET n, newest first (merged by time).
	SlowLog(ctx context.Context, node string, n int) ([]SlowEntry, error)
	// Latency reads LATENCY LATEST; it is empty while the latency monitor
	// is off (latency-monitor-threshold 0, the default).
	Latency(ctx context.Context, node string) ([]LatencyEvent, error)
	// KillClient closes connection id on node with CLIENT KILL ID; in
	// cluster mode node is required. It refuses on read-only connections
	// with ErrReadOnly.
	KillClient(ctx context.Context, node string, id int64) error
	// Info reads INFO of one node (in cluster mode "" is the first master
	// by address) and, in cluster mode, the topology (CLUSTER SHARDS,
	// CLUSTER NODES before Redis 7).
	Info(ctx context.Context, node string) (*ServerInfo, error)
	// BigKeys samples keys with SCAN and MEMORY USAGE and keeps the
	// largest (SPEC §6.5); see BigKeysOptions. progress is called after
	// every batch from the calling goroutine. When ctx ends it returns
	// what it found so far with ctx's error.
	BigKeys(ctx context.Context, o BigKeysOptions, progress func(BigKeysReport)) (BigKeysReport, error)
}

// Node is a server lode can address.
type Node struct {
	// Addr is host:port as the client reaches it.
	Addr string
	// Role is "master" or "replica" in cluster mode, "" in standalone
	// mode.
	Role string
}

// Node roles.
const (
	RoleMaster  = "master"
	RoleReplica = "replica"
)

// ClientEntry is one connection from CLIENT LIST.
type ClientEntry struct {
	// Node is the node the client is connected to (cluster mode).
	Node string
	ID   int64
	// Addr is the client's address, LAddr the server's side.
	Addr  string
	LAddr string
	Name  string
	// LibName and LibVer are set with CLIENT SETINFO (Redis 7.2+).
	LibName string
	LibVer  string
	User    string
	// Cmd is the last command ("client|list"; "NULL" before the first).
	Cmd   string
	Flags string
	// DB is the selected database; -1 when unknown.
	DB int
	// Age is how long the client is connected, Idle how long it has been
	// idle; -1 when unknown.
	Age  time.Duration
	Idle time.Duration
	// Fields holds every field in the server's order.
	Fields []Field
}

// Field is a name and value pair of a CLIENT LIST line.
type Field struct {
	Name  string
	Value string
}

// SlowEntry is one SLOWLOG entry.
type SlowEntry struct {
	Node     string
	ID       int64
	Time     time.Time
	Duration time.Duration
	// Args is the command as logged; Redis keeps at most 32 arguments of
	// 128 bytes each ("... (N more arguments)").
	Args       []string
	ClientAddr string
	ClientName string
}

// LatencyEvent is one LATENCY LATEST event.
type LatencyEvent struct {
	Node  string
	Event string
	// Time is the latest spike; Latest its latency, Max the highest
	// recorded.
	Time   time.Time
	Latest time.Duration
	Max    time.Duration
}

// ErrNoPerm matches errors of commands the ACL user may not run.
var ErrNoPerm = errors.New("no permission")

// ErrUnsupported matches errors of commands the server does not know
// (older versions, managed services that rename or disable them).
var ErrUnsupported = errors.New("not supported by this server")

// commandError explains a NOPERM or unknown-command reply.
type commandError struct {
	cmd  string
	kind error
	err  error
}

func (e *commandError) Error() string {
	if errors.Is(e.kind, ErrNoPerm) {
		return "the ACL user may not run " + e.cmd
	}
	return e.cmd + " is not supported by this server"
}

func (e *commandError) Is(target error) bool { return errors.Is(e.kind, target) }
func (e *commandError) Unwrap() error        { return e.err }

// classify turns NOPERM and unknown-command replies to cmd into clear
// errors.
func classify(cmd string, err error) error {
	if err == nil || !isRedisError(err) {
		return err
	}
	msg := err.Error()
	switch {
	case strings.HasPrefix(msg, "NOPERM"):
		return &commandError{cmd: cmd, kind: ErrNoPerm, err: err}
	case strings.HasPrefix(msg, "ERR unknown command"), strings.HasPrefix(msg, "ERR unknown subcommand"):
		return &commandError{cmd: cmd, kind: ErrUnsupported, err: err}
	}
	return err
}

// NodeErrors reports nodes that failed a merged cluster read while others
// answered; the results hold what the others returned.
type NodeErrors struct {
	// Nodes is how many nodes were asked.
	Nodes int
	// Failed maps a node address to its error.
	Failed map[string]error
}

func (e *NodeErrors) Error() string {
	addrs := slices.Sorted(maps.Keys(e.Failed))
	first := addrs[0]
	msg := fmt.Sprintf("%d of %d nodes failed: %s: %v", len(addrs), e.Nodes, first, e.Failed[first])
	if len(addrs) > 1 {
		msg += fmt.Sprintf(" (and %d more)", len(addrs)-1)
	}
	return msg
}

// Unwrap returns the nodes' errors.
func (e *NodeErrors) Unwrap() []error {
	out := make([]error, 0, len(e.Failed))
	for _, err := range e.Failed {
		out = append(out, err)
	}
	return out
}

// nodeClient is a node's own client.
type nodeClient struct {
	addr string
	role string
	cl   goredis.UniversalClient
}

// nodeClients returns the nodes to ask: every master and replica known to
// the cluster client (masters first, by address), or the client itself
// ("") in standalone mode.
func (c *Client) nodeClients(ctx context.Context) ([]nodeClient, error) {
	cl := c.client()
	cc, ok := cl.(*goredis.ClusterClient)
	if !ok {
		return []nodeClient{{cl: cl}}, nil
	}
	var (
		mu  sync.Mutex
		out []nodeClient
	)
	add := func(role string) func(context.Context, *goredis.Client) error {
		return func(_ context.Context, n *goredis.Client) error {
			mu.Lock()
			defer mu.Unlock()
			out = append(out, nodeClient{addr: n.Options().Addr, role: role, cl: n})
			return nil
		}
	}
	if err := cc.ForEachMaster(ctx, add(RoleMaster)); err != nil {
		return nil, err
	}
	if err := cc.ForEachSlave(ctx, add(RoleReplica)); err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b nodeClient) int {
		if a.role != b.role {
			return strings.Compare(a.role, b.role) // master < replica
		}
		return strings.Compare(a.addr, b.addr)
	})
	return slices.CompactFunc(out, func(a, b nodeClient) bool { return a.addr == b.addr }), nil
}

// pick returns the node to ask for node ("" = the first, a master).
func (c *Client) pick(ctx context.Context, node string) (nodeClient, error) {
	nodes, err := c.nodeClients(ctx)
	if err != nil {
		return nodeClient{}, err
	}
	if !c.cluster || node == "" {
		if len(nodes) == 0 {
			return nodeClient{}, errors.New("the cluster has no nodes")
		}
		return nodes[0], nil
	}
	for _, n := range nodes {
		if n.addr == node {
			return n, nil
		}
	}
	return nodeClient{}, fmt.Errorf("node %s is not part of the cluster (any more)", node)
}

// collect runs fn on node, or on every node when node is "" (cluster
// mode), and merges the results. When some nodes fail the others'
// results come with a *NodeErrors; when all fail, the first error (by
// address) is returned.
func collect[T any](ctx context.Context, c *Client, node string, fn func(ctx context.Context, n nodeClient) ([]T, error)) ([]T, error) {
	if !c.cluster || node != "" {
		n, err := c.pick(ctx, node)
		if err != nil {
			return nil, err
		}
		return fn(ctx, n)
	}
	nodes, err := c.nodeClients(ctx)
	if err != nil {
		return nil, err
	}
	type result struct {
		out []T
		err error
	}
	res := make([]result, len(nodes))
	var wg sync.WaitGroup
	for i, n := range nodes {
		wg.Go(func() {
			out, err := fn(ctx, n)
			res[i] = result{out, err}
		})
	}
	wg.Wait()
	var out []T
	failed := map[string]error{}
	var first error
	for i, r := range res {
		if r.err != nil {
			failed[nodes[i].addr] = r.err
			if first == nil {
				first = fmt.Errorf("%s: %w", nodes[i].addr, r.err)
			}
			continue
		}
		out = append(out, r.out...)
	}
	switch {
	case len(failed) == len(nodes) && first != nil:
		return nil, first
	case len(failed) > 0:
		return out, &NodeErrors{Nodes: len(nodes), Failed: failed}
	}
	return out, nil
}

// Nodes implements Admin.
func (c *Client) Nodes(ctx context.Context) ([]Node, error) {
	if !c.cluster {
		return []Node{{Addr: c.base.Addr}}, nil
	}
	nodes, err := c.nodeClients(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Node, len(nodes))
	for i, n := range nodes {
		out[i] = Node{Addr: n.addr, Role: n.role}
	}
	return out, nil
}

// Clients implements Admin.
func (c *Client) Clients(ctx context.Context, node string) ([]ClientEntry, error) {
	return collect(ctx, c, node, func(ctx context.Context, n nodeClient) ([]ClientEntry, error) {
		s, err := n.cl.Do(ctx, "client", "list").Text()
		if err != nil {
			return nil, classify("CLIENT LIST", err)
		}
		out := parseClientList(s)
		for i := range out {
			out[i].Node = n.addr
		}
		return out, nil
	})
}

// parseClientList parses CLIENT LIST: one client per line, space
// separated name=value fields.
func parseClientList(s string) []ClientEntry {
	var out []ClientEntry
	for line := range strings.SplitSeq(s, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		e := ClientEntry{DB: -1, Age: -1, Idle: -1}
		for f := range strings.FieldsSeq(line) {
			name, value, _ := strings.Cut(f, "=")
			e.Fields = append(e.Fields, Field{Name: name, Value: value})
			switch name {
			case "id":
				e.ID, _ = strconv.ParseInt(value, 10, 64)
			case "addr":
				e.Addr = value
			case "laddr":
				e.LAddr = value
			case "name":
				e.Name = value
			case "lib-name":
				e.LibName = value
			case "lib-ver":
				e.LibVer = value
			case "user":
				e.User = value
			case "cmd":
				e.Cmd = value
			case "flags":
				e.Flags = value
			case "db":
				if n, err := strconv.Atoi(value); err == nil {
					e.DB = n
				}
			case "age":
				e.Age = seconds(value)
			case "idle":
				e.Idle = seconds(value)
			}
		}
		out = append(out, e)
	}
	return out
}

// seconds parses a whole number of seconds; -1 when it is not one.
func seconds(s string) time.Duration {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return -1
	}
	return time.Duration(n) * time.Second
}

// DefaultSlowLog is how many SLOWLOG entries the Activity tab reads (SPEC
// §6.5).
const DefaultSlowLog = 128

// SlowLog implements Admin.
func (c *Client) SlowLog(ctx context.Context, node string, n int) ([]SlowEntry, error) {
	if n <= 0 {
		n = DefaultSlowLog
	}
	out, err := collect(ctx, c, node, func(ctx context.Context, nc nodeClient) ([]SlowEntry, error) {
		raw, err := nc.cl.Do(ctx, "slowlog", "get", n).Result()
		if err != nil {
			return nil, classify("SLOWLOG", err)
		}
		es := parseSlowLog(raw)
		for i := range es {
			es[i].Node = nc.addr
		}
		return es, nil
	})
	slices.SortStableFunc(out, func(a, b SlowEntry) int {
		if c := b.Time.Compare(a.Time); c != 0 {
			return c
		}
		if a.Node != b.Node {
			return strings.Compare(a.Node, b.Node)
		}
		return cmp.Compare(b.ID, a.ID)
	})
	return out, err
}

// parseSlowLog reads SLOWLOG GET: entries of [id, unix time, duration in
// µs, [args…], client address, client name] (the last two since Redis
// 4).
func parseSlowLog(raw any) []SlowEntry {
	list, _ := raw.([]any)
	out := make([]SlowEntry, 0, len(list))
	for _, e := range list {
		parts, ok := e.([]any)
		if !ok || len(parts) < 4 {
			continue
		}
		s := SlowEntry{
			ID:       toInt(parts[0]),
			Time:     time.Unix(toInt(parts[1]), 0),
			Duration: time.Duration(toInt(parts[2])) * time.Microsecond,
		}
		args, _ := parts[3].([]any)
		for _, a := range args {
			s.Args = append(s.Args, toString(a))
		}
		if len(parts) > 4 {
			s.ClientAddr = toString(parts[4])
		}
		if len(parts) > 5 {
			s.ClientName = toString(parts[5])
		}
		out = append(out, s)
	}
	return out
}

// Latency implements Admin.
func (c *Client) Latency(ctx context.Context, node string) ([]LatencyEvent, error) {
	out, err := collect(ctx, c, node, func(ctx context.Context, n nodeClient) ([]LatencyEvent, error) {
		raw, err := n.cl.Do(ctx, "latency", "latest").Result()
		if err != nil {
			return nil, classify("LATENCY LATEST", err)
		}
		es := parseLatency(raw)
		for i := range es {
			es[i].Node = n.addr
		}
		return es, nil
	})
	slices.SortStableFunc(out, func(a, b LatencyEvent) int {
		if c := b.Time.Compare(a.Time); c != 0 {
			return c
		}
		if a.Event != b.Event {
			return strings.Compare(a.Event, b.Event)
		}
		return strings.Compare(a.Node, b.Node)
	})
	return out, err
}

// parseLatency reads LATENCY LATEST: [event, unix time, latest ms, max
// ms] per event (newer servers may add fields after these).
func parseLatency(raw any) []LatencyEvent {
	list, _ := raw.([]any)
	out := make([]LatencyEvent, 0, len(list))
	for _, e := range list {
		parts, ok := e.([]any)
		if !ok || len(parts) < 4 {
			continue
		}
		out = append(out, LatencyEvent{
			Event:  toString(parts[0]),
			Time:   time.Unix(toInt(parts[1]), 0),
			Latest: time.Duration(toInt(parts[2])) * time.Millisecond,
			Max:    time.Duration(toInt(parts[3])) * time.Millisecond,
		})
	}
	return out
}

// KillClient implements Admin.
func (c *Client) KillClient(ctx context.Context, node string, id int64) error {
	if c.readOnly {
		return ErrReadOnly
	}
	if c.cluster && node == "" {
		return errors.New("choose the client's node")
	}
	n, err := c.pick(ctx, node)
	if err != nil {
		return err
	}
	killed, err := n.cl.Do(ctx, "client", "kill", "id", id).Int64()
	if err != nil {
		return classify("CLIENT KILL", err)
	}
	if killed == 0 {
		return fmt.Errorf("client %d not found", id)
	}
	return nil
}

// toInt reads an integer reply (or a number sent as a string).
func toInt(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case string:
		n, _ := strconv.ParseInt(x, 10, 64)
		return n
	case float64:
		return int64(x)
	}
	return 0
}

// toString reads a string reply; nil is "".
func toString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	}
	return fmt.Sprint(v)
}
