package sqldbtest

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/aurelius15/lode/internal/backend/sqldb"
)

// CancelCall is one Cancel that reached the fake (after the read-only and
// id checks).
type CancelCall struct {
	ID        string
	Terminate bool
}

// adminState is the fake's server activity and info. It is created from
// the flavor on first use, under Fake.mu.
type adminState struct {
	sessions  []sqldb.Session
	info      sqldb.ServerInfo
	readOnly  bool
	cancelErr error
	cancels   []CancelCall
}

// state returns the admin state; f.mu must be held.
func (f *Fake) state() *adminState {
	if f.admin == nil {
		f.admin = &adminState{sessions: sampleSessions(f.flavor), info: sampleInfo(f.flavor)}
	}
	return f.admin
}

// SetReadOnly makes Cancel refuse with sqldb.ErrReadOnly, as the real
// backend does on read-only connections.
func (f *Fake) SetReadOnly(on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state().readOnly = on
}

// SetSessions replaces the sessions Activity returns.
func (f *Fake) SetSessions(ss []sqldb.Session) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state().sessions = slices.Clone(ss)
}

// Sessions returns the current sessions (Cancel changes them).
func (f *Fake) Sessions() []sqldb.Session {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.state().sessions)
}

// SetCancelErr makes Cancel fail with err after recording the call.
func (f *Fake) SetCancelErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state().cancelErr = err
}

// CancelCalls returns the Cancel calls that passed the checks, oldest
// first.
func (f *Fake) CancelCalls() []CancelCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.state().cancels)
}

// SetInfo changes the info Info returns (for example to fail a section).
func (f *Fake) SetInfo(fn func(*sqldb.ServerInfo)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(&f.state().info)
}

