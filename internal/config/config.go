// Package config loads, validates and describes the lode configuration file.
//
// Loading never fails hard: problems are collected in Config.Problems so that
// the UI can show them while still offering every valid connection.
package config

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Type is a connection type as written in the config file.
type Type string

// Supported connection types.
const (
	TypePostgres Type = "postgres"
	TypeMySQL    Type = "mysql"
	TypeMariaDB  Type = "mariadb"
	TypeRedis    Type = "redis"
	TypeKafka    Type = "kafka"
)

// Types lists every supported type in display order.
var Types = []Type{TypePostgres, TypeMySQL, TypeMariaDB, TypeRedis, TypeKafka}

// IsSQL reports whether t is one of the SQL engines.
func (t Type) IsSQL() bool {
	return t == TypePostgres || t == TypeMySQL || t == TypeMariaDB
}

// Env is the environment label of a connection. It colours the header and
// drives the read-only default.
type Env string

// Supported environments. EnvNone means the connection has no env label.
const (
	EnvNone  Env = ""
	EnvLocal Env = "local"
	EnvDev   Env = "dev"
	EnvStage Env = "stage"
	EnvProd  Env = "prod"
)

// Envs lists every valid non-empty env value.
var Envs = []Env{EnvLocal, EnvDev, EnvStage, EnvProd}

// Redis modes.
const (
	ModeStandalone = "standalone"
	ModeCluster    = "cluster"
)

// Kafka SASL mechanisms.
const (
	SASLNone        = "none"
	SASLPlain       = "plain"
	SASLScramSHA256 = "scram-sha-256"
	SASLScramSHA512 = "scram-sha-512"
	SASLAWSMSKIAM   = "aws-msk-iam"
)

// SASLMechanisms lists every supported mechanism.
var SASLMechanisms = []string{SASLNone, SASLPlain, SASLScramSHA256, SASLScramSHA512, SASLAWSMSKIAM}

// Default values used when the config file omits them.
const (
	DefaultQueryRowLimit = 1000
	DefaultTimeout       = 5 * time.Second
	DefaultRefresh       = 3 * time.Second
	// DefaultKafkaBuffer is the Messages tab ring buffer size (SPEC §6.6).
	DefaultKafkaBuffer = 5000
	// MaxKafkaBuffer bounds kafka_buffer: every message is kept in memory
	// and the list is rebuilt as messages arrive.
	MaxKafkaBuffer = 100_000
	// DefaultRedisScanLimit caps the keys one Redis Keys search loads
	// before asking to scan more (SPEC §6.5).
	DefaultRedisScanLimit = 10_000
	// MaxRedisScanLimit bounds redis_scan_limit: loaded keys stay in
	// memory.
	MaxRedisScanLimit = 1_000_000
	// DefaultRedisSeparator groups keys in the Keys tab's tree view.
	DefaultRedisSeparator = ":"
	// MaxRedisSeparator bounds redis_separator, in characters: a longer
	// separator makes the tree unreadable (SPEC §4).
	MaxRedisSeparator = 8
)

// Defaults holds global settings.
type Defaults struct {
	QueryRowLimit int           `yaml:"query_row_limit"`
	Timeout       time.Duration `yaml:"timeout"`
	Refresh       time.Duration `yaml:"refresh"`
	// KafkaBuffer is how many messages the Kafka Messages tab keeps.
	KafkaBuffer int `yaml:"kafka_buffer"`
	// RedisScanLimit caps the keys one Redis Keys search loads.
	RedisScanLimit int `yaml:"redis_scan_limit"`
	// RedisSeparator groups keys in the Redis Keys tree view.
	RedisSeparator string `yaml:"redis_separator"`
}

// SASL configures Kafka authentication.
type SASL struct {
	Mechanism string `yaml:"mechanism"`
	Username  string `yaml:"username"` // a user name or its source, see package secret
	Password  string `yaml:"password"` // a password source, see package secret
	Region    string `yaml:"region"`
	Profile   string `yaml:"profile"`
}

