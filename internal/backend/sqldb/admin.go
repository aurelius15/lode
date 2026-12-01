package sqldb

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Admin reads server activity and settings and cancels sessions (M7, the
// Activity and Info tabs). Methods are safe for concurrent use.
type Admin interface {
	// Activity lists the server's sessions except lode's own (the
	// connection running the query). Idle sessions and non-client
	// backends (Session.Idle, Session.Background) are left out unless
	// includeIdle is set.
	Activity(ctx context.Context, includeIdle bool) ([]Session, error)
	// Cancel stops the running statement of session id (Postgres
	// pg_cancel_backend, MySQL / MariaDB KILL QUERY) or, with terminate,
	// ends the session (pg_terminate_backend, KILL). It refuses on
	// read-only connections with ErrReadOnly.
	Cancel(ctx context.Context, id string, terminate bool) error
	// Info reads version, uptime, connections, database sizes, key
	// settings and the replication role. A section that cannot be read
	// carries its error in ServerInfo; Info fails only when no section
	// could be read.
	Info(ctx context.Context) (*ServerInfo, error)
}

// ErrReadOnly is returned for write actions (cancelling or terminating
// sessions) on read-only connections, so a UI bug cannot write.
var ErrReadOnly = errors.New("read-only connection")

// Session is one server session (a Postgres backend or a MySQL / MariaDB
// connection thread).
type Session struct {
	// ID is the Postgres pid or the MySQL / MariaDB connection id.
	ID   string
	User string
	DB   string
	// Client is "addr:port" ("[::1]:5432" for IPv6), "local" for a Unix
	// socket, or MySQL's HOST as reported; empty for background
	// processes.
	Client string
	// State is what the session does: the Postgres state ("active",
	// "idle in transaction", …) or the backend type of a non-client
	// backend ("autovacuum launcher"); on MySQL / MariaDB the COMMAND and
	// STATE ("Query · executing", "Sleep").
	State string
	// Idle is set for sessions that wait for their client outside a
	// transaction (Postgres state idle, MySQL COMMAND Sleep without an
	// open InnoDB transaction).
	Idle bool
	// Background is set for processes that are not client sessions:
	// Postgres background workers, walsenders, parallel workers; MySQL /
	// MariaDB daemon and system threads, binlog dumps.
	Background bool
	// Duration is how long the session has been in its state: the
	// running statement's time when active, otherwise the time since the
	// state changed (MySQL TIME, MariaDB TIME_MS); -1 when unknown.
	Duration time.Duration
	// Query is the running (or, when idle, the last) statement; empty
	// when there is none or it is not visible to the user.
	Query string
	// WaitEvent is "type: event" (Postgres wait_event_type and
	// wait_event); empty when not waiting or on MySQL / MariaDB.
	WaitEvent string
	// TxStart is when the open transaction started (zero when none or
	// unknown); TxAge its age by the server's clock, -1 when none.
	TxStart time.Time
	TxAge   time.Duration
	// Application is the Postgres application_name.
	Application string
	// BackendType is the Postgres backend_type ("client backend",
	// "autovacuum launcher"); the COMMAND on MySQL / MariaDB.
	BackendType string
	// Connected is how long the session has been connected; -1 when
	// unknown (MySQL / MariaDB).
	Connected time.Duration
}

// ServerInfo is the content of the Info tab. Numbers are -1 when
// unknown; each section's error says why it could not be read.
type ServerInfo struct {
	Flavor Flavor
	// Version is the full version string, ShortVersion the number
	// ("16.4", "8.4.3", "11.4.4").
	Version      string
	ShortVersion string
	Uptime       time.Duration
	ServerErr    error

	// Role is "primary" or "replica (in recovery)" on Postgres;
	// "read-write", "read-only" or "super-read-only" on MySQL / MariaDB.
	Role string
	// Replicas is the number of replication connections (Postgres
	// pg_stat_replication rows, MariaDB Slaves_connected); -1 when
	// unknown.
	Replicas int64
	RoleErr  error

	// Connections are the current client connections, MaxConnections
	// the server's limit.
	Connections    int64
	MaxConnections int64
	ConnectionsErr error

	// Databases are the largest databases by size, at most
	// InfoDatabases; DatabaseCount is how many there are in all.
	// SizesApprox is set when sizes come from cached statistics (MySQL /
	// MariaDB information_schema.TABLES).
	Databases     []DatabaseSize
	DatabaseCount int
	SizesApprox   bool
	DatabasesErr  error

	// Settings are the key settings in a fixed order, as the server
	// prints them (sizes made human-readable on MySQL / MariaDB).
	Settings    []Setting
	SettingsErr error
}

// DatabaseSize is one database (MySQL / MariaDB: schema) and its size in
// bytes.
type DatabaseSize struct {
	Name string
	Size int64
}

// Setting is one server setting.
type Setting struct {
	Name  string
	Value string
}

// InfoDatabases is how many databases Info lists (the largest).
const InfoDatabases = 10

// Activity implements Admin.
func (d *DB) Activity(ctx context.Context, includeIdle bool) ([]Session, error) {
	var (
		ss  []Session
		err error
	)
	if d.flavor == Postgres {
		ss, err = d.pgActivity(ctx)
	} else {
		ss, err = d.mysqlActivity(ctx)
	}
	if err != nil {
		return nil, err
	}
	return FilterIdle(ss, includeIdle), nil
}

// FilterIdle drops idle sessions and background processes unless
// includeIdle is set.
func FilterIdle(ss []Session, includeIdle bool) []Session {
	if includeIdle {
		return ss
	}
	return slices.DeleteFunc(ss, func(s Session) bool { return s.Idle || s.Background })
}

// Cancel implements Admin.
func (d *DB) Cancel(ctx context.Context, id string, terminate bool) error {
	if d.readOnly {
		return ErrReadOnly
	}
	if d.flavor == Postgres {
		pid, err := ParsePID(id)
		if err != nil {
			return err
		}
		return d.pgCancel(ctx, pid, terminate)
	}
	tid, err := ParseThreadID(id)
	if err != nil {
		return err
	}
	return d.mysqlCancel(ctx, tid, terminate)
}

// ParsePID parses a Postgres backend pid (a positive int4).
func ParsePID(id string) (int32, error) {
	n, err := strconv.ParseUint(strings.TrimSpace(id), 10, 31)
	if err != nil || n == 0 {
		return 0, fmt.Errorf("invalid session id %q", id)
	}
	return int32(n), nil
}

// ParseThreadID parses a MySQL / MariaDB connection id (a positive
// unsigned integer), so it can be formatted into KILL safely.
func ParseThreadID(id string) (uint64, error) {
	n, err := strconv.ParseUint(strings.TrimSpace(id), 10, 64)
	if err != nil || n == 0 {
		return 0, fmt.Errorf("invalid session id %q", id)
	}
	return n, nil
}

// errNoSession is returned when pg_cancel_backend / pg_terminate_backend
// report false.
func errNoSession(id int32) error {
	return fmt.Errorf("session %d not found (it may have ended) or not permitted", id)
}

// Info implements Admin.
func (d *DB) Info(ctx context.Context) (*ServerInfo, error) {
	info := &ServerInfo{Flavor: d.flavor, Uptime: -1, Replicas: -1, Connections: -1, MaxConnections: -1}
	if d.flavor == Postgres {
		d.pgInfo(ctx, info)
	} else {
		d.mysqlInfo(ctx, info)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	errs := []error{info.ServerErr, info.RoleErr, info.ConnectionsErr, info.DatabasesErr, info.SettingsErr}
	if !slices.Contains(errs, nil) {
		return nil, info.ServerErr
	}
	return info, nil
}

// seconds converts a number of seconds to a duration; NULL (and values
// out of range) are unknown (-1). Small negative values (clock skew
// between the session's statement start and ours) are 0.
func seconds(v *float64) time.Duration {
	if v == nil || math.IsNaN(*v) || *v > float64(math.MaxInt64/int64(time.Second)) {
		return -1
	}
	return max(time.Duration(*v*float64(time.Second)), 0)
}

// epoch converts Unix seconds to a time; NULL is the zero time.
func epoch(v *float64) time.Time {
	if v == nil || math.IsNaN(*v) {
		return time.Time{}
	}
	sec, frac := math.Modf(*v)
	return time.Unix(int64(sec), int64(frac*1e9))
}

// clientAddr formats a Postgres client: "addr:port", "local" for a Unix
// socket (port -1), "" for background processes.
func clientAddr(addr *string, port *int64) string {
	switch {
	case addr != nil && *addr != "" && port != nil && *port > 0:
		return net.JoinHostPort(*addr, strconv.FormatInt(*port, 10))
	case addr != nil && *addr != "":
		return *addr
	case port != nil && *port == -1:
		return "local"
	}
	return ""
}

// humanBytes formats a size like Postgres' SHOW does for memory
// settings: 128MB, 1GB, 512kB, 100B (exact multiples only use the larger
// unit; otherwise one decimal: 1.5GB).
func humanBytes(n int64) string {
	if n < 0 {
		return "–"
	}
	units := []string{"B", "kB", "MB", "GB", "TB", "PB"}
	v := float64(n)
	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if v == math.Trunc(v) {
		return strconv.FormatFloat(v, 'f', 0, 64) + units[i]
	}
	return strconv.FormatFloat(v, 'f', 1, 64) + units[i]
}

// trimSeconds formats a decimal number of seconds ("10.000000") as
// "10s"; text that is not a number is returned as is.
func trimSeconds(s string) string {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return s
	}
	return strconv.FormatFloat(f, 'f', -1, 64) + "s"
}