// Activity implements sqldb.Admin.
func (f *Fake) Activity(ctx context.Context, includeIdle bool) ([]sqldb.Session, error) {
	if err := f.enter(ctx, "Activity"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	ss := slices.Clone(f.state().sessions)
	f.mu.Unlock()
	return sqldb.FilterIdle(ss, includeIdle), nil
}

// Cancel implements sqldb.Admin. A cancelled session becomes idle (its
// transaction stays open); a terminated one disappears.
func (f *Fake) Cancel(ctx context.Context, id string, terminate bool) error {
	if err := f.enter(ctx, "Cancel"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.state()
	if st.readOnly {
		return sqldb.ErrReadOnly
	}
	var err error
	if f.flavor == sqldb.Postgres {
		_, err = sqldb.ParsePID(id)
	} else {
		_, err = sqldb.ParseThreadID(id)
	}
	if err != nil {
		return err
	}
	st.cancels = append(st.cancels, CancelCall{ID: id, Terminate: terminate})
	if st.cancelErr != nil {
		return st.cancelErr
	}
	i := slices.IndexFunc(st.sessions, func(s sqldb.Session) bool { return s.ID == id })
	if i < 0 {
		return fmt.Errorf("session %s not found (it may have ended) or not permitted", id)
	}
	if terminate {
		st.sessions = slices.Delete(st.sessions, i, i+1)
		return nil
	}
	s := &st.sessions[i]
	s.Duration, s.WaitEvent = 0, ""
	switch {
	case f.flavor == sqldb.Postgres && s.TxAge >= 0:
		s.State = "idle in transaction"
	case f.flavor == sqldb.Postgres:
		s.State, s.Idle = "idle", true
	case s.TxAge >= 0:
		s.State, s.Query = "Sleep · in transaction", ""
	default:
		s.State, s.Query, s.Idle = "Sleep", "", true
	}
	return nil
}

// Info implements sqldb.Admin.
func (f *Fake) Info(ctx context.Context) (*sqldb.ServerInfo, error) {
	if err := f.enter(ctx, "Info"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	info := f.state().info
	info.Databases = slices.Clone(info.Databases)
	info.Settings = slices.Clone(info.Settings)
	return &info, nil
}

// sampleTx is the reference time of the sample transactions: transaction
// starts are sampleTx minus their age.
var sampleTx = time.Date(2026, 11, 30, 18, 24, 51, 0, time.UTC)

// reportQuery is a long multi-line statement (with a tab) for the side
// panel.
const reportQuery = "WITH daily AS (\n" +
	"  SELECT date_trunc('day', created_at) AS day, sum(total) AS revenue\n" +
	"  FROM orders\n" +
	"  WHERE created_at > now() - interval '90 days'\n" +
	"  GROUP BY 1\n" +
	")\n" +
	"SELECT day, revenue,\n" +
	"\tavg(revenue) OVER (ORDER BY day ROWS BETWEEN 6 PRECEDING AND CURRENT ROW) AS weekly\n" +
	"FROM daily\n" +
	"ORDER BY day"

// sampleSessions are active sessions of different durations, one long
// multi-line query, one inside a transaction, idle ones (one with an ANSI
// escape in its last query) and a background process.
func sampleSessions(flavor sqldb.Flavor) []sqldb.Session {
	sec := func(f float64) time.Duration { return time.Duration(f * float64(time.Second)) }
	tx := func(age time.Duration) (time.Time, time.Duration) { return sampleTx.Add(-age), age }
	s := func(id, user, db, client, state string, dur time.Duration, query, wait, app string, txAge time.Duration) sqldb.Session {
		out := sqldb.Session{
			ID: id, User: user, DB: db, Client: client, State: state, Duration: dur, Query: query,
			WaitEvent: wait, Application: app, TxAge: -1, Connected: -1, BackendType: "client backend",
		}
		if txAge >= 0 {
			out.TxStart, out.TxAge = tx(txAge)
		}
		return out
	}
	if flavor == sqldb.Postgres {
		ss := []sqldb.Session{
			s("4242", "app", "orders", "10.0.4.17:53422", "active", sec(252),
				"SELECT o.id, o.total, u.email FROM orders o JOIN users u ON u.id = o.user_id WHERE o.status = 'pending' ORDER BY o.created_at",
				"IO: DataFileRead", "billing-api", sec(252)),
			s("4250", "report", "orders", "10.0.4.30:41210", "active", sec(7512), reportQuery, "", "metabase", sec(7512)),
			s("4311", "app", "orders", "10.0.4.18:53501", "idle in transaction", sec(38),
				"UPDATE orders SET status = 'paid' WHERE id = 88213", "Client: ClientRead", "billing-api", sec(62)),
			s("4320", "app", "orders", "10.0.4.17:53430", "active", sec(3.2),
				"INSERT INTO events_log (level, message) VALUES ($1, $2)", "Lock: transactionid", "billing-api", sec(3.2)),
			s("4400", "app", "orders", "10.0.4.19:53800", "idle", sec(750), "COMMIT", "Client: ClientRead", "billing-api", -1),
			s("4401", "postgres", "orders", "local", "idle", sec(273600), "SELECT '\x1b[2J' AS cleared", "Client: ClientRead", "psql", -1),
			{ID: "61", State: "autovacuum launcher", Background: true, Duration: -1, WaitEvent: "Activity: AutovacuumMain",
				BackendType: "autovacuum launcher", TxAge: -1, Connected: sec(274320)},
		}
		for i := range ss[:6] {
			ss[i].Connected = sec(7800 + float64(i)*600)
		}
		ss[4].Idle, ss[5].Idle = true, true
		return ss
	}
	ss := []sqldb.Session{
		s("4242", "app", "app", "10.0.4.17:53422", "Query · executing", sec(252),
			"SELECT o.id, o.total, u.email FROM orders o JOIN users u ON u.id = o.user_id WHERE o.status = 'pending' ORDER BY o.created_at",
			"", "", sec(252)),
		s("4250", "report", "app_analytics", "10.0.4.30:41210", "Query · executing", sec(7512), reportQuery, "", "", sec(7512)),
		s("4311", "app", "app", "10.0.4.18:53501", "Sleep · in transaction", sec(38), "", "", "", sec(62)),
		s("4320", "app", "app", "10.0.4.17:53430", "Query · Waiting for table metadata lock", sec(3),
			"ALTER TABLE events_log ADD COLUMN source varchar(20)", "", "", -1),
		s("4400", "app", "app", "10.0.4.19:53800", "Sleep", sec(750), "", "", "", -1),
		s("4401", "root", "", "localhost", "Sleep", sec(273600), "", "", "", -1),
		{ID: "5", User: "event_scheduler", Client: "localhost", State: "Daemon · Waiting on empty queue", Background: true,
			Duration: sec(273600), BackendType: "Daemon", TxAge: -1, Connected: -1},
	}
	for i := range ss[:6] {
		ss[i].BackendType = "Query"
	}
	ss[2].BackendType, ss[4].BackendType, ss[5].BackendType = "Sleep", "Sleep", "Sleep"
	ss[4].Idle, ss[5].Idle = true, true
	return ss
}

// sampleInfo is a healthy server of the flavor.
func sampleInfo(flavor sqldb.Flavor) sqldb.ServerInfo {
	const (
		mb = 1 << 20
		gb = 1 << 30
	)
	switch flavor {
	case sqldb.Postgres:
		return sqldb.ServerInfo{
			Flavor:       flavor,
			Version:      "PostgreSQL 16.4 (Debian 16.4-1.pgdg120+1) on x86_64-pc-linux-gnu, compiled by gcc (Debian 12.2.0-14) 12.2.0, 64-bit",
			ShortVersion: "16.4",
			Uptime:       274320 * time.Second,
			Role:         "primary",
			Replicas:     1,
			Connections:  42, MaxConnections: 100,
			Databases: []sqldb.DatabaseSize{
				{Name: "orders", Size: 12*gb + 400*mb},
				{Name: "billing", Size: 3*gb + 100*mb},
				{Name: "analytics", Size: 840 * mb},
				{Name: "postgres", Size: 7_763_635},
			},
			DatabaseCount: 4,
			Settings: []sqldb.Setting{
				{Name: "max_connections", Value: "100"},
				{Name: "shared_buffers", Value: "4GB"},
				{Name: "work_mem", Value: "16MB"},
				{Name: "statement_timeout", Value: "30s"},
			},
		}
	case sqldb.MariaDB:
		info := sampleInfo(sqldb.MySQL)
		info.Flavor = flavor
		info.Version, info.ShortVersion = "11.4.4-MariaDB-ubu2404 (mariadb.org binary distribution)", "11.4.4"
		info.Replicas = 0
		info.Settings[3].Value = "STRICT_TRANS_TABLES,ERROR_FOR_DIVISION_BY_ZERO,NO_AUTO_CREATE_USER,NO_ENGINE_SUBSTITUTION"
		return info
	}
	return sqldb.ServerInfo{
		Flavor:       flavor,
		Version:      "8.4.3 (MySQL Community Server - GPL)",
		ShortVersion: "8.4.3",
		Uptime:       18720 * time.Second,
		Role:         "read-write",
		Replicas:     -1,
		Connections:  17, MaxConnections: 151,
		Databases: []sqldb.DatabaseSize{
			{Name: "app", Size: 2*gb + 100*mb},
			{Name: "app_analytics", Size: 16 * mb},
		},
		DatabaseCount: 2,
		SizesApprox:   true,
		Settings: []sqldb.Setting{
			{Name: "max_connections", Value: "151"},
			{Name: "innodb_buffer_pool_size", Value: "128MB"},
			{Name: "long_query_time", Value: "10s"},
			{Name: "sql_mode", Value: "ONLY_FULL_GROUP_BY,STRICT_TRANS_TABLES,NO_ZERO_IN_DATE,NO_ZERO_DATE,ERROR_FOR_DIVISION_BY_ZERO,NO_ENGINE_SUBSTITUTION"},
		},
	}
}
