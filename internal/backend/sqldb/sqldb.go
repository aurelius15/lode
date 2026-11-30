// Package sqldb is the SQL backend for PostgreSQL, MySQL and MariaDB.
//
// Engine-specific SQL lives in the dialect files (postgres.go, mysql.go),
// each query in a named constant noting the versions it was checked against.
package sqldb

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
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

// DB is an open SQL connection pool.
type DB struct {
	db     *sql.DB
	flavor Flavor
}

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
	return &DB{db: db, flavor: flavor}, nil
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

// Close closes the pool.
func (d *DB) Close() error { return d.db.Close() }

// shortVersion trims build suffixes: "16.4 (Debian 16.4-1)" → "16.4",
// "11.4.4-MariaDB-ubu2404" → "11.4.4".
func shortVersion(v string) string {
	v = strings.TrimSpace(v)
	if i := strings.IndexAny(v, " -"); i > 0 {
		v = v[:i]
	}
	return v
}
