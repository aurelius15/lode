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
	names []string
}

// commands returns the command table, reading COMMAND on first use.
func (c *Client) commands(ctx context.Context) (map[string]CommandFlags, []string, error) {
	c.cmds.mu.Lock()
	defer c.cmds.mu.Unlock()
	if c.cmds.table != nil {
		return c.cmds.table, c.cmds.names, nil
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
	var names []string
	for _, e := range entries {
		f, subs, ok := parseCommandInfo(e)
		if !ok {
			continue
		}
		table[f.Name] = f
		names = append(names, strings.ToUpper(f.Name))
		for _, s := range subs {
			if sf, _, ok := parseCommandInfo(s); ok {
				table[sf.Name] = sf
			}
		}
	}
	sort.Strings(names)
	c.cmds.table, c.cmds.names = table, names
	return table, names, nil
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
func (c *Client) Commands(ctx context.Context) ([]string, error) {
	_, names, err := c.commands(ctx)
	return names, err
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
	return p, nil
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
	xs := make([]any, len(args))
	for i, a := range args {
		xs[i] = a
	}
	v, err := c.client().Do(ctx, xs...).Result()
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

// toReply converts a go-redis Do result.
func toReply(v any, args []string) Reply {
	cmd := strings.ToLower(args[0])
	r := convert(v)
	switch {
	case r.Kind == ReplyArray && setReplies[cmd] || cmd == "spop" && len(args) > 2 && r.Kind == ReplyArray:
		r.Kind = ReplySet
	case r.Kind == ReplyString && (r.Str == "OK" || statusReplies[cmd] && (cmd != "ping" || len(args) == 1)):
		r.Kind = ReplyStatus
	}
	return r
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
