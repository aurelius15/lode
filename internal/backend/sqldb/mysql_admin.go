package sqldb

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

// mysqlActivityQuery lists the connection threads except our own: id,
// user, host, database, command, seconds in the current state, state and
// statement. information_schema.PROCESSLIST shows other users' threads
// only with the PROCESS privilege. Checked against MySQL 8.0, 8.4.
const mysqlActivityQuery = `
SELECT ID, USER, HOST, DB, COMMAND, TIME, STATE, INFO
FROM information_schema.PROCESSLIST
WHERE ID <> CONNECTION_ID()
ORDER BY ID`

// mariadbActivityQuery is mysqlActivityQuery with MariaDB's TIME_MS
// (milliseconds) for sub-second durations. Checked against MariaDB 10.6,
// 11.4.
const mariadbActivityQuery = `
SELECT ID, USER, HOST, DB, COMMAND, TIME_MS / 1000, STATE, INFO
FROM information_schema.PROCESSLIST
WHERE ID <> CONNECTION_ID()
ORDER BY ID`

// mysqlTransactionsQuery returns the open InnoDB transactions: thread id,
// start (Unix seconds) and age in seconds by the server's clock. It needs
// the PROCESS privilege; without it transaction starts are unknown.
// Checked against MySQL 8.0, 8.4 and MariaDB 10.6, 11.4.
const mysqlTransactionsQuery = `
SELECT trx_mysql_thread_id, UNIX_TIMESTAMP(trx_started), TIMESTAMPDIFF(SECOND, trx_started, NOW())
FROM information_schema.INNODB_TRX`

// Commands of threads that are not client sessions, and the user of
// server-internal threads. Checked against MySQL 8.0, 8.4 and MariaDB
// 10.6, 11.4.
const (
	mysqlSleepCommand  = "Sleep"
	mysqlDaemonCommand = "Daemon"
	mysqlBinlogDump    = "Binlog Dump" // also "Binlog Dump GTID"
	mysqlSystemUser    = "system user"
)

// mysqlCancelStatement stops the statement of connection %d (a parsed
// unsigned id) and keeps the connection. Checked against MySQL 8.0, 8.4
// and MariaDB 10.6, 11.4.
const mysqlCancelStatement = `KILL QUERY %d`

// mysqlTerminateStatement ends connection %d (a parsed unsigned id).
// Checked against MySQL 8.0, 8.4 and MariaDB 10.6, 11.4.
const mysqlTerminateStatement = `KILL CONNECTION %d`

// mysqlUnknownThread is the error number of KILL for an id that does not
// exist. Checked against MySQL 8.0, 8.4 and MariaDB 10.6, 11.4.
const mysqlUnknownThread = 1094

// mysqlServerInfoQuery returns the version and its comment ("MySQL
// Community Server - GPL"). Checked against MySQL 8.0, 8.4 and MariaDB
// 10.6, 11.4.
const mysqlServerInfoQuery = `SELECT VERSION(), @@version_comment`

// mysqlStatusQuery returns uptime, connected clients and (MariaDB only)
// connected replicas; SHOW GLOBAL STATUS needs no privilege. Checked
// against MySQL 8.0, 8.4 and MariaDB 10.6, 11.4.
const mysqlStatusQuery = `SHOW GLOBAL STATUS WHERE Variable_name IN ('Uptime', 'Threads_connected', 'Slaves_connected')`

// mysqlMaxConnectionsQuery returns the connection limit. Checked against
// MySQL 8.0, 8.4 and MariaDB 10.6, 11.4.
const mysqlMaxConnectionsQuery = `SELECT @@global.max_connections`

// mysqlRoleQuery returns the read_only flags. Checked against MySQL 8.0,
// 8.4.
const mysqlRoleQuery = `SELECT @@global.read_only, @@global.super_read_only`

// mariadbRoleQuery returns read_only (MariaDB has no super_read_only).
// Checked against MariaDB 10.6, 11.4.
const mariadbRoleQuery = `SELECT @@global.read_only, 0`

// mysqlDatabasesQuery lists the largest non-system databases by
// DATA_LENGTH + INDEX_LENGTH (cached statistics, so approximate) and how
// many there are; databases without tables count as 0. Checked against
// MySQL 8.0, 8.4 and MariaDB 10.6, 11.4.
const mysqlDatabasesQuery = `
SELECT s.SCHEMA_NAME, COALESCE(SUM(t.DATA_LENGTH + t.INDEX_LENGTH), 0), COUNT(*) OVER ()
FROM information_schema.SCHEMATA s
LEFT JOIN information_schema.TABLES t ON t.TABLE_SCHEMA = s.SCHEMA_NAME
WHERE s.SCHEMA_NAME NOT IN ('information_schema', 'mysql', 'performance_schema', 'sys')
GROUP BY s.SCHEMA_NAME
ORDER BY 2 DESC, 1
LIMIT 10`

// mysqlSettingsQuery returns the key settings (server-wide values).
// Checked against MySQL 8.0, 8.4 and MariaDB 10.6, 11.4.
const mysqlSettingsQuery = `
SELECT @@global.max_connections, @@global.innodb_buffer_pool_size, @@global.long_query_time, @@global.sql_mode`

type mysqlTx struct {
	start *float64
	age   *float64
}

