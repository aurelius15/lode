package sqldb

import (
	"context"
	"strconv"
)

// pgActivityQuery lists the server's backends except our own: pid, user,
// database, client address and port, state, backend type, seconds in the
// current state (the running statement's time when active), query, wait
// event type and name, transaction start (Unix seconds) and age, the
// application name and the connection's age. Ages use the server's clock.
// Checked against Postgres 13–17.
const pgActivityQuery = `
SELECT pid, COALESCE(usename, ''), COALESCE(datname, ''), host(client_addr), client_port,
       COALESCE(state, ''), COALESCE(backend_type, ''),
       EXTRACT(EPOCH FROM clock_timestamp() - CASE WHEN state = 'active' THEN query_start ELSE state_change END)::float8,
       COALESCE(query, ''), COALESCE(wait_event_type, ''), COALESCE(wait_event, ''),
       EXTRACT(EPOCH FROM xact_start)::float8,
       EXTRACT(EPOCH FROM clock_timestamp() - xact_start)::float8,
       COALESCE(application_name, ''),
       EXTRACT(EPOCH FROM clock_timestamp() - backend_start)::float8
FROM pg_stat_activity
WHERE pid <> pg_backend_pid()
ORDER BY pid`

// pgClientBackend is the backend_type of client sessions; every other
// type is a background process. Checked against Postgres 13–17.
const pgClientBackend = "client backend"

// pgIdleState is the state of a session waiting for its client outside a
// transaction. Checked against Postgres 13–17.
const pgIdleState = "idle"

// pgCancelQuery cancels the running statement of backend $1 (int4); false
// when there is no such backend. Checked against Postgres 13–17.
const pgCancelQuery = `SELECT pg_cancel_backend($1)`

// pgTerminateQuery ends backend $1 (int4); false when there is no such
// backend. Checked against Postgres 13–17.
const pgTerminateQuery = `SELECT pg_terminate_backend($1)`

// pgServerInfoQuery returns the full version, the version number and the
// uptime in seconds. Checked against Postgres 13–17.
const pgServerInfoQuery = `
SELECT version(), current_setting('server_version'),
       EXTRACT(EPOCH FROM clock_timestamp() - pg_postmaster_start_time())::float8`

// pgRoleQuery returns whether the server is a standby and how many
// replication connections it serves. Checked against Postgres 13–17.
const pgRoleQuery = `SELECT pg_is_in_recovery(), (SELECT count(*) FROM pg_stat_replication)`

// pgConnectionsQuery returns the client sessions and max_connections.
// Checked against Postgres 13–17.
const pgConnectionsQuery = `
SELECT count(*) FILTER (WHERE backend_type = 'client backend'), current_setting('max_connections')::bigint
FROM pg_stat_activity`

// pgDatabasesQuery lists the largest databases the user may connect to
// (pg_database_size needs CONNECT), without templates, and how many
// there are. Checked against Postgres 13–17.
const pgDatabasesQuery = `
SELECT datname, pg_database_size(oid), count(*) OVER ()
FROM pg_database
WHERE NOT datistemplate AND has_database_privilege(oid, 'CONNECT')
ORDER BY 2 DESC, 1
LIMIT 10`

// pgSettingsQuery returns the key settings in order, formatted as SHOW
// prints them (current_setting). Checked against Postgres 13–17.
const pgSettingsQuery = `
SELECT s.name, current_setting(s.name)
FROM unnest(ARRAY['max_connections', 'shared_buffers', 'work_mem', 'statement_timeout']) WITH ORDINALITY AS s(name, i)
ORDER BY s.i`

func (d *DB) pgActivity(ctx context.Context) ([]Session, error) {
	rows, err := d.db.QueryContext(ctx, pgActivityQuery)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Session
	for rows.Next() {
		var (
			s                            Session
			pid                          int64
			addr                         *string
			port                         *int64
			state, waitType, waitName    string
			dur, txStart, txAge, connAge *float64
		)
		if err := rows.Scan(&pid, &s.User, &s.DB, &addr, &port, &state, &s.BackendType, &dur, &s.Query,
			&waitType, &waitName, &txStart, &txAge, &s.Application, &connAge); err != nil {
			return nil, err
		}
		s.ID = strconv.FormatInt(pid, 10)
		s.Client = clientAddr(addr, port)
		pgClassify(&s, state)
		s.Duration = seconds(dur)
		s.WaitEvent = waitEvent(waitType, waitName)
		s.TxStart, s.TxAge = epoch(txStart), seconds(txAge)
		s.Connected = seconds(connAge)
		out = append(out, s)
	}
	return out, rows.Err()
}

// pgClassify sets State, Idle and Background from the state and backend
// type: background processes show their type ("walsender · active").
func pgClassify(s *Session, state string) {
	s.Background = s.BackendType != "" && s.BackendType != pgClientBackend
	s.State = state
	if s.Background {
		s.State = s.BackendType
		if state != "" {
			s.State += " · " + state
		}
	}
	s.Idle = !s.Background && state == pgIdleState
}

// waitEvent is "Lock: transactionid".
func waitEvent(typ, name string) string {
	switch {
	case typ == "":
		return name
	case name == "":
		return typ
	}
	return typ + ": " + name
}

func (d *DB) pgCancel(ctx context.Context, pid int32, terminate bool) error {
	q := pgCancelQuery
	if terminate {
		q = pgTerminateQuery
	}
	var ok bool
	if err := d.db.QueryRowContext(ctx, q, pid).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return errNoSession(pid)
	}
	return nil
}

// pgInfo fills info section by section; a failing section keeps its
// error.
func (d *DB) pgInfo(ctx context.Context, info *ServerInfo) {
	var up *float64
	info.ServerErr = d.db.QueryRowContext(ctx, pgServerInfoQuery).Scan(&info.Version, &info.ShortVersion, &up)
	info.ShortVersion = shortVersion(info.ShortVersion)
	info.Uptime = seconds(up)

	var standby bool
	if info.RoleErr = d.db.QueryRowContext(ctx, pgRoleQuery).Scan(&standby, &info.Replicas); info.RoleErr == nil {
		info.Role = "primary"
		if standby {
			info.Role = "replica (in recovery)"
		}
	} else {
		info.Replicas = -1
	}

	if info.ConnectionsErr = d.db.QueryRowContext(ctx, pgConnectionsQuery).Scan(&info.Connections, &info.MaxConnections); info.ConnectionsErr != nil {
		info.Connections, info.MaxConnections = -1, -1
	}

	info.Databases, info.DatabaseCount, info.DatabasesErr = d.databaseSizes(ctx, pgDatabasesQuery)
	info.Settings, info.SettingsErr = d.pgSettings(ctx)
}

// databaseSizes reads (name, size, total count) rows.
func (d *DB) databaseSizes(ctx context.Context, q string) ([]DatabaseSize, int, error) {
	rows, err := d.db.QueryContext(ctx, q)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var (
		out   []DatabaseSize
		total int
	)
	for rows.Next() {
		var s DatabaseSize
		if err := rows.Scan(&s.Name, &s.Size, &total); err != nil {
			return nil, 0, err
		}
		out = append(out, s)
	}
	return out, total, rows.Err()
}

func (d *DB) pgSettings(ctx context.Context) ([]Setting, error) {
	rows, err := d.db.QueryContext(ctx, pgSettingsQuery)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Setting
	for rows.Next() {
		var s Setting
		if err := rows.Scan(&s.Name, &s.Value); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
