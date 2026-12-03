//go:build integration

package sqldb

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aurelius15/lode/internal/config"
)

// sleeper runs a 30 s sleep tagged with probe on its own read-write
// connection and returns the session id once Activity shows it, and a
// channel with the statement's outcome.
func sleeper(t *testing.T, ctx context.Context, e engine, admin *DB, probe string) (string, <-chan error) {
	t.Helper()
	db := openEngine(t, e, config.EnvDev)
	stmt := fmt.Sprintf("SELECT SLEEP(30) AS %s", probe)
	if e.typ == config.TypePostgres {
		stmt = fmt.Sprintf("SELECT pg_sleep(30) AS %s", probe)
	}
	done := make(chan error, 1)
	go func() {
		_, err := db.db.ExecContext(ctx, stmt)
		done <- err
	}()
	var s Session
	deadline := time.Now().Add(5 * time.Second)
	for {
		ss, err := admin.Activity(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		if i := findQuery(ss, probe); i >= 0 {
			s = ss[i]
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Activity never showed %s: %+v", probe, ss)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return s.ID, done
}

// ownIDQuery returns the session id of the connection running it.
func ownIDQuery(e engine) string {
	if e.typ == config.TypePostgres {
		return "SELECT pg_backend_pid()"
	}
	return "SELECT CONNECTION_ID()"
}

func findQuery(ss []Session, probe string) int {
	for i, s := range ss {
		if strings.Contains(s.Query, probe) {
			return i
		}
	}
	return -1
}

func findID(ss []Session, id string) int {
	for i, s := range ss {
		if s.ID == id {
			return i
		}
	}
	return -1
}

// TestIntegrationAdminActivity checks that Activity lists another
// connection's running statement with its details, not lode's own
// session, and hides idle sessions unless asked.
func TestIntegrationAdminActivity(t *testing.T) {
	forEachQueryEngine(t, func(t *testing.T, ctx context.Context, e engine) {
		admin := openEngine(t, e, config.EnvDev)
		probe := "lode_admin_probe_" + strings.ToLower(string(e.typ))
		qctx, cancel := context.WithCancel(ctx)
		defer cancel()
		id, done := sleeper(t, qctx, e, admin, probe)
		// An idle session.
		idleDB := openEngine(t, e, config.EnvDev)
		idleConn, err := idleDB.db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = idleConn.Close() }()
		var idleID string
		if err := idleConn.QueryRowContext(ctx, ownIDQuery(e)).Scan(&idleID); err != nil {
			t.Fatal(err)
		}

		all, err := admin.Activity(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		i := findID(all, id)
		if i < 0 {
			t.Fatalf("session %s missing with idle shown", id)
		}
		s := all[i]
		t.Logf("%+v", s)
		if s.Idle || s.Background || s.User == "" || s.Client == "" || s.Duration < 0 || s.Duration > time.Minute {
			t.Errorf("running session: %+v", s)
		}
		if e.typ == config.TypePostgres {
			if s.State != "active" || s.DB != "lode" || s.Application != "lode" || s.Connected < 0 {
				t.Errorf("postgres session: %+v", s)
			}
			// pg_sleep waits on a timeout event.
			if !strings.HasPrefix(s.WaitEvent, "Timeout") {
				t.Errorf("wait event %q", s.WaitEvent)
			}
		} else if !strings.HasPrefix(s.State, "Query") || s.DB != "lode" {
			t.Errorf("mysql session: %+v", s)
		}
		// lode's own session is never listed: the one running Activity
		// has a different id from every listed one, which we cannot see
		// directly, so check that no listed query is the activity query.
		for _, s := range all {
			if strings.Contains(s.Query, "PROCESSLIST") || strings.Contains(s.Query, "pg_stat_activity") {
				t.Errorf("own session listed: %+v", s)
			}
		}
		if i := findID(all, idleID); i < 0 || !all[i].Idle || all[i].Background {
			t.Errorf("idle session %s: %+v", idleID, all)
		}
		background := 0
		for _, s := range all {
			if s.Background {
				background++
				t.Logf("background: %+v", s)
			}
		}
		// MariaDB lists no internal threads in PROCESSLIST; MySQL has
		// the event scheduler.
		if e.typ != config.TypeMariaDB && background == 0 {
			t.Error("no background process")
		}
		busy, err := admin.Activity(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range busy {
			if s.Idle || s.Background {
				t.Errorf("idle session without includeIdle: %+v", s)
			}
		}
		if findID(busy, id) < 0 || findID(busy, idleID) >= 0 {
			t.Errorf("without idle: %+v", busy)
		}
		cancel()
		t.Logf("sleeper after cancel: %v", <-done)
	})
}

// TestIntegrationAdminTransaction checks the transaction start of a
// session idle inside a transaction.
func TestIntegrationAdminTransaction(t *testing.T) {
	forEachQueryEngine(t, func(t *testing.T, ctx context.Context, e engine) {
		admin := openEngine(t, e, config.EnvDev)
		other := openEngine(t, e, config.EnvDev)
		conn, err := other.db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		if _, err := conn.ExecContext(ctx, "BEGIN"); err != nil {
			t.Fatal(err)
		}
		defer func() { _, _ = conn.ExecContext(context.Background(), "ROLLBACK") }()
		users := quoteIdent(other.flavor, e.ns) + ".users"
		// SELECT … FOR UPDATE starts an InnoDB transaction (a plain
		// SELECT does not show in INNODB_TRX).
		if _, err := conn.ExecContext(ctx, "SELECT id FROM "+users+" WHERE id = 1 FOR UPDATE"); err != nil {
			t.Fatal(err)
		}
		var id string
		if err := conn.QueryRowContext(ctx, ownIDQuery(e)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1100 * time.Millisecond)
		ss, err := admin.Activity(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		i := findID(ss, id)
		if i < 0 {
			t.Fatalf("session in a transaction hidden as idle: %s", id)
		}
		s := ss[i]
		t.Logf("%+v", s)
		if s.TxStart.IsZero() || s.TxAge < time.Second || s.TxAge > time.Minute || time.Since(s.TxStart) > time.Minute {
			t.Errorf("transaction: start %v age %v", s.TxStart, s.TxAge)
		}
		want := "idle in transaction"
		if e.typ != config.TypePostgres {
			want = "Sleep · in transaction"
		}
		if s.State != want || s.Idle {
			t.Errorf("state %q idle %v", s.State, s.Idle)
		}
	})
}

// TestIntegrationAdminCancel checks that Cancel(id, false) stops the
// statement and keeps the session, and Cancel(id, true) ends it.
func TestIntegrationAdminCancel(t *testing.T) {
	forEachQueryEngine(t, func(t *testing.T, ctx context.Context, e engine) {
		admin := openEngine(t, e, config.EnvDev)
		probe := "lode_cancel_admin_" + strings.ToLower(string(e.typ))
		id, done := sleeper(t, ctx, e, admin, probe)
		start := time.Now()
		if err := admin.Cancel(ctx, id, false); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			t.Logf("cancelled after %v: %v", time.Since(start), err)
			if e.typ == config.TypePostgres && (err == nil || !strings.Contains(err.Error(), "canceling statement")) {
				t.Errorf("postgres cancel: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("Cancel did not stop the statement")
		}
		// The session survives: it is still listed by its id and goes idle.
		// MariaDB can show the killed statement ("Query · Writing to net")
		// for a moment after the client got the error, so let it settle.
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			ss, err := admin.Activity(ctx, true)
			if err != nil {
				t.Fatal(err)
			}
			i := findID(ss, id)
			if i < 0 {
				t.Fatalf("session %s gone after cancel: %+v", id, ss)
			}
			if st := ss[i].State; st == "idle" || st == "Sleep" {
				break
			}
			if time.Now().After(deadline) {
				t.Errorf("session %s after cancel: %+v", id, ss[i])
				break
			}
		}

		// Terminate a second sleeper.
		id2, done2 := sleeper(t, ctx, e, admin, probe+"_2")
		if err := admin.Cancel(ctx, id2, true); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done2:
			if err == nil {
				t.Error("terminated statement succeeded")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("terminate did not stop the statement")
		}
		gone := false
		for range 40 {
			ss, err := admin.Activity(ctx, true)
			if err != nil {
				t.Fatal(err)
			}
			if findID(ss, id2) < 0 {
				gone = true
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if !gone {
			t.Errorf("terminated session %s still listed", id2)
		}

		// Unknown and invalid ids.
		unknown := "2000000000"
		if err := admin.Cancel(ctx, unknown, false); err == nil || !strings.Contains(err.Error(), "not found") {
			t.Errorf("unknown id: %v", err)
		}
		for _, bad := range []string{"", "0", "-1", "1; DROP TABLE users", "abc"} {
			if err := admin.Cancel(ctx, bad, true); err == nil || !strings.Contains(err.Error(), "invalid session id") {
				t.Errorf("id %q: %v", bad, err)
			}
		}
	})
}

// TestIntegrationAdminReadOnly checks that read-only (env: prod)
// connections refuse to cancel or terminate, before reaching the server.
func TestIntegrationAdminReadOnly(t *testing.T) {
	forEachQueryEngine(t, func(t *testing.T, ctx context.Context, e engine) {
		ro := openEngine(t, e, config.EnvProd)
		admin := openEngine(t, e, config.EnvDev)
		probe := "lode_ro_admin_" + strings.ToLower(string(e.typ))
		qctx, cancel := context.WithCancel(ctx)
		defer cancel()
		id, done := sleeper(t, qctx, e, admin, probe)
		for _, terminate := range []bool{false, true} {
			if err := ro.Cancel(ctx, id, terminate); !errors.Is(err, ErrReadOnly) {
				t.Fatalf("terminate=%v: %v", terminate, err)
			}
		}
		// The statement still runs.
		ss, err := ro.Activity(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		if findID(ss, id) < 0 {
			t.Fatalf("session %s gone after refused cancels", id)
		}
		if err := admin.Cancel(ctx, id, false); err != nil {
			t.Fatal(err)
		}
		t.Logf("sleeper after cancel: %v", <-done)
	})
}

// TestIntegrationAdminInfo checks that Info reads every section.
func TestIntegrationAdminInfo(t *testing.T) {
	forEachQueryEngine(t, func(t *testing.T, ctx context.Context, e engine) {
		db := openEngine(t, e, config.EnvProd)
		info, err := db.Info(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%+v", *info)
		for name, err := range map[string]error{
			"server": info.ServerErr, "role": info.RoleErr, "connections": info.ConnectionsErr,
			"databases": info.DatabasesErr, "settings": info.SettingsErr,
		} {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
		if info.Version == "" || info.ShortVersion == "" || strings.ContainsAny(info.ShortVersion, " -") || info.Uptime <= 0 {
			t.Errorf("server: %q %q %v", info.Version, info.ShortVersion, info.Uptime)
		}
		if info.Connections < 1 || info.MaxConnections < info.Connections {
			t.Errorf("connections %d / %d", info.Connections, info.MaxConnections)
		}
		found := false
		for _, d := range info.Databases {
			if d.Name == e.ns || e.typ == config.TypePostgres && d.Name == "lode" {
				found = d.Size > 0
			}
			if d.Name == "information_schema" || d.Name == "mysql" || strings.HasPrefix(d.Name, "template") {
				t.Errorf("system database listed: %s", d.Name)
			}
		}
		if !found || info.DatabaseCount < len(info.Databases) || len(info.Databases) > InfoDatabases {
			t.Errorf("databases %+v count %d", info.Databases, info.DatabaseCount)
		}
		for i := 1; i < len(info.Databases); i++ {
			if info.Databases[i].Size > info.Databases[i-1].Size {
				t.Errorf("databases not sorted by size: %+v", info.Databases)
			}
		}
		want := []string{"max_connections", "innodb_buffer_pool_size", "long_query_time", "sql_mode"}
		if e.typ == config.TypePostgres {
			want = []string{"max_connections", "shared_buffers", "work_mem", "statement_timeout"}
		}
		if len(info.Settings) != len(want) {
			t.Fatalf("settings %+v", info.Settings)
		}
		for i, s := range info.Settings {
			if s.Name != want[i] || s.Value == "" {
				t.Errorf("setting %d: %+v", i, s)
			}
		}
		if fmt.Sprint(info.MaxConnections) != info.Settings[0].Value {
			t.Errorf("max_connections %d vs %q", info.MaxConnections, info.Settings[0].Value)
		}
		switch e.typ {
		case config.TypePostgres:
			if info.Role != "primary" || info.Replicas != 0 || info.SizesApprox {
				t.Errorf("role %q replicas %d", info.Role, info.Replicas)
			}
		case config.TypeMariaDB:
			if info.Role != "read-write" || info.Replicas != 0 || !info.SizesApprox {
				t.Errorf("role %q replicas %d", info.Role, info.Replicas)
			}
		default:
			if info.Role != "read-write" || info.Replicas != -1 || !info.SizesApprox {
				t.Errorf("role %q replicas %d", info.Role, info.Replicas)
			}
		}
	})
}