func (d *DB) mysqlActivity(ctx context.Context) ([]Session, error) {
	q := mysqlActivityQuery
	if d.flavor == MariaDB {
		q = mariadbActivityQuery
	}
	rows, err := d.db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Session
	for rows.Next() {
		var (
			s                Session
			id               uint64
			db, state, query *string
			dur              *float64
		)
		if err := rows.Scan(&id, &s.User, &s.Client, &db, &s.BackendType, &dur, &state, &query); err != nil {
			return nil, err
		}
		s.ID = strconv.FormatUint(id, 10)
		s.DB, s.Query = deref(db), deref(query)
		s.Duration = seconds(dur)
		s.TxAge, s.Connected = -1, -1
		s.State = mysqlState(s.BackendType, deref(state))
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()
	// Best effort: INNODB_TRX needs the PROCESS privilege.
	txs, _ := d.mysqlTransactions(ctx)
	for i := range out {
		mysqlClassify(&out[i], txs)
	}
	return out, nil
}

func (d *DB) mysqlTransactions(ctx context.Context) (map[string]mysqlTx, error) {
	rows, err := d.db.QueryContext(ctx, mysqlTransactionsQuery)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]mysqlTx{}
	for rows.Next() {
		var (
			id uint64
			tx mysqlTx
		)
		if err := rows.Scan(&id, &tx.start, &tx.age); err != nil {
			return nil, err
		}
		out[strconv.FormatUint(id, 10)] = tx
	}
	return out, rows.Err()
}

// mysqlState is "Query · executing", or the command alone.
func mysqlState(command, state string) string {
	if state == "" {
		return command
	}
	return command + " · " + state
}

// mysqlClassify sets the transaction and Idle / Background: a sleeping
// connection inside a transaction is not idle (it may hold locks, like
// Postgres' "idle in transaction").
func mysqlClassify(s *Session, txs map[string]mysqlTx) {
	if tx, ok := txs[s.ID]; ok {
		s.TxStart, s.TxAge = epoch(tx.start), seconds(tx.age)
	}
	inTx := !s.TxStart.IsZero()
	s.Background = s.User == mysqlSystemUser || s.BackendType == mysqlDaemonCommand ||
		strings.HasPrefix(s.BackendType, mysqlBinlogDump)
	s.Idle = !s.Background && s.BackendType == mysqlSleepCommand && !inTx
	if s.BackendType == mysqlSleepCommand && inTx {
		s.State = mysqlState(s.BackendType, "in transaction")
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (d *DB) mysqlCancel(ctx context.Context, id uint64, terminate bool) error {
	stmt := mysqlCancelStatement
	if terminate {
		stmt = mysqlTerminateStatement
	}
	_, err := d.db.ExecContext(ctx, fmt.Sprintf(stmt, id))
	var me *mysql.MySQLError
	if errors.As(err, &me) && me.Number == mysqlUnknownThread {
		return fmt.Errorf("session %d not found (it may have ended)", id)
	}
	return err
}

// mysqlInfo fills info section by section; a failing section keeps its
// error.
func (d *DB) mysqlInfo(ctx context.Context, info *ServerInfo) {
	var version, comment string
	if info.ServerErr = d.db.QueryRowContext(ctx, mysqlServerInfoQuery).Scan(&version, &comment); info.ServerErr == nil {
		info.ShortVersion = shortVersion(version)
		info.Version = version
		if comment != "" {
			info.Version += " (" + comment + ")"
		}
	}

	status, err := d.mysqlStatus(ctx)
	if err == nil {
		err = d.db.QueryRowContext(ctx, mysqlMaxConnectionsQuery).Scan(&info.MaxConnections)
	}
	if err != nil {
		info.ConnectionsErr = err
		info.Connections, info.MaxConnections = -1, -1
	}
	if v, ok := status["Uptime"]; ok {
		info.Uptime = time.Duration(v) * time.Second
	}
	if v, ok := status["Threads_connected"]; ok && info.ConnectionsErr == nil {
		info.Connections = v
	}

	roleQ := mysqlRoleQuery
	if d.flavor == MariaDB {
		roleQ = mariadbRoleQuery
	}
	var readOnly, superReadOnly string
	if info.RoleErr = d.db.QueryRowContext(ctx, roleQ).Scan(&readOnly, &superReadOnly); info.RoleErr == nil {
		info.Role = mysqlRole(readOnly, superReadOnly)
	}
	if v, ok := status["Slaves_connected"]; ok {
		info.Replicas = v
	}

	info.SizesApprox = true
	info.Databases, info.DatabaseCount, info.DatabasesErr = d.databaseSizes(ctx, mysqlDatabasesQuery)

	var maxConns, pool int64
	var lqt, mode string
	if info.SettingsErr = d.db.QueryRowContext(ctx, mysqlSettingsQuery).Scan(&maxConns, &pool, &lqt, &mode); info.SettingsErr == nil {
		info.Settings = []Setting{
			{Name: "max_connections", Value: strconv.FormatInt(maxConns, 10)},
			{Name: "innodb_buffer_pool_size", Value: humanBytes(pool)},
			{Name: "long_query_time", Value: trimSeconds(lqt)},
			{Name: "sql_mode", Value: mode},
		}
	}
}

// mysqlStatus reads SHOW GLOBAL STATUS rows as numbers.
func (d *DB) mysqlStatus(ctx context.Context) (map[string]int64, error) {
	rows, err := d.db.QueryContext(ctx, mysqlStatusQuery)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]int64{}
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			return nil, err
		}
		if n, err := strconv.ParseInt(value, 10, 64); err == nil {
			out[name] = n
		}
	}
	return out, rows.Err()
}

// mysqlRole names the server's write mode from read_only and
// super_read_only (MySQL); MariaDB 11's read_only may also be NO_LOCK or
// NO_LOCK_NO_ADMIN.
func mysqlRole(readOnly, superReadOnly string) string {
	on := func(v string) bool {
		v = strings.ToUpper(strings.TrimSpace(v))
		return v != "" && v != "0" && v != "OFF"
	}
	switch {
	case on(superReadOnly):
		return "super-read-only"
	case on(readOnly):
		return "read-only"
	}
	return "read-write"
}