// Connection is one entry of the connections list.
type Connection struct {
	Name     string   `yaml:"name"`
	Type     Type     `yaml:"type"`
	URL      string   `yaml:"url"`
	Username string   `yaml:"username"` // SQL and Redis: a user name or its source, instead of the url's
	Password string   `yaml:"password"` // a password source, see package secret
	Env      Env      `yaml:"env"`
	ReadOnly *bool    `yaml:"readonly"`
	Mode     string   `yaml:"mode"`
	Brokers  []string `yaml:"brokers"`
	TLS      bool     `yaml:"tls"`
	SASL     *SASL    `yaml:"sasl"`
	// MCP is true when the entry says `mcp: true`: `lode mcp` may serve
	// the connection to coding agents (SPEC §7.4). It is read from the
	// raw entry (load.go), not decoded with the other keys, so that it
	// holds when another key fails to decode.
	MCP bool `yaml:"-"`

	// Index is the position in the config file (0-based).
	Index int `yaml:"-"`
	// Line is the line of the entry in the config file, 0 if unknown.
	Line int `yaml:"-"`
	// Valid is false when the entry has at least one error-level problem.
	// Invalid connections are listed but cannot be opened or checked.
	Valid bool `yaml:"-"`
}

// IsReadOnly reports the effective read-only flag: an explicit readonly
// value wins, otherwise prod connections are read-only.
func (c *Connection) IsReadOnly() bool {
	if c.ReadOnly != nil {
		return *c.ReadOnly
	}
	return c.Env == EnvProd
}

// IsCluster reports whether a Redis connection uses cluster mode.
func (c *Connection) IsCluster() bool {
	return c.Type == TypeRedis && c.Mode == ModeCluster
}

// PasswordSource returns the configured password source (the value of
// `password:` or `sasl.password:`), which is never the secret itself unless
// it is a plain-text password.
func (c *Connection) PasswordSource() string {
	if c.Type == TypeKafka {
		if c.SASL == nil {
			return ""
		}
		return c.SASL.Password
	}
	return c.Password
}

// SASLMechanism returns the Kafka SASL mechanism, "none" if unset.
func (c *Connection) SASLMechanism() string {
	if c.SASL == nil || c.SASL.Mechanism == "" {
		return SASLNone
	}
	return c.SASL.Mechanism
}

// ParsedURL parses the connection URL. It returns nil for Kafka connections
// and for URLs that do not parse.
func (c *Connection) ParsedURL() *url.URL {
	if c.URL == "" {
		return nil
	}
	u, err := url.Parse(c.URL)
	if err != nil {
		return nil
	}
	return u
}

// Host returns host:port for SQL and Redis connections and the first broker
// (plus a count of the others) for Kafka.
func (c *Connection) Host() string {
	if c.Type == TypeKafka {
		switch len(c.Brokers) {
		case 0:
			return ""
		case 1:
			return c.Brokers[0]
		default:
			return fmt.Sprintf("%s (+%d)", c.Brokers[0], len(c.Brokers)-1)
		}
	}
	if u := c.ParsedURL(); u != nil {
		return u.Host
	}
	return ""
}

// UserSource returns the configured user name: `sasl.username:` for
// Kafka; `username:` or else the URL's user for SQL and Redis. It is a
// literal name or a source (keychain:, env:, cmd:), safe to display; it
// is resolved on connect (backend.Credentials).
func (c *Connection) UserSource() string {
	if c.Type == TypeKafka {
		if c.SASL != nil {
			return c.SASL.Username
		}
		return ""
	}
	if c.Username != "" {
		return c.Username
	}
	return c.URLUser()
}

// URLUser returns the user name in the URL, "" if none.
func (c *Connection) URLUser() string {
	if u := c.ParsedURL(); u != nil && u.User != nil {
		return u.User.Username()
	}
	return ""
}

// WithUser returns a copy of c that connects as user: in sasl.username for
// Kafka, in the URL (keeping any password there) for SQL and Redis, with
// `username:` cleared. An empty user leaves the copy as it is. The copy is
// for drivers and hand-offs; c keeps the source for display.
func (c *Connection) WithUser(user string) Connection {
	out := *c
	if user == "" {
		return out
	}
	if c.Type == TypeKafka {
		if c.SASL != nil {
			s := *c.SASL
			s.Username = user
			out.SASL = &s
		}
		return out
	}
	u := c.ParsedURL()
	if u == nil {
		return out
	}
	if p, ok := u.User.Password(); ok {
		u.User = url.UserPassword(user, p)
	} else {
		u.User = url.User(user)
	}
	out.URL = u.String()
	out.Username = ""
	return out
}

