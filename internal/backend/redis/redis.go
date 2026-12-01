// Package redis is the Redis / Valkey backend (standalone and cluster):
// key browsing with SCAN (never KEYS), type-aware value reads, the console
// with its command-flag cache, and pub/sub.
package redis

import (
	"bufio"
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

// ClientName is set with CLIENT SETNAME so lode shows up in CLIENT LIST.
const ClientName = "lode"

// go-redis logs dial failures to stderr by default, which would corrupt the
// TUI; errors reach the caller anyway.
func init() { goredis.SetLogger(nopLogger{}) }

type nopLogger struct{}

func (nopLogger) Printf(context.Context, string, ...any) {}

// ErrReadOnly is returned for write operations on read-only connections
// (SPEC §7.1); the UI refuses them before they get here.
var ErrReadOnly = errors.New("read-only connection")

// ErrCluster is returned by SelectDB in cluster mode, which has DB 0 only.
var ErrCluster = errors.New("cluster mode has only DB 0")

// ErrNoKey is returned when a key no longer exists.
var ErrNoKey = errors.New("the key no longer exists")

// Options configures Open.
type Options struct {
	// Password overrides any password in the URL.
	Password secret.Value
	// Timeout bounds dialing and each command's network I/O.
	Timeout time.Duration
	// ReadOnly makes the backend refuse writes: SetTTL, Delete and console
	// commands flagged as writes (SPEC §7.1).
	ReadOnly bool
}

// Client wraps a go-redis UniversalClient. It is safe for concurrent use.
type Client struct {
	cluster  bool
	readOnly bool
	// base is the standalone template SelectDB copies; nil in cluster mode.
	base *goredis.Options

	mu sync.RWMutex
	c  goredis.UniversalClient
	db int

	cmds commandCache
}

// Open prepares a client for c. It does not connect; the first command
// does.
func Open(c *config.Connection, o Options) (*Client, error) {
	opts, err := goredis.ParseURL(c.URL)
	if err != nil {
		return nil, sanitize(err)
	}
	if !o.Password.IsEmpty() {
		opts.Password = o.Password.Reveal()
	}
	if o.Timeout <= 0 {
		o.Timeout = config.DefaultTimeout
	}
	opts.ClientName = ClientName
	opts.DialTimeout = o.Timeout
	opts.ReadTimeout = o.Timeout
	opts.WriteTimeout = o.Timeout
	opts.MaxRetries = 1
	opts.DialerRetries = 1
	opts.PoolSize = 4

	if c.IsCluster() {
		cc := goredis.NewClusterClient(&goredis.ClusterOptions{
			Addrs:         []string{opts.Addr},
			Username:      opts.Username,
			Password:      opts.Password,
			TLSConfig:     opts.TLSConfig,
			ClientName:    opts.ClientName,
			DialTimeout:   opts.DialTimeout,
			ReadTimeout:   opts.ReadTimeout,
			WriteTimeout:  opts.WriteTimeout,
			MaxRetries:    opts.MaxRetries,
			DialerRetries: opts.DialerRetries,
			PoolSize:      opts.PoolSize,
		})
		return &Client{c: cc, cluster: true, readOnly: o.ReadOnly}, nil
	}
	return &Client{c: goredis.NewClient(opts), base: opts, db: opts.DB, readOnly: o.ReadOnly}, nil
}

// client returns the current go-redis client (SelectDB replaces it).
func (c *Client) client() goredis.UniversalClient {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.c
}

// Ping sends PING.
func (c *Client) Ping(ctx context.Context) error {
	return c.client().Ping(ctx).Err()
}

// Version returns the server version from INFO server, e.g. "7.4.1" or
// "valkey 8.0.1".
func (c *Client) Version(ctx context.Context) (string, error) {
	info, err := c.client().Info(ctx, "server").Result()
	if err != nil {
		return "", err
	}
	return parseVersion(info), nil
}

// Close closes the client and its pool.
func (c *Client) Close() error { return c.client().Close() }

// IsCluster reports whether this is a cluster client.
func (c *Client) IsCluster() bool { return c.cluster }

// ReadOnly reports whether the backend refuses writes.
func (c *Client) ReadOnly() bool { return c.readOnly }

// DB returns the selected database (always 0 in cluster mode).
func (c *Client) DB() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.db
}

// SelectDB switches every later request to database db (standalone
// only). A pool cannot SELECT on each of its connections, so a new client
// for db replaces the old one once it answered a PING; requests still
// running on the old client fail.
func (c *Client) SelectDB(ctx context.Context, db int) error {
	if c.cluster {
		return ErrCluster
	}
	if db < 0 {
		return errors.New("DB must not be negative")
	}
	o := *c.base
	o.DB = db
	nc := goredis.NewClient(&o)
	if err := nc.Ping(ctx).Err(); err != nil {
		_ = nc.Close()
		return err
	}
	c.mu.Lock()
	old := c.c
	c.c, c.db = nc, db
	c.mu.Unlock()
	return old.Close()
}

func parseVersion(info string) string {
	fields := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(info))
	for sc.Scan() {
		k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), ":")
		if ok {
			fields[k] = v
		}
	}
	if v := fields["valkey_version"]; v != "" {
		return "valkey " + v
	}
	return fields["redis_version"]
}

// sanitize strips anything that may echo the URL from go-redis parse
// errors.
func sanitize(err error) error {
	msg := err.Error()
	if strings.Contains(msg, "://") || strings.Contains(msg, "@") {
		return errors.New("redis: invalid url")
	}
	return err
}

// isRedisError reports whether err is an error reply from the server (as
// opposed to a network or context error).
func isRedisError(err error) bool {
	var re goredis.Error
	return errors.As(err, &re) && !errors.Is(err, goredis.Nil)
}
