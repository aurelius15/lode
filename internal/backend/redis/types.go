package redis

import (
	"context"
	"maps"
	"time"
)

// Redis is what the Redis workspace uses (SPEC §8): the Keys tab's
// Browser, the Console and the Activity and Info tabs' Admin.
type Redis interface {
	Browser
	Console
	Admin
	// IsCluster reports cluster mode; DB is always 0 there.
	IsCluster() bool
	// ReadOnly reports whether the backend refuses writes.
	ReadOnly() bool
	// DB returns the selected database.
	DB() int
	Close() error
}

// Browser is the Keys tab's part of the backend.
type Browser interface {
	// Scan runs one SCAN step (MATCH match, COUNT count) from cur — on
	// every master in cluster mode — and returns the keys found and where
	// to continue. It never uses KEYS. Keys may repeat (SCAN guarantees
	// only that keys present for the whole scan are returned at least
	// once).
	Scan(ctx context.Context, cur ScanCursor, match string, count int) ([]string, ScanCursor, error)
	// Meta reads TYPE, PTTL and MEMORY USAGE … SAMPLES 0 of keys in one
	// pipeline. Per-key failures (MEMORY USAGE denied or unsupported) are
	// reported in the result, not as an error.
	Meta(ctx context.Context, keys []string) ([]KeyMeta, error)
	// Value reads one page of a key's value, type-aware; it returns the
	// page after it (Done when there is none).
	Value(ctx context.Context, key string, page ValuePage) (Value, ValuePage, error)
	// SetTTL sets a key's time to live; 0 removes it (PERSIST).
	SetTTL(ctx context.Context, key string, ttl time.Duration) error
	// Delete removes a key with UNLINK.
	Delete(ctx context.Context, key string) error
	// SelectDB switches the database (standalone only).
	SelectDB(ctx context.Context, db int) error
}

// Console is the Console tab's part of the backend.
type Console interface {
	// Check decides what running args means: run it, refuse it (blocked
	// commands, writes on read-only connections), confirm it first,
	// subscribe or switch the DB. It may read COMMAND (cached).
	Check(ctx context.Context, args []string) (Plan, error)
	// Exec runs a command and returns its reply; server errors are
	// replies (ReplyError), not errors. It refuses what Check refuses on
	// read-only connections, so a forgotten Check cannot write.
	Exec(ctx context.Context, args []string) (Reply, error)
	// Flags returns a command's flags and ACL categories from the cached
	// COMMAND reply (the subcommand's for container commands such as
	// CONFIG SET).
	Flags(ctx context.Context, args []string) (CommandFlags, error)
	// Commands describes the server's commands for completion (from the
	// cached COMMAND reply), sorted by name.
	Commands(ctx context.Context) ([]CommandSpec, error)
	// Subscribe subscribes to channels (or patterns, or shard channels)
	// and delivers messages until ctx ends, then unsubscribes and closes
	// the channel.
	Subscribe(ctx context.Context, kind SubKind, channels []string) (<-chan PubSubMsg, error)
}

// KeyMeta is what the Keys list shows of a key.
type KeyMeta struct {
	Key string
	// Type is the TYPE reply ("string", "hash", "ReJSON-RL", …); "none"
	// when the key no longer exists, "" when it could not be read.
	Type string
	// TTL is the time to live; NoTTL when the key does not expire.
	TTL time.Duration
	// Size is MEMORY USAGE in bytes, -1 when unknown.
	Size int64
	// Err is set when TYPE or PTTL failed for this key.
	Err error
}

// NoTTL marks a key without expiry in KeyMeta.TTL.
const NoTTL time.Duration = -1

// Gone reports whether the key no longer exists.
func (m KeyMeta) Gone() bool { return m.Type == "none" }

// Key types as TYPE returns them.
const (
	TypeString = "string"
	TypeList   = "list"
	TypeSet    = "set"
	TypeZSet   = "zset"
	TypeHash   = "hash"
	TypeStream = "stream"
	// TypeJSON is a RedisJSON / valkey-json document.
	TypeJSON = "ReJSON-RL"
)

// DefaultPage is how many items a value page holds (SPEC §6.5).
const DefaultPage = 100

// StreamPreview is how many entries the side panel shows of a stream.
const StreamPreview = 50

// MaxString caps how much of a string value is read.
const MaxString = 256 * 1024

// ValuePage says which page of a value to read. The zero value reads the
// first page.
type ValuePage struct {
	// Type is the key's type when known (saves a TYPE round trip).
	Type string
	// Count is the page size (DefaultPage when 0).
	Count int
	// Cursor continues HSCAN / SSCAN.
	Cursor uint64
	// Offset is the next index of LRANGE / ZRANGE windows.
	Offset int64
	// Before continues a stream: entries older than this ID.
	Before string
	// Done is set on the page after the last one.
	Done bool
}

