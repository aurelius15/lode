//go:build integration

package sqldb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

// openEngine opens e as a dev (read-write) or prod (read-only) connection.
func openEngine(t *testing.T, e engine, env config.Env) *DB {
	t.Helper()
	pw := os.Getenv("LODE_TEST_PASSWORD")
	if pw == "" {
		t.Skip("LODE_TEST_PASSWORD not set (run via make it)")
	}
	c := &config.Connection{Name: "it", Type: e.typ, URL: e.url, Env: env, Valid: true}
	db, err := Open(c, secret.New(pw), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func forEachQueryEngine(t *testing.T, fn func(t *testing.T, ctx context.Context, e engine)) {
	if os.Getenv("LODE_TEST_PASSWORD") == "" {
		t.Skip("LODE_TEST_PASSWORD not set (run via make it)")
	}
	for _, e := range engines {
		t.Run(string(e.typ), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			t.Cleanup(cancel)
			fn(t, ctx, e)
		})
	}
}

func TestIntegrationQueryRows(t *testing.T) {
	forEachQueryEngine(t, func(t *testing.T, ctx context.Context, e engine) {
		db := openEngine(t, e, config.EnvProd)
		users := quoteIdent(db.flavor, e.ns) + ".users"
		res, err := db.Query(ctx, "SELECT id, email, name FROM "+users+" ORDER BY id;", 1000)
		if err != nil {
			t.Fatal(err)
		}
		if !res.HasRows() || len(res.Rows) != 120 || res.Truncated || res.Elapsed <= 0 {
			t.Fatalf("rows %d truncated %v elapsed %v", len(res.Rows), res.Truncated, res.Elapsed)
		}
		if res.Fields[1].Name != "email" || res.Rows[0][1] != "user1@example.com" || res.Rows[6][2] != nil {
			t.Errorf("fields %+v first %v seventh %v", res.Fields, res.Rows[0], res.Rows[6])
		}

		// The row limit caps the result and stops the rest on the server;
		// the pool stays usable.
		res, err = db.Query(ctx, "SELECT * FROM "+quoteIdent(db.flavor, e.ns)+".order_items", 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Rows) != 10 || !res.Truncated {
			t.Fatalf("limit: rows %d truncated %v", len(res.Rows), res.Truncated)
		}
		res, err = db.Query(ctx, "SELECT COUNT(*) FROM "+users, 10)
		if err != nil || toInt(res.Rows[0][0]) != 120 || res.Truncated {
			t.Fatalf("after limit: %v %+v", err, res)
		}
		if _, err := db.Query(ctx, " -- nothing\n ; ", 10); !errors.Is(err, ErrEmptyStatement) {
			t.Errorf("blank statement: %v", err)
		}
		if _, err := db.Query(ctx, "SELECT * FROM no_such_table_lode", 10); err == nil {
			t.Error("server error not returned")
		}
	})
}

func TestIntegrationQueryRowsAffected(t *testing.T) {
	forEachQueryEngine(t, func(t *testing.T, ctx context.Context, e engine) {
		db := openEngine(t, e, config.EnvDev)
		pg := e.typ == config.TypePostgres
		run := func(stmt string) *QueryResult {
			t.Helper()
			res, err := db.Query(ctx, stmt, 100)
			if err != nil {
				t.Fatalf("%s: %v", stmt, err)
			}
			return res
		}
		_, _ = db.Query(ctx, "DROP TABLE IF EXISTS lode_it_query", 0)
		t.Cleanup(func() { _, _ = db.Query(context.Background(), "DROP TABLE IF EXISTS lode_it_query", 0) })

		res := run("CREATE TABLE lode_it_query (id int PRIMARY KEY, v text)")
		if res.HasRows() || pg && res.Command != "CREATE TABLE" {
			t.Errorf("create: %+v", res)
		}
		res = run("INSERT INTO lode_it_query VALUES (1, 'a'), (2, 'b'), (3, 'c')")
		if res.HasRows() || res.RowsAffected != 3 || pg && res.Command != "INSERT 0 3" {
			t.Errorf("insert: affected %d command %q", res.RowsAffected, res.Command)
		}
		res = run("UPDATE lode_it_query SET v = 'z' WHERE id >= 2")
		if res.RowsAffected != 2 {
			t.Errorf("update: affected %d", res.RowsAffected)
		}
		res = run("DELETE FROM lode_it_query")
		if res.RowsAffected != 3 {
			t.Errorf("delete: affected %d", res.RowsAffected)
		}
		// Review finding: a write returning more rows than the limit must
		// not be cancelled (that would roll it back behind a good-looking
		// result).
		if e.typ != config.TypeMySQL { // MySQL has no RETURNING
			run("INSERT INTO lode_it_query SELECT n, 'a' FROM (" + seriesSQL(e.typ, 50000) + ") s")
			res, err := db.Query(ctx, "DELETE FROM lode_it_query RETURNING id", 10)
			if err != nil || len(res.Rows) != 10 || !res.Truncated {
				t.Fatalf("delete returning: %v %+v", err, res)
			}
			if res := run("SELECT COUNT(*) FROM lode_it_query"); toInt(res.Rows[0][0]) != 0 {
				t.Fatalf("the capped DELETE … RETURNING was undone: %v rows left", res.Rows[0][0])
			}
		}
		if res := run("BEGIN"); !res.SessionReset {
			t.Error("BEGIN should reset the session")
		}
		if res := run("SELECT COUNT(*) FROM lode_it_query"); toInt(res.Rows[0][0]) != 0 {
			t.Errorf("count = %v", res.Rows[0][0])
		}
	})
}

// TestIntegrationQueryCancel checks that cancelling the context stops the
// statement on the server (SPEC §11: "the DB shows it cancelled").
func TestIntegrationQueryCancel(t *testing.T) {
	forEachQueryEngine(t, func(t *testing.T, ctx context.Context, e engine) {
		db := openEngine(t, e, config.EnvProd)
		stmt, running := "SELECT SLEEP(30) AS lode_cancel_probe",
			"SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE INFO LIKE '%lode_cancel_probe%' AND ID <> CONNECTION_ID()"
		if e.typ == config.TypePostgres {
			stmt, running = "SELECT pg_sleep(30) AS lode_cancel_probe",
				"SELECT count(*) FROM pg_stat_activity WHERE query LIKE '%lode_cancel_probe%' AND state = 'active' AND pid <> pg_backend_pid()"
		}
		qctx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		start := time.Now()
		go func() {
			_, err := db.Query(qctx, stmt, 10)
			done <- err
		}()
		// Wait until the server runs it.
		waitCount(t, ctx, db, running, 1, 5*time.Second)
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled query returned %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("cancel did not stop the query")
		}
		waitCount(t, ctx, db, running, 0, 2*time.Second) // stopped, not left to run on
		if time.Since(start) > 15*time.Second {
			t.Fatalf("took %v", time.Since(start))
		}
		if res, err := db.Query(ctx, "SELECT 1", 10); err != nil || len(res.Rows) != 1 {
			t.Fatalf("pool after cancel: %v", err)
		}
	})
}

