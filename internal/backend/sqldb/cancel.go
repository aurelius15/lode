package sqldb

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"time"
)

// Server-side cancellation. Postgres connections send a cancel request
// whenever a request's context ends (see postgresConfig), so every request
// stops on the server. go-sql-driver only closes the connection, and MySQL
// / MariaDB run the statement on until they notice (~5 s for a SLEEP,
// longer for a statement that does not write to the socket). So reads that
// may run long — the Browser methods and Query — run on one connection
// whose id they know, and send KILL QUERY <id> from another pooled
// connection when their context ends early.

// killTimeout bounds KILL QUERY after a cancelled MySQL statement.
const killTimeout = 5 * time.Second

// mysqlConnectionIDQuery returns the session's id for KILL QUERY. Checked
// against MySQL 8.0, 8.4 and MariaDB 10.6, 11.4.
const mysqlConnectionIDQuery = `SELECT CONNECTION_ID()`

// mysqlKillQuery stops the statement running on connection %d and leaves
// the connection open. Checked against MySQL 8.0, 8.4 and MariaDB 10.6,
// 11.4.
const mysqlKillQuery = `KILL QUERY %d`

// queryer is what *sql.DB and *sql.Conn have in common.
type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// pinKey carries the *sql.Conn a read runs on in its context (see read).
type pinKey struct{}

// on returns the connection a read pinned in ctx, or the pool.
func (d *DB) on(ctx context.Context) queryer {
	if c, ok := ctx.Value(pinKey{}).(*sql.Conn); ok {
		return c
	}
	return d.db
}

// pinned is a connection held for one request.
type pinned struct {
	conn *sql.Conn
	// id is the MySQL / MariaDB connection id; 0 on Postgres.
	id int64
}

// pin takes a connection from the pool for one request and, on MySQL /
// MariaDB, reads its id so the request can be killed (see unpin).
func (d *DB) pin(ctx context.Context) (*pinned, error) {
	conn, err := d.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	p := &pinned{conn: conn}
	if d.flavor != Postgres {
		if err := conn.QueryRowContext(ctx, mysqlConnectionIDQuery).Scan(&p.id); err != nil {
			_ = conn.Close()
			return nil, err
		}
	}
	return p, nil
}

// unpin returns the connection to the pool. When the request's context
// ended early (interrupted) on MySQL / MariaDB, or discard is set (the
// statement changed session state), the connection is discarded instead;
// an interrupted MySQL statement is then stopped with KILL QUERY from
// another connection. Discarding first frees the connection's pool slot
// for the KILL (the pool holds 4) and guarantees that no other request can
// be running on that connection id by the time KILL arrives.
func (d *DB) unpin(p *pinned, interrupted, discard bool) {
	kill := interrupted && d.flavor != Postgres
	if kill || discard {
		// Close the connection instead of returning it to the pool.
		_ = p.conn.Raw(func(any) error { return driver.ErrBadConn })
	}
	_ = p.conn.Close()
	if kill {
		d.killQuery(p.id)
	}
}

// killQuery stops the statement of MySQL connection id from another
// connection. Errors (the statement already ended, the pool is closing)
// are ignored: the statement's own error is what the user sees.
func (d *DB) killQuery(id int64) {
	if id <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), killTimeout)
	defer cancel()
	_, _ = d.db.ExecContext(ctx, fmt.Sprintf(mysqlKillQuery, id))
}

// read runs fn as one request that the server stops when ctx ends early.
// fn reaches the database through d.on(ctx): on MySQL / MariaDB a pinned
// connection (see pin, unpin), on Postgres the pool. Reads nest: a read
// inside fn runs on the same connection. Close waits for running reads to
// finish their cancellation.
func (d *DB) read(ctx context.Context, fn func(ctx context.Context) error) error {
	if _, ok := ctx.Value(pinKey{}).(*sql.Conn); ok {
		return fn(ctx)
	}
	if !d.begin() {
		return sql.ErrConnDone
	}
	defer d.end()
	if d.flavor == Postgres {
		return fn(ctx)
	}
	p, err := d.pin(ctx)
	if err != nil {
		return err
	}
	err = fn(context.WithValue(ctx, pinKey{}, p.conn))
	// Only a read that failed because its context ended is still running
	// on the server; one that finished needs no KILL (and keeps its
	// connection).
	d.unpin(p, err != nil && ctx.Err() != nil, false)
	return err
}

// begin registers a running request; it fails once Close started.
func (d *DB) begin() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closing {
		return false
	}
	d.running++
	return true
}

func (d *DB) end() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.running--
	if d.running == 0 && d.drained != nil {
		close(d.drained)
		d.drained = nil
	}
}