// Value is one page of a key's value.
type Value struct {
	Key  string
	Type string
	// Total is the number of items (LLEN, HLEN, SCARD, ZCARD, XLEN) or the
	// string length in bytes; -1 when unknown.
	Total int64
	// Items of a collection page.
	Items []Item
	// Bytes is a string's value (at most MaxString bytes) or a JSON
	// document.
	Bytes []byte
	// Truncated says Bytes holds only the start of the string.
	Truncated bool
	// Groups are a stream's consumer groups (first page only).
	Groups    []StreamGroup
	GroupsErr error
}

// Item is one element of a collection.
type Item struct {
	// Index is a list element's index.
	Index int64
	// Field is a hash field, a set or zset member, or a stream entry ID.
	Field string
	// Value is a hash value or a list element.
	Value []byte
	// Score is a zset member's score.
	Score float64
	// Entry holds a stream entry's fields and values, alternating.
	Entry []string
}

// StreamGroup is one consumer group of a stream (XINFO GROUPS).
type StreamGroup struct {
	Name          string
	Consumers     int64
	Pending       int64
	LastDelivered string
	// Lag is the number of entries not yet delivered; -1 when unknown
	// (before Redis 7, or after XADD with an explicit ID / deletions).
	Lag int64
}

// ScanCursor is where a scan continues: one cursor per master in cluster
// mode. The zero value starts a scan. It is a value; Scan returns a new
// one.
type ScanCursor struct {
	started bool
	next    map[string]uint64 // per node address ("" in standalone mode)
	done    map[string]bool
}

// Done reports whether every node finished the scan.
func (c ScanCursor) Done() bool {
	if !c.started {
		return false
	}
	for n := range c.next {
		if !c.done[n] {
			return false
		}
	}
	return true
}

// Position returns where node's scan continues (0 before it started).
// Fakes use it with Advance to page.
func (c ScanCursor) Position(node string) uint64 { return c.next[node] }

// Advance returns c with node's scan continuing at next; 0 finishes it.
func (c ScanCursor) Advance(node string, next uint64) ScanCursor {
	out := ScanCursor{started: true, next: maps.Clone(c.next), done: maps.Clone(c.done)}
	if out.next == nil {
		out.next, out.done = map[string]uint64{}, map[string]bool{}
	}
	out.next[node] = next
	out.done[node] = next == 0
	return out
}

// SubKind is the kind of subscription.
type SubKind int

// Subscription kinds.
const (
	SubChannels SubKind = iota // SUBSCRIBE
	SubPatterns                // PSUBSCRIBE
	SubShard                   // SSUBSCRIBE
)

// PubSubMsg is one published message.
type PubSubMsg struct {
	Channel string
	// Pattern is the matching pattern of a PSUBSCRIBE.
	Pattern string
	Payload []byte
}

// CommandFlags describes a command from COMMAND.
type CommandFlags struct {
	// Name is the command ("get") or subcommand ("config|set").
	Name string
	// Flags are the command flags (write, readonly, admin, …).
	Flags []string
	// ACL are the ACL categories (@write, @dangerous, …; Redis 6+).
	ACL []string
	// Tips are the command tips (request_policy:all_shards, …; Redis 7+).
	Tips []string
}

// CommandSpec describes a command for the Console's completion.
type CommandSpec struct {
	// Name is upper-case: "GET", "CONFIG"; a subcommand's is its own word
	// ("GET" of CONFIG GET).
	Name string
	// Subcommands of a container command, sorted by name.
	Subcommands []CommandSpec
	// FirstKey, LastKey and KeyStep are COMMAND's key positions: the
	// index of the first and last key argument (the command is 0; a
	// negative last counts from the end, -1 being the last argument) and
	// the step between keys. FirstKey 0 means the command takes no key
	// at a fixed position.
	FirstKey, LastKey, KeyStep int
}

// Has reports whether the command has a flag or ACL category.
func (f CommandFlags) Has(name string) bool {
	for _, x := range f.Flags {
		if x == name {
			return true
		}
	}
	for _, x := range f.ACL {
		if x == name {
			return true
		}
	}
	return false
}

// PlanKind says what Check decided.
type PlanKind int

// Plans.
const (
	// PlanRun: send the command.
	PlanRun PlanKind = iota
	// PlanBlocked: never sent (MONITOR, KEYS, …); Reason explains.
	PlanBlocked
	// PlanReadOnly: a write on a read-only connection; Reason explains.
	PlanReadOnly
	// PlanConfirm: destructive (FLUSHDB, CONFIG SET, …): confirm first.
	PlanConfirm
	// PlanSubscribe: stream messages (Sub, Channels).
	PlanSubscribe
	// PlanSelect: switch to database DB.
	PlanSelect
)

// Plan is the outcome of Check.
type Plan struct {
	Kind   PlanKind
	Reason string
	// Name is the command as shown ("CONFIG SET").
	Name     string
	Sub      SubKind
	Channels []string
	DB       int
	// AllNodes says the command runs on every master (cluster mode).
	AllNodes bool
}