// Database returns the database name for SQL connections and the DB number
// for Redis connections.
func (c *Connection) Database() string {
	u := c.ParsedURL()
	if u == nil {
		return ""
	}
	db := strings.Trim(u.Path, "/")
	if c.Type == TypeRedis {
		if db == "" {
			return "0"
		}
		return db
	}
	return db
}

// RedisDB returns the Redis DB number from the URL path (0 if absent or
// invalid).
func (c *Connection) RedisDB() int {
	n, err := strconv.Atoi(c.Database())
	if err != nil {
		return 0
	}
	return n
}

// RedactedURL returns the URL with any password removed, safe for display.
func (c *Connection) RedactedURL() string {
	u := c.ParsedURL()
	if u == nil {
		return ""
	}
	if u.User != nil {
		u.User = url.User(u.User.Username())
	}
	return u.String()
}

// URLHasPassword reports whether the URL embeds a password.
func (c *Connection) URLHasPassword() bool {
	u := c.ParsedURL()
	if u == nil || u.User == nil {
		return false
	}
	_, ok := u.User.Password()
	return ok
}

// URLPassword returns the password embedded in the URL, if any.
func (c *Connection) URLPassword() string {
	u := c.ParsedURL()
	if u == nil || u.User == nil {
		return ""
	}
	p, _ := u.User.Password()
	return p
}

// Severity of a config problem.
type Severity int

// Severities.
const (
	SeverityWarning Severity = iota
	SeverityError
)

func (s Severity) String() string {
	if s == SeverityError {
		return "error"
	}
	return "warning"
}

// Problem is a config error or warning. Conn is empty for file-level problems.
type Problem struct {
	Severity Severity
	Conn     string
	Line     int
	Msg      string
	// Index is the Connection.Index of the entry the problem is about,
	// -1 for problems of the file itself.
	Index int
}

func (p Problem) String() string {
	var b strings.Builder
	if p.Line > 0 {
		fmt.Fprintf(&b, "line %d: ", p.Line)
	}
	if p.Conn != "" {
		b.WriteString(p.Conn)
		b.WriteString(": ")
	}
	b.WriteString(p.Msg)
	return b.String()
}

// Config is a loaded config file.
type Config struct {
	Path        string
	Defaults    Defaults
	Connections []Connection
	Problems    []Problem
}

// Lookup returns the connection with the given name.
func (c *Config) Lookup(name string) (*Connection, bool) {
	for i := range c.Connections {
		if c.Connections[i].Name == name {
			return &c.Connections[i], true
		}
	}
	return nil, false
}

// ProblemsFor returns the problems attached to one connection.
func (c *Config) ProblemsFor(name string) []Problem {
	var out []Problem
	for _, p := range c.Problems {
		if p.Conn == name {
			out = append(out, p)
		}
	}
	return out
}

// ProblemsOf returns the problems of one entry, by its position in the
// file: exactly its own, also when another entry shares its name (an
// invalid duplicate keeps it) or it was renamed name#n.
func (c *Config) ProblemsOf(conn *Connection) []Problem {
	var out []Problem
	for _, p := range c.Problems {
		if p.Index == conn.Index {
			out = append(out, p)
		}
	}
	return out
}

// ServedOverMCP reports whether `lode mcp` may serve conn, an entry of c
// (SPEC §7.4): it says mcp: true and its name resolves to it, so an
// invalid duplicate, which keeps its name, cannot stand in for another
// entry.
func (c *Config) ServedOverMCP(conn *Connection) bool {
	owner, ok := c.Lookup(conn.Name)
	return conn.MCP && ok && owner == conn
}

// FileProblems returns the problems not attached to a connection.
func (c *Config) FileProblems() []Problem {
	return c.ProblemsFor("")
}

// Count returns the number of problems with the given severity.
func (c *Config) Count(s Severity) int {
	n := 0
	for _, p := range c.Problems {
		if p.Severity == s {
			n++
		}
	}
	return n
}
