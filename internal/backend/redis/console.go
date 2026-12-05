package redis

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"sync"

	goredis "github.com/redis/go-redis/v9"
)

// commandCache holds the parsed COMMAND reply, read once per connection
// (SPEC §6.5: "cache them per connection"). A failed read is not cached.
type commandCache struct {
	mu    sync.Mutex
	table map[string]CommandFlags // "get", "config|set"
	specs []CommandSpec
}

// commands returns the command table, reading COMMAND on first use.
func (c *Client) commands(ctx context.Context) (map[string]CommandFlags, []CommandSpec, error) {
	c.cmds.mu.Lock()
	defer c.cmds.mu.Unlock()
	if c.cmds.table != nil {
		return c.cmds.table, c.cmds.specs, nil
	}
	v, err := c.client().Do(ctx, "COMMAND").Result()
	if err != nil {
		return nil, nil, fmt.Errorf("COMMAND: %w", err)
	}
	entries, ok := v.([]any)
	if !ok {
		return nil, nil, errors.New("COMMAND: unexpected reply")
	}
	table := map[string]CommandFlags{}
	var specs []CommandSpec
	for _, e := range entries {
		f, subs, ok := parseCommandInfo(e)
		if !ok {
			continue
		}
		table[f.Name] = f
		spec := commandSpec(e, f.Name)
		for _, s := range subs {
			if sf, _, ok := parseCommandInfo(s); ok {
				table[sf.Name] = sf
				spec.Subcommands = append(spec.Subcommands, commandSpec(s, sf.Name))
			}
		}
		if len(spec.Subcommands) == 0 {
			// Before Redis 7 COMMAND lists no subcommands.
			for _, sub := range knownSubcommands[f.Name] {
				spec.Subcommands = append(spec.Subcommands, CommandSpec{Name: sub})
			}
		}
		sort.Slice(spec.Subcommands, func(i, j int) bool { return spec.Subcommands[i].Name < spec.Subcommands[j].Name })
		specs = append(specs, spec)
	}
	sort.Slice(specs, func(i, j int) bool { return specs[i].Name < specs[j].Name })
	c.cmds.table, c.cmds.specs = table, specs
	return table, specs, nil
}

// commandSpec reads the name and key positions of a COMMAND entry; a
// subcommand ("config|get") is named by its own word.
func commandSpec(e any, name string) CommandSpec {
	parts, _ := e.([]any)
	if i := strings.IndexByte(name, '|'); i >= 0 {
		name = name[i+1:]
	}
	spec := CommandSpec{Name: strings.ToUpper(name)}
	num := func(i int) int {
		if i < len(parts) {
			if n, ok := parts[i].(int64); ok {
				return int(n)
			}
		}
		return 0
	}
	spec.FirstKey, spec.LastKey, spec.KeyStep = num(3), num(4), num(5)
	return spec
}

// knownSubcommands are the subcommands of common container commands,
// for servers whose COMMAND reply lists none (Redis 6.2). Checked against
// Redis 6.2.
var knownSubcommands = map[string][]string{
	"acl":      {"CAT", "DELUSER", "GENPASS", "GETUSER", "LIST", "LOG", "SETUSER", "USERS", "WHOAMI"},
	"client":   {"GETNAME", "ID", "INFO", "KILL", "LIST", "NO-EVICT", "PAUSE", "SETNAME", "TRACKINGINFO", "UNPAUSE"},
	"cluster":  {"COUNTKEYSINSLOT", "INFO", "KEYSLOT", "MYID", "NODES", "SHARDS", "SLOTS"},
	"command":  {"COUNT", "DOCS", "GETKEYS", "INFO", "LIST"},
	"config":   {"GET", "RESETSTAT", "REWRITE", "SET"},
	"latency":  {"DOCTOR", "HISTORY", "LATEST", "RESET"},
	"memory":   {"DOCTOR", "MALLOC-STATS", "PURGE", "STATS", "USAGE"},
	"object":   {"ENCODING", "FREQ", "IDLETIME", "REFCOUNT"},
	"pubsub":   {"CHANNELS", "NUMPAT", "NUMSUB", "SHARDCHANNELS", "SHARDNUMSUB"},
	"script":   {"EXISTS", "FLUSH", "KILL", "LOAD"},
	"slowlog":  {"GET", "LEN", "RESET"},
	"xgroup":   {"CREATE", "CREATECONSUMER", "DELCONSUMER", "DESTROY", "SETID"},
	"xinfo":    {"CONSUMERS", "GROUPS", "STREAM"},
	"function": {"DELETE", "DUMP", "FLUSH", "KILL", "LIST", "LOAD", "RESTORE", "STATS"},
}

