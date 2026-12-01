//go:build integration

package sqldb

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/aurelius15/lode/internal/config"
)

// TestIntegrationReadCancel checks that the Data view's pages and the
// side-panel / DDL loads stop on the server when their context is
// cancelled (M7 follow-up): MySQL / MariaDB send KILL QUERY like the
// Query tab, instead of leaving the statement running until the server
// notices the closed connection. Postgres sends a cancel request for
// every request (TestIntegrationQueryCancel covers it).
func TestIntegrationReadCancel(t *testing.T) {
	forEachQueryEngine(t, func(t *testing.T, ctx context.Context, e engine) {
		if e.typ == config.TypePostgres {
			t.Skip("Postgres cancels every request with a cancel request")
		}
		rw := openEngine(t, e, config.EnvDev)
		view := fmt.Sprintf("lode_it_slow_%d", time.Now().UnixNano())
		qview := quoteIdent(rw.flavor, e.ns) + "." + quoteIdent(rw.flavor, view)
		if _, err := rw.db.ExecContext(ctx, "CREATE VIEW "+qview+" AS SELECT SLEEP(30) AS lode_slow"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = rw.db.ExecContext(context.Background(), "DROP VIEW IF EXISTS "+qview) })

		running := func(probe string) string {
			return "SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE INFO LIKE '%" + probe + "%' AND ID <> CONNECTION_ID()"
		}
		// cancelled runs fn until the server runs its statement, cancels
		// it (and closes db right away when closeAfter is set) and checks
		// that the statement is gone from PROCESSLIST within 2 s.
		cancelled := func(t *testing.T, db *DB, probe string, closeAfter bool, fn func(ctx context.Context) error) {
			t.Helper()
			rctx, cancel := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() { done <- fn(rctx) }()
			waitCount(t, ctx, rw, running(probe), 1, 5*time.Second)
			cancel()
			if closeAfter {
				// Close waits for the cancelled read's KILL QUERY.
				_ = db.Close()
			}
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("cancelled read returned %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("cancel did not stop the read")
			}
			waitCount(t, ctx, rw, running(probe), 0, 2*time.Second)
		}

		t.Run("page", func(t *testing.T) {
			db := openEngine(t, e, config.EnvProd)
			cancelled(t, db, view, false, func(ctx context.Context) error {
				_, _, err := db.Page(ctx, e.ns, view, PageCursor{}, 10)
				return err
			})
			// The pool is usable afterwards.
			if rs, _, err := db.Page(ctx, e.ns, "users", PageCursor{}, 5); err != nil || len(rs.Rows) != 5 {
				t.Fatalf("page after cancel: %v", err)
			}
		})
		// Describe, DDL, Tables and Namespaces run as the same kind of
		// read; none of their catalog queries can be made slow on demand,
		// so a slow statement stands in for them.
		t.Run("read", func(t *testing.T) {
			db := openEngine(t, e, config.EnvProd)
			cancelled(t, db, "lode_read_probe", false, func(ctx context.Context) error {
				return db.read(ctx, func(ctx context.Context) error {
					_, err := db.query(ctx, "SELECT SLEEP(30) AS lode_read_probe")
					return err
				})
			})
			if det, err := db.Describe(ctx, e.ns, "users"); err != nil || len(det.Columns) == 0 {
				t.Fatalf("describe after cancel: %v", err)
			}
		})
		t.Run("close", func(t *testing.T) {
			db := openEngine(t, e, config.EnvProd)
			cancelled(t, db, view, true, func(ctx context.Context) error {
				_, _, err := db.Page(ctx, e.ns, view, PageCursor{}, 10)
				return err
			})
		})
	})
}
