// Package redis is the Redis / Valkey backend (standalone and cluster).
package redis

import (
	"bufio"
	"context"
	"errors"
	"strings"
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

// Client wraps a go-redis UniversalClient.
type Client struct {
	c       goredis.UniversalClient
	cluster bool
}

// Open prepares a client for c. It does not connect; the first command
// does. password overrides any password in the URL.
func Open(c *config.Connection, password secret.Value, timeout time.Duration) (*Client, error) {
	opts, err := goredis.ParseURL(c.URL)
	if err != nil {
		return nil, sanitize(err)
	}
	if !password.IsEmpty() {
		opts.Password = password.Reveal()
	}
	opts.ClientName = ClientName
	opts.DialTimeout = timeout
	opts.ReadTimeout = timeout
	opts.WriteTimeout = timeout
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
		return &Client{c: cc, cluster: true}, nil
	}
	return &Client{c: goredis.NewClient(opts)}, nil
}

// Ping sends PING.
func (c *Client) Ping(ctx context.Context) error {
	return c.c.Ping(ctx).Err()
}

// Version returns the server version from INFO server, e.g. "7.4.1" or
// "valkey 8.0.1".
func (c *Client) Version(ctx context.Context) (string, error) {
	info, err := c.c.Info(ctx, "server").Result()
	if err != nil {
		return "", err
	}
	return parseVersion(info), nil
}

// Close closes the client and its pool.
func (c *Client) Close() error { return c.c.Close() }

// IsCluster reports whether this is a cluster client.
func (c *Client) IsCluster() bool { return c.cluster }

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