// parseCommandInfo reads one COMMAND entry: [name, arity, flags, first,
// last, step, acl categories (6+), tips, key specs, subcommands (7+)].
func parseCommandInfo(e any) (CommandFlags, []any, bool) {
	parts, ok := e.([]any)
	if !ok || len(parts) < 3 {
		return CommandFlags{}, nil, false
	}
	name, ok := parts[0].(string)
	if !ok {
		return CommandFlags{}, nil, false
	}
	f := CommandFlags{Name: strings.ToLower(name), Flags: stringList(parts[2])}
	if len(parts) > 6 {
		f.ACL = stringList(parts[6])
	}
	if len(parts) > 7 {
		f.Tips = stringList(parts[7])
	}
	var subs []any
	if len(parts) > 9 {
		subs, _ = parts[9].([]any)
	}
	return f, subs, true
}

func stringList(v any) []string {
	xs, _ := v.([]any)
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		if s, ok := x.(string); ok {
			out = append(out, strings.ToLower(s))
		}
	}
	return out
}

// Flags implements Console.
func (c *Client) Flags(ctx context.Context, args []string) (CommandFlags, error) {
	if len(args) == 0 {
		return CommandFlags{}, errors.New("empty command")
	}
	table, _, err := c.commands(ctx)
	if err != nil {
		return CommandFlags{}, err
	}
	name := strings.ToLower(args[0])
	if len(args) > 1 {
		if f, ok := table[name+"|"+strings.ToLower(args[1])]; ok {
			return f, nil
		}
	}
	f, ok := table[name]
	if !ok {
		return CommandFlags{}, fmt.Errorf("unknown command %s", strings.ToUpper(args[0]))
	}
	return f, nil
}

// Commands implements Console.
func (c *Client) Commands(ctx context.Context) ([]CommandSpec, error) {
	_, specs, err := c.commands(ctx)
	return specs, err
}

// Check implements Console.
func (c *Client) Check(ctx context.Context, args []string) (Plan, error) {
	if len(args) == 0 {
		return Plan{}, errors.New("empty command")
	}
	p := Plan{Name: CommandName(args)}
	if r := blockedReason(args, c.cluster); r != "" {
		p.Kind, p.Reason = PlanBlocked, r
		return p, nil
	}
	if c.readOnly {
		if r, err := c.readOnlyCheck(ctx, args); err != nil || r != "" {
			p.Kind, p.Reason = PlanReadOnly, r
			return p, err
		}
	}
	cmd := strings.ToLower(args[0])
	switch cmd {
	case "subscribe", "psubscribe", "ssubscribe":
		if len(args) < 2 {
			p.Kind, p.Reason = PlanBlocked, p.Name+" needs at least one channel"
			return p, nil
		}
		p.Kind, p.Channels = PlanSubscribe, args[1:]
		p.Sub = map[string]SubKind{"subscribe": SubChannels, "psubscribe": SubPatterns, "ssubscribe": SubShard}[cmd]
		return p, nil
	case "select":
		db, ok := selectDB(args)
		if !ok {
			p.Kind, p.Reason = PlanBlocked, "usage: SELECT <db>"
			return p, nil
		}
		p.Kind, p.DB = PlanSelect, db
		return p, nil
	}
	if NeedsConfirm(args) {
		p.Kind = PlanConfirm
	}
	if c.cluster {
		p.AllNodes = c.fanOut(ctx, args)
	}
	return p, nil
}

// allNodes are commands that act on the whole keyspace: in cluster mode
// they run on every master (Redis 7 also says so in its command tips).
var allNodes = map[string]bool{
	"FLUSHDB": true, "FLUSHALL": true, "DBSIZE": true, "SCRIPT FLUSH": true, "FUNCTION FLUSH": true,
}

// fanOut reports whether args must run on every master: the command's
// request_policy tip is all_shards / all_nodes, or it is in allNodes.
// go-redis sends keyless commands to one random node.
func (c *Client) fanOut(ctx context.Context, args []string) bool {
	if allNodes[CommandName(args)] {
		return true
	}
	f, err := c.Flags(ctx, args)
	if err != nil {
		return false
	}
	for _, t := range f.Tips {
		if t == "request_policy:all_shards" || t == "request_policy:all_nodes" {
			return true
		}
	}
	return false
}

// selectDB parses SELECT's database number.
func selectDB(args []string) (int, bool) {
	if len(args) != 2 {
		return 0, false
	}
	db, err := strconv.Atoi(strings.TrimSpace(args[1]))
	return db, err == nil && db >= 0
}

