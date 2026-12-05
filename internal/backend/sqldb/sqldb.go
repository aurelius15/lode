// Package sqldb is the SQL backend for PostgreSQL, MySQL and MariaDB.
//
// Engine-specific SQL lives in the dialect files (postgres.go, mysql.go),
// each query in a named constant noting the versions it was checked against.
// Identifiers are always quoted by the dialect (quoteIdent); values always
// travel as query parameters.
package sqldb

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

// Flavor is the SQL engine.
type Flavor int

// Supported engines.
const (
	Postgres Flavor = iota
	MySQL
	MariaDB
)

func (f Flavor) String() string {
	switch f {
	case MySQL:
		return "mysql"
	case MariaDB:
		return "mariadb"
	default:
		return "postgres"
	}
}

// FlavorOf maps a config type to a flavor.
func FlavorOf(t config.Type) (Flavor, error) {
	switch t {
	case config.TypePostgres:
		return Postgres, nil
	case config.TypeMySQL:
		return MySQL, nil
	case config.TypeMariaDB:
		return MariaDB, nil
	default:
		return 0, fmt.Errorf("sqldb: unsupported type %q", t)
	}
}

// Browser reads schemas and table data (M2). Methods are safe for
// concurrent use; every call honours ctx.
type Browser interface {
	// Flavor returns the engine.
	Flavor() Flavor
	// DefaultNamespace is the namespace to show first: "public" on Postgres,
	// the URL's database on MySQL / MariaDB ("" when the URL has none).
	DefaultNamespace() string
	// Namespaces lists Postgres schemas or MySQL / MariaDB databases, sorted.
	// System namespaces are included only when includeSystem is set.
	Namespaces(ctx context.Context, includeSystem bool) ([]string, error)
	// Tables lists the tables and views of ns, or of every non-system
	// namespace when ns is AllNamespaces.
	Tables(ctx context.Context, ns string) ([]Table, error)
	// Describe returns columns, indexes, foreign keys and size of a table.
	Describe(ctx context.Context, ns, table string) (*TableDetail, error)
	// DDL returns the table's definition.
	DDL(ctx context.Context, ns, table string) (DDL, error)
	// Page reads up to size rows starting at after (the zero cursor is the
	// first page) and returns the cursor of the following page.
	Page(ctx context.Context, ns, table string, after PageCursor, size int) (*ResultSet, PageCursor, error)
	// OrderIndex returns the name of an index that serves the Data view's
	// order by column (either direction; see OrderKeys), so that the first
	// pages need not sort the table; "" when there is none (views, a
	// missing table).
	OrderIndex(ctx context.Context, ns, table, column string) (string, error)
}

// SQL is a SQL backend. Milestones extend it with further interfaces
// (M3: Querier; M7: Admin — Activity, Cancel, Info; later Completer, the
// Query editor's completion) without changing Browser.
type SQL interface {
	Browser
	Querier
	Admin
	Completer
	Close() error
}

// closeWait bounds how long Close waits for running statements (Query and
// the Browser reads) to finish their cancellation (a MySQL KILL QUERY
// needs the pool).
const closeWait = 2 * time.Second

// DB is an open SQL connection pool. It implements SQL.
type DB struct {
	db     *sql.DB
	flavor Flavor
	// defaultNS is the namespace from the URL (MySQL / MariaDB).
	defaultNS string
	readOnly  bool

	mu      sync.Mutex
	running int           // Query calls and Browser reads in progress
	closing bool          // Close was called
	drained chan struct{} // closed when running drops to 0 during Close
}

var _ SQL = (*DB)(nil)

// Open prepares a connection pool for c. It does not connect; the first
// Ping does. password overrides any password in the URL.
func Open(c *config.Connection, password secret.Value, timeout time.Duration) (*DB, error) {
	flavor, err := FlavorOf(c.Type)
	if err != nil {
		return nil, err
	}
	var db *sql.DB
	switch flavor {
	case Postgres:
		db, err = openPostgres(c, password, timeout)
	default:
		db, err = openMySQL(c, flavor, password, timeout)
	}
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)
	db.SetConnMaxIdleTime(5 * time.Minute)
	d := &DB{db: db, flavor: flavor, readOnly: c.IsReadOnly()}
	if flavor != Postgres {
		d.defaultNS = c.Database()
	}
	return d, nil
}

// Flavor returns the engine.
func (d *DB) Flavor() Flavor { return d.flavor }

// Ping connects if needed and checks the server responds.
func (d *DB) Ping(ctx context.Context) error {
	return d.db.PingContext(ctx)
}

// Version returns the server version, shortened (e.g. "16.4", "8.4.3",
// "11.4.4").
func (d *DB) Version(ctx context.Context) (string, error) {
	q := mysqlVersionQuery
	if d.flavor == Postgres {
		q = pgVersionQuery
	}
	var v string
	if err := d.db.QueryRowContext(ctx, q).Scan(&v); err != nil {
		return "", err
	}
	return shortVersion(v), nil
}

// Close closes the pool. Statements still running (whose context the
// caller cancelled) get up to closeWait to finish their cancellation.
func (d *DB) Close() error {
	d.mu.Lock()
	d.closing = true
	var wait chan struct{}
	if d.running > 0 {
		if d.drained == nil {
			d.drained = make(chan struct{})
		}
		wait = d.drained
	}
	d.mu.Unlock()
	if wait != nil {
		select {
		case <-wait:
		case <-time.After(closeWait):
		}
	}
	return d.db.Close()
}

// shortVersion trims build suffixes: "16.4 (Debian 16.4-1)" → "16.4",
// "11.4.4-MariaDB-ubu2404" → "11.4.4".
func shortVersion(v string) string {
	v = strings.TrimSpace(v)
	if i := strings.IndexAny(v, " -"); i > 0 {
		v = v[:i]
	}
	return v
}