// seriesSQL returns a query of rows n = 1..count (a multiple of 1000 on
// MySQL / MariaDB, whose recursion depth is capped at 1000).
func seriesSQL(typ config.Type, count int) string {
	if typ == config.TypePostgres {
		return fmt.Sprintf("SELECT generate_series(1, %d) AS n", count)
	}
	return fmt.Sprintf("WITH RECURSIVE a (n) AS (SELECT 0 UNION ALL SELECT n + 1 FROM a WHERE n < 999) "+
		"SELECT x.n * 1000 + y.n + 1 AS n FROM a x CROSS JOIN a y WHERE x.n < %d", count/1000)
}

// waitCount polls a COUNT query until it returns want.
func waitCount(t *testing.T, ctx context.Context, db *DB, q string, want int64, within time.Duration) {
	t.Helper()
	var got int64
	for range int(within / (50 * time.Millisecond)) {
		if err := db.db.QueryRowContext(ctx, q).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got == want {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s: %d, want %d", q, got, want)
}

// TestIntegrationQueryReadOnly checks that writes fail on read-only
// connections, also after a statement tried to turn read-only off.
func TestIntegrationQueryReadOnly(t *testing.T) {
	forEachQueryEngine(t, func(t *testing.T, ctx context.Context, e engine) {
		ro := openEngine(t, e, config.EnvProd)
		rw := openEngine(t, e, config.EnvDev)
		t.Cleanup(func() { _, _ = rw.Query(context.Background(), "DROP TABLE IF EXISTS lode_it_bypass", 0) })

		off := []string{"SET SESSION transaction_read_only = 0"}
		switch e.typ {
		case config.TypePostgres:
			off = []string{"SET default_transaction_read_only = off", "SELECT set_config('default_transaction_read_only', 'off', false)"}
		case config.TypeMariaDB:
			off = []string{"SET SESSION tx_read_only = 0"}
		}
		for _, stmt := range off {
			// Run it on every pooled connection's worth of attempts.
			for range 4 {
				_, _ = ro.Query(ctx, stmt, 1)
			}
			_, err := ro.Query(ctx, "CREATE TABLE lode_it_bypass (id int)", 1)
			if err == nil {
				t.Fatalf("read-only connection created a table after %q", stmt)
			}
			if !strings.Contains(strings.ToLower(err.Error()), "read") {
				t.Errorf("error does not mention read-only: %v", err)
			}
			t.Logf("%s: %v", stmt, err)
		}
		users := quoteIdent(ro.flavor, e.ns) + ".users"
		if _, err := ro.Query(ctx, fmt.Sprintf("UPDATE %s SET name = name WHERE id = 1", users), 1); err == nil {
			t.Fatal("read-only connection could update")
		}
	})
}