// readOnlyCheck returns why args must not run on this read-only
// connection: flagged as a write, unknown, or flags unreadable.
func (c *Client) readOnlyCheck(ctx context.Context, args []string) (string, error) {
	const suffix = ": refused on a read-only connection"
	f, err := c.Flags(ctx, args)
	switch {
	case ctx.Err() != nil:
		return "", ctx.Err()
	case err == nil:
		return readOnlyReason(args, f), nil
	case strings.HasPrefix(err.Error(), "unknown command"):
		return err.Error() + suffix, nil //nolint:nilerr // refused: the failure is the reason
	}
	return "cannot check " + CommandName(args) + "'s flags (" + err.Error() + ")" + suffix, nil
}

// Exec implements Console.
func (c *Client) Exec(ctx context.Context, args []string) (Reply, error) {
	p, err := c.Check(ctx, args)
	if err != nil {
		return Reply{}, err
	}
	switch p.Kind {
	case PlanBlocked:
		return Reply{}, errors.New(p.Reason)
	case PlanReadOnly:
		return Reply{}, fmt.Errorf("%w: %s", ErrReadOnly, p.Reason)
	case PlanSubscribe:
		return Reply{}, errors.New(p.Name + " streams messages: use Subscribe")
	case PlanSelect:
		if err := c.SelectDB(ctx, p.DB); err != nil {
			if isRedisError(err) {
				return Reply{Kind: ReplyError, Str: err.Error()}, nil
			}
			return Reply{}, err
		}
		return Reply{Kind: ReplyStatus, Str: "OK"}, nil
	}
	if p.AllNodes {
		return c.execAll(ctx, args)
	}
	return do(ctx, c.client(), args)
}

func do(ctx context.Context, cl goredis.UniversalClient, args []string) (Reply, error) {
	xs := make([]any, len(args))
	for i, a := range args {
		xs[i] = a
	}
	v, err := cl.Do(ctx, xs...).Result()
	switch {
	case errors.Is(err, goredis.Nil):
		return Reply{Kind: ReplyNil}, nil
	case isRedisError(err):
		return Reply{Kind: ReplyError, Str: err.Error()}, nil
	case err != nil:
		return Reply{}, err
	}
	return toReply(v, args), nil
}

// execAll runs args on every master and merges the replies: integers are
// summed (DBSIZE), all-OK statuses are one OK, the first error wins;
// anything else is a map of node address to reply.
func (c *Client) execAll(ctx context.Context, args []string) (Reply, error) {
	nodes, err := c.scanNodes(ctx)
	if err != nil {
		return Reply{}, err
	}
	type result struct {
		addr string
		r    Reply
		err  error
	}
	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		res []result
	)
	for addr, node := range nodes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := do(ctx, node, args)
			mu.Lock()
			res = append(res, result{addr, r, err})
			mu.Unlock()
		}()
	}
	wg.Wait()
	sort.Slice(res, func(i, j int) bool { return res[i].addr < res[j].addr })
	sum, ints, oks := int64(0), 0, 0
	for _, r := range res {
		switch {
		case r.err != nil:
			return Reply{}, fmt.Errorf("%s: %w", r.addr, r.err)
		case r.r.Kind == ReplyError:
			return Reply{Kind: ReplyError, Str: r.addr + ": " + r.r.Str}, nil
		case r.r.Kind == ReplyInt:
			sum += r.r.Int
			ints++
		case r.r.Kind == ReplyStatus && r.r.Str == "OK":
			oks++
		}
	}
	switch len(res) {
	case ints:
		return Reply{Kind: ReplyInt, Int: sum}, nil
	case oks:
		return Reply{Kind: ReplyStatus, Str: "OK"}, nil
	}
	m := Reply{Kind: ReplyMap}
	for _, r := range res {
		m.Elems = append(m.Elems, Reply{Kind: ReplyString, Str: r.addr}, r.r)
	}
	return m, nil
}

// ReplyKind is the RESP type of a reply.
type ReplyKind int

// Reply kinds (RESP2 and RESP3).
const (
	ReplyNil ReplyKind = iota
	ReplyStatus
	ReplyError
	ReplyInt
	ReplyDouble
	ReplyBool
	ReplyString
	ReplyBigNum
	ReplyArray
	ReplyMap
	ReplySet
)

// Reply is a console reply.
type Reply struct {
	Kind ReplyKind
	// Str is a status, error, string or big number.
	Str   string
	Int   int64
	Float float64
	Bool  bool
	// Elems of an array or set; a map's keys and values alternate.
	Elems []Reply
}

