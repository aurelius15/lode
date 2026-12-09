// Package backend dispatches connections to the SQL, Redis and Kafka
// backends and implements connection checks.
package backend

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/aurelius15/lode/internal/backend/kafka"
	"github.com/aurelius15/lode/internal/backend/redis"
	"github.com/aurelius15/lode/internal/backend/sqldb"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

// Kind groups connection types by workspace.
type Kind int

// Kinds, in display order.
const (
	KindSQL Kind = iota
	KindRedis
	KindKafka
)

// Kinds lists every kind in display order.
var Kinds = []Kind{KindSQL, KindRedis, KindKafka}

func (k Kind) String() string {
	switch k {
	case KindRedis:
		return "REDIS"
	case KindKafka:
		return "KAFKA"
	default:
		return "SQL"
	}
}

// Tabs returns the workspace tab names for the kind (SPEC §6.4–6.6).
func (k Kind) Tabs() []string {
	switch k {
	case KindRedis:
		return []string{"Keys", "Console", "Activity", "Info"}
	case KindKafka:
		return []string{"Topics", "Messages", "Groups", "Brokers"}
	default:
		return []string{"Tables", "Query", "Activity", "Info"}
	}
}

// KindOf returns the kind of a config type.
func KindOf(t config.Type) Kind {
	switch t {
	case config.TypeRedis:
		return KindRedis
	case config.TypeKafka:
		return KindKafka
	default:
		return KindSQL
	}
}

// Conn is what every backend offers in M1.
type Conn interface {
	Ping(ctx context.Context) error
	Version(ctx context.Context) (string, error)
	Close() error
}

// OpenOptions configures Open.
type OpenOptions struct {
	Timeout  time.Duration
	Password secret.Value
	// AWS overrides the MSK IAM credential source (tests).
	AWS kafka.CredentialsFunc
}

// Open creates a backend client for c without connecting.
func Open(c *config.Connection, o OpenOptions) (Conn, error) {
	switch {
	case c.Type.IsSQL():
		return sqldb.Open(c, o.Password, o.Timeout)
	case c.Type == config.TypeRedis:
		return redis.Open(c, redis.Options{Password: o.Password, Timeout: o.Timeout})
	case c.Type == config.TypeKafka:
		return kafka.Open(c, kafka.Options{Timeout: o.Timeout, Password: o.Password, AWS: o.AWS})
	default:
		return nil, fmt.Errorf("unsupported type %q", c.Type)
	}
}

// Credentials resolves c's user name and password sources with res. It
// returns a copy of c that connects as the resolved user (see
// config.Connection.WithUser), for drivers and hand-offs, and the resolved
// password. A user name source that resolves to an empty value is an
// error. Errors never contain the password.
func Credentials(ctx context.Context, res *secret.Resolver, c *config.Connection) (config.Connection, secret.Value, error) {
	return credentials(ctx, res.Resolve, c)
}

// resolveFunc resolves one credential source: Resolver.Resolve, or a
// check's fresh read (Checker.Check).
type resolveFunc func(ctx context.Context, src string) (secret.Value, error)

func credentials(ctx context.Context, resolve resolveFunc, c *config.Connection) (config.Connection, secret.Value, error) {
	src := c.UserSource()
	user, err := resolve(ctx, src)
	if err != nil {
		return config.Connection{}, secret.Value{}, fmt.Errorf("username: %w", err)
	}
	if user.IsEmpty() && src != "" {
		return config.Connection{}, secret.Value{}, fmt.Errorf("username: %s is empty", src)
	}
	pw, err := resolve(ctx, c.PasswordSource())
	if err != nil {
		return config.Connection{}, secret.Value{}, fmt.Errorf("password: %w", err)
	}
	return c.WithUser(user.Reveal()), pw, nil
}

// SecretSources returns the user name and password sources of c that are
// read from outside the config file (keychain:, env:, cmd:), the ones whose
// value can change while lode runs.
func SecretSources(c *config.Connection) []string {
	var out []string
	for _, src := range []string{c.UserSource(), c.PasswordSource()} {
		switch secret.Kind(src) {
		case secret.KindKeychain, secret.KindEnv, secret.KindCmd:
			if !slices.Contains(out, src) {
				out = append(out, src)
			}
		}
	}
	return out
}

// OpenSQL resolves c's credentials with res and prepares a SQL backend. It
// does not connect: the first request does, bounded by its own context.
// Secret resolution has the resolver's own timeout (it may wait for a
// keychain or password-manager prompt) and stops early when ctx ends.
func OpenSQL(ctx context.Context, res *secret.Resolver, c *config.Connection, timeout time.Duration) (sqldb.SQL, error) {
	if !c.Valid {
		return nil, ErrInvalidConfig
	}
	if !c.Type.IsSQL() {
		return nil, fmt.Errorf("%s is not a SQL connection", c.Name)
	}
	if timeout <= 0 {
		timeout = config.DefaultTimeout
	}
	rc, pw, err := Credentials(ctx, res, c)
	if err != nil {
		return nil, err
	}
	db, err := sqldb.Open(&rc, pw, timeout)
	if err != nil {
		// Not `return sqldb.Open(…)`: a nil *DB in the interface is not nil.
		return nil, err
	}
	return db, nil
}

