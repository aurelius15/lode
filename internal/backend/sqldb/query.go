package sqldb

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Querier runs the Query tab's statements (M3). Methods are safe for
// concurrent use.
type Querier interface {
	// Query runs stmt as one statement and reads at most limit rows
	// (limit <= 0: all). Cancelling ctx cancels the statement on the
	// server. On read-only connections the read-only session setting is
	// applied again first, so an earlier statement cannot have turned it
	// off.
	Query(ctx context.Context, stmt string, limit int) (*QueryResult, error)
}

// ErrEmptyStatement is returned for a statement with nothing to run.
var ErrEmptyStatement = errors.New("nothing to run")

// QueryResult is the outcome of one statement.
type QueryResult struct {
	// Fields, Rows and Elapsed (the statement's run time) as for pages.
	// Fields is empty for statements that return no rows.
	ResultSet
	// Truncated is set when the statement returned more than limit rows;
	// Rows holds the first limit.
	Truncated bool
	// RowsAffected is the number of rows a statement without a result
	// set changed; -1 when unknown.
	RowsAffected int64
	// Command is the Postgres command tag ("UPDATE 3", "CREATE TABLE");
	// empty on MySQL / MariaDB.
	Command string
	// SessionReset is set when the statement changed session state and its
	// connection was closed afterwards (see ChangesSession).
	SessionReset bool
}

// HasRows reports whether the statement returned a result set.
func (r *QueryResult) HasRows() bool { return len(r.Fields) > 0 }

// mysqlConnectionIDQuery returns the session's id for KILL QUERY. Checked
// against MySQL 8.0, 8.4 and MariaDB 10.6, 11.4.
const mysqlConnectionIDQuery = `SELECT CONNECTION_ID()`

// mysqlKillQuery stops the statement running on connection %d and leaves
// the connection open. Checked against MySQL 8.0, 8.4 and MariaDB 10.6,
// 11.4.
const mysqlKillQuery = `KILL QUERY %d`

// mysqlRowCountQuery returns the rows changed by the session's previous
// statement. Checked against MySQL 8.0, 8.4 and MariaDB 10.6, 11.4.
const mysqlRowCountQuery = `SELECT ROW_COUNT()`

// Statements that make the session read-only again (SPEC §7.1), the same
// settings Open applies at connect time.
const (
	// pgReadOnlyStatement is checked against Postgres 13–17.
	pgReadOnlyStatement = `SET default_transaction_read_only = on`
	// mysqlReadOnlyStatement is checked against MySQL 8.0 and 8.4.
	mysqlReadOnlyStatement = `SET SESSION ` + mysqlReadOnlyVar + ` = 1`
	// mariadbReadOnlyStatement is checked against MariaDB 10.6 and 11.4.
	mariadbReadOnlyStatement = `SET SESSION ` + mariadbReadOnlyVar + ` = 1`
)

// killTimeout bounds KILL QUERY after a cancelled MySQL statement.
const killTimeout = 5 * time.Second

// Query implements Querier.
func (d *DB) Query(ctx context.Context, stmt string, limit int) (*QueryResult, error) {
	stmt = TrimStatement(stmt)
	if Blank(d.flavor, stmt) {
		return nil, ErrEmptyStatement
	}
	if !d.begin() {
		return nil, sql.ErrConnDone
	}
	defer d.end()

	conn, err := d.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	res := &QueryResult{RowsAffected: -1}
	res.SessionReset = ChangesSession(d.flavor, stmt)
	defer func() {
		if res.SessionReset {
			// Close the connection instead of returning it to the pool.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
		_ = conn.Close()
	}()

	if d.readOnly {
		if _, err := conn.ExecContext(ctx, d.readOnlyStatement()); err != nil {
			return nil, err
		}
	}
	var connID int64
	if d.flavor != Postgres {
		if err := conn.QueryRowContext(ctx, mysqlConnectionIDQuery).Scan(&connID); err != nil {
			return nil, err
		}
	}

	// qctx also stops a statement whose rows exceed the limit, so the
	// rest is not streamed to us.
	qctx, cancel := context.WithCancel(ctx)
	defer cancel()
	tag := &tagSink{}
	start := time.Now()
	err = d.runStatement(context.WithValue(qctx, tagKey{}, tag), conn, stmt, limit, cancel, res)
	res.Elapsed = time.Since(start)
	if d.flavor != Postgres && qctx.Err() != nil {
		// go-sql-driver only closes the connection on cancel; the server
		// would run the statement to its end.
		d.killQuery(connID)
	}
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, err
	}
	if !res.HasRows() {
		switch d.flavor {
		case Postgres:
			if t, ok := tag.get(); ok {
				res.Command, res.RowsAffected = t.String(), t.RowsAffected()
			}
		default:
			var n int64
			if err := conn.QueryRowContext(ctx, mysqlRowCountQuery).Scan(&n); err == nil && n >= 0 {
				res.RowsAffected = n
			}
		}
	}
	return res, nil
}

// runStatement runs stmt on conn and reads up to limit rows into res.
// When a read reaches the limit it calls stop to abandon the rest on the
// server. A statement that may write (UPDATE … RETURNING, a data-modifying
// CTE) is never stopped that way — cancelling would roll its change back
// while the result looks complete — so its remaining rows are read and
// dropped instead.
func (d *DB) runStatement(ctx context.Context, conn *sql.Conn, stmt string, limit int, stop func(), res *QueryResult) error {
	var args []any
	if d.flavor == Postgres {
		// Describe, then execute the unnamed statement: no statement cache
		// for one-off text, and exactly one statement per run.
		args = []any{pgx.QueryExecModeDescribeExec}
	}
	rows, err := conn.QueryContext(ctx, stmt, args...)
	if err != nil {
		return err
	}
	rs, truncated, err := readRowsLimit(d.flavor, rows, limit)
	switch {
	case truncated && !MayWrite(d.flavor, stmt):
		stop()
		_ = rows.Close()
		err = nil
	case truncated:
		for rows.Next() {
		}
		err = rows.Err()
		if cerr := rows.Close(); err == nil {
			err = cerr
		}
	default:
		if cerr := rows.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		return err
	}
	res.Fields, res.Rows, res.Truncated = rs.Fields, rs.Rows, truncated
	return nil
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

func (d *DB) readOnlyStatement() string {
	switch d.flavor {
	case Postgres:
		return pgReadOnlyStatement
	case MariaDB:
		return mariadbReadOnlyStatement
	default:
		return mysqlReadOnlyStatement
	}
}

// begin registers a running statement; it fails once Close started.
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

// tagKey carries a *tagSink in a query's context; pgTracer fills it with
// the statement's command tag, which database/sql does not expose.
type tagKey struct{}

type tagSink struct {
	mu  sync.Mutex
	tag pgconn.CommandTag
	set bool
}

func (s *tagSink) get() (pgconn.CommandTag, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tag, s.set
}

// pgTracer records command tags for Query (see tagKey).
type pgTracer struct{}

func (pgTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (pgTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if s, ok := ctx.Value(tagKey{}).(*tagSink); ok && data.Err == nil {
		s.mu.Lock()
		s.tag, s.set = data.CommandTag, true
		s.mu.Unlock()
	}
}