// setReplies are commands that reply with a RESP3 set. go-redis decodes
// sets and arrays alike, so the console tells them apart by command.
var setReplies = map[string]bool{"smembers": true, "sinter": true, "sunion": true, "sdiff": true}

// statusReplies reply with a status (simple string), which go-redis
// decodes like a bulk string.
var statusReplies = map[string]bool{"type": true, "ping": true}

// bulkReads return stored values: an "OK" from them is data, not a status.
var bulkReads = map[string]bool{
	"get": true, "getdel": true, "getex": true, "getrange": true, "getset": true, "substr": true,
	"hget": true, "hrandfield": true, "lindex": true, "lpop": true, "rpop": true, "lmove": true,
	"blmove": true, "rpoplpush": true, "brpoplpush": true, "spop": true, "srandmember": true,
	"zrandmember": true, "echo": true, "randomkey": true, "json.get": true,
}

// toReply converts a go-redis Do result.
func toReply(v any, args []string) Reply {
	cmd := strings.ToLower(args[0])
	r := convert(v)
	switch {
	case r.Kind == ReplyArray && setReplies[cmd] || cmd == "spop" && len(args) > 2 && r.Kind == ReplyArray:
		r.Kind = ReplySet
	case r.Kind == ReplyString && (r.Str == "OK" && returnsStatus(cmd, args) ||
		statusReplies[cmd] && (cmd != "ping" || len(args) == 1)):
		r.Kind = ReplyStatus
	}
	return r
}

// returnsStatus reports whether an "OK" from cmd is a status, not a
// stored value.
func returnsStatus(cmd string, args []string) bool {
	if bulkReads[cmd] {
		return false
	}
	return cmd != "set" || !hasArg(args, "get")
}

func hasArg(args []string, a string) bool {
	for _, x := range args[1:] {
		if strings.EqualFold(x, a) {
			return true
		}
	}
	return false
}

func convert(v any) Reply {
	switch x := v.(type) {
	case nil:
		return Reply{Kind: ReplyNil}
	case string:
		return Reply{Kind: ReplyString, Str: x}
	case int64:
		return Reply{Kind: ReplyInt, Int: x}
	case float64:
		return Reply{Kind: ReplyDouble, Float: x}
	case bool:
		return Reply{Kind: ReplyBool, Bool: x}
	case *big.Int:
		return Reply{Kind: ReplyBigNum, Str: x.String()}
	case []any:
		r := Reply{Kind: ReplyArray, Elems: make([]Reply, len(x))}
		for i, e := range x {
			r.Elems[i] = convert(e)
		}
		return r
	case map[any]any:
		// go-redis decodes RESP3 maps into Go maps, which have no order:
		// keys are sorted for a stable display.
		keys := make([]any, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return fmt.Sprint(keys[i]) < fmt.Sprint(keys[j]) })
		r := Reply{Kind: ReplyMap, Elems: make([]Reply, 0, 2*len(x))}
		for _, k := range keys {
			r.Elems = append(r.Elems, convert(k), convert(x[k]))
		}
		return r
	case error:
		return Reply{Kind: ReplyError, Str: x.Error()}
	}
	return Reply{Kind: ReplyString, Str: fmt.Sprint(v)}
}

// Subscribe implements Console. It returns once the server confirmed the
// subscription, so a refusal (an unknown command, NOPERM) is an error.
func (c *Client) Subscribe(ctx context.Context, kind SubKind, channels []string) (<-chan PubSubMsg, error) {
	if len(channels) == 0 {
		return nil, errors.New("no channel to subscribe to")
	}
	cl := c.client()
	var ps *goredis.PubSub
	switch kind {
	case SubPatterns:
		ps = cl.PSubscribe(ctx, channels...)
	case SubShard:
		ps = cl.SSubscribe(ctx, channels...)
	default:
		ps = cl.Subscribe(ctx, channels...)
	}
	if _, err := ps.Receive(ctx); err != nil {
		_ = ps.Close()
		return nil, err
	}
	in := ps.Channel(goredis.WithChannelSize(256))
	out := make(chan PubSubMsg, 256)
	go func() {
		defer close(out)
		defer func() { _ = ps.Close() }()
		for {
			select {
			case <-ctx.Done():
				return
			case m, ok := <-in:
				if !ok {
					return
				}
				msg := PubSubMsg{Channel: m.Channel, Pattern: m.Pattern, Payload: []byte(m.Payload)}
				select {
				case out <- msg:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return out, nil
}