// OpenKafka resolves c's credentials with res and prepares a Kafka backend
// (read-only connections refuse to produce). It does not connect: the
// first request does, bounded by its own context.
func OpenKafka(ctx context.Context, res *secret.Resolver, c *config.Connection, timeout time.Duration) (kafka.Kafka, error) {
	if !c.Valid {
		return nil, ErrInvalidConfig
	}
	if c.Type != config.TypeKafka {
		return nil, fmt.Errorf("%s is not a Kafka connection", c.Name)
	}
	if timeout <= 0 {
		timeout = config.DefaultTimeout
	}
	rc, pw, err := Credentials(ctx, res, c)
	if err != nil {
		return nil, err
	}
	cl, err := kafka.Open(&rc, kafka.Options{Timeout: timeout, Password: pw, ReadOnly: c.IsReadOnly()})
	if err != nil {
		return nil, err
	}
	return cl, nil
}

// OpenRedis resolves c's credentials with res and prepares a Redis backend
// (read-only connections refuse writes). It does not connect: the first
// request does, bounded by its own context.
func OpenRedis(ctx context.Context, res *secret.Resolver, c *config.Connection, timeout time.Duration) (redis.Redis, error) {
	if !c.Valid {
		return nil, ErrInvalidConfig
	}
	if c.Type != config.TypeRedis {
		return nil, fmt.Errorf("%s is not a Redis connection", c.Name)
	}
	if timeout <= 0 {
		timeout = config.DefaultTimeout
	}
	rc, pw, err := Credentials(ctx, res, c)
	if err != nil {
		return nil, err
	}
	cl, err := redis.Open(&rc, redis.Options{Password: pw, Timeout: timeout, ReadOnly: c.IsReadOnly()})
	if err != nil {
		return nil, err
	}
	return cl, nil
}

// Result is the outcome of a connection check.
type Result struct {
	OK      bool
	Version string
	// Latency is the round trip of one ping on an established connection.
	Latency time.Duration
	// Elapsed is the time the whole check took (secret, connect, ping).
	Elapsed time.Duration
	Err     error
	// VersionErr is set when the server answered pings but its version
	// could not be read; the check still counts as OK.
	VersionErr error
	At         time.Time
	// SecretsChanged lists the credential sources for which the check read
	// a value other than the one cached before: backends opened with the
	// old value hold a stale secret. Sources only, never values.
	SecretsChanged []string
}

// LatencyString formats the latency as in the spec ("23 ms").
func (r Result) LatencyString() string {
	if !r.OK {
		return ""
	}
	return FormatLatency(r.Latency)
}

// FormatLatency formats a duration as whole milliseconds ("23 ms"), with
// "<1 ms" for sub-millisecond values.
func FormatLatency(d time.Duration) string {
	if d < time.Millisecond {
		return "<1 ms"
	}
	return fmt.Sprintf("%d ms", d.Round(time.Millisecond).Milliseconds())
}

// CheckFunc checks one connection; Checker.Check satisfies it.
type CheckFunc func(ctx context.Context, c *config.Connection) Result

// ErrInvalidConfig is returned when checking a connection whose config has
// errors.
var ErrInvalidConfig = errors.New("invalid config")

// Checker checks connections. The zero value is not usable; use NewChecker.
type Checker struct {
	Secrets *secret.Resolver
	Timeout time.Duration
	// AWS overrides the MSK IAM credential source (tests).
	AWS kafka.CredentialsFunc
}

// NewChecker returns a checker using res for credentials.
func NewChecker(res *secret.Resolver, timeout time.Duration) *Checker {
	if timeout <= 0 {
		timeout = config.DefaultTimeout
	}
	return &Checker{Secrets: res, Timeout: timeout}
}

// Check resolves the credentials, connects, pings and reads the server
// version. The connect / ping / version phase is bounded by c.Timeout;
// resolving the secret has its own, longer timeout because it may wait for
// the user (keychain or password-manager prompts).
//
// A check reads the credential sources again rather than from the
// resolver's cache (secret.Resolver.Reread), so it sees a secret created
// or changed since it was cached; Result.SecretsChanged names the sources
// whose cached value it replaced.
func (ch *Checker) Check(ctx context.Context, c *config.Connection) Result {
	start := time.Now()
	var changed []string
	reread := func(ctx context.Context, src string) (secret.Value, error) {
		v, diff, err := ch.Secrets.Reread(ctx, src)
		if diff {
			changed = append(changed, src)
		}
		return v, err
	}
	res := ch.check(ctx, c, reread)
	res.Elapsed = time.Since(start)
	res.At = time.Now()
	res.SecretsChanged = changed
	return res
}

func (ch *Checker) check(ctx context.Context, c *config.Connection, resolve resolveFunc) Result {
	if !c.Valid {
		return Result{Err: ErrInvalidConfig}
	}
	rc, pw, err := credentials(ctx, resolve, c)
	if err != nil {
		return Result{Err: err}
	}
	conn, err := Open(&rc, OpenOptions{Timeout: ch.Timeout, Password: pw, AWS: ch.AWS})
	if err != nil {
		return Result{Err: err}
	}
	defer func() { _ = conn.Close() }()

	ctx, cancel := context.WithTimeout(ctx, ch.Timeout)
	defer cancel()
	if err := conn.Ping(ctx); err != nil {
		return Result{Err: timeoutError(ctx, err, ch.Timeout)}
	}
	// The first ping may include dialing, TLS and auth; time a second one
	// for the round trip.
	t0 := time.Now()
	if err := conn.Ping(ctx); err != nil {
		return Result{Err: timeoutError(ctx, err, ch.Timeout)}
	}
	latency := time.Since(t0)
	// The connection works even if the version cannot be read (e.g. a
	// read-only Redis ACL user is usually denied INFO).
	version, err := conn.Version(ctx)
	if err != nil {
		return Result{OK: true, Latency: latency, VersionErr: err}
	}
	return Result{OK: true, Version: version, Latency: latency}
}

func timeoutError(ctx context.Context, err error, d time.Duration) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("timed out after %s: %w", d, err)
	}
	return err
}
