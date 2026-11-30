//go:build integration

package tui

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/backend/sqldb"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

// TestIntegrationSQLWorkspaces drives the real app against the seeded
// services (make it) through example.config.yaml: browse, preview, record
// view and DDL on Postgres, MySQL and MariaDB.
func TestIntegrationSQLWorkspaces(t *testing.T) {
	if os.Getenv("LODE_TEST_PASSWORD") == "" {
		t.Skip("LODE_TEST_PASSWORD not set (run via make it)")
	}
	old := cmdTimeout
	cmdTimeout = 10 * time.Second
	t.Cleanup(func() { cmdTimeout = old })

	cfg := config.Load("../../example.config.yaml")
	secrets := secret.NewResolver(true)
	checker := backend.NewChecker(secrets, 5*time.Second)
	open := func(ctx context.Context, c config.Connection, timeout time.Duration) (sqldb.SQL, error) {
		return backend.OpenSQL(ctx, secrets, &c, timeout)
	}
	cases := map[string]struct{ ns, ddl string }{
		"pg-local":      {"public", "-- Reconstructed by lode"},
		"pg-prod-sim":   {"public", "CREATE TABLE public.users ("},
		"mysql-local":   {"lode", "CREATE TABLE `users`"},
		"mariadb-local": {"lode", "CREATE TABLE `users`"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			check := func(ctx context.Context, c *config.Connection) backend.Result {
				if !c.Type.IsSQL() {
					return backend.Result{}
				}
				return checker.Check(ctx, c)
			}
			m := newModel(t, Options{Config: cfg, Checker: check, OpenSQL: open}, 140, 40)
			defer func() { _, _ = m.quit() }()
			m = openByFilter(t, m, name)
			v := view(m)
			for _, want := range []string{tc.ns + " · 7 tables", "users", "wide_table", "Order Archive", "v_order_totals", "view"} {
				if !strings.Contains(v, want) {
					t.Fatalf("tables view lacks %q:\n%s", want, v)
				}
			}
			// events_log, Order Archive, order_items, orders, users,
			// v_order_totals, wide_table: users is third from the bottom.
			m = drive(t, m, keyMsg("G"), keyMsg("k"), keyMsg("k"))
			if v := view(m); !strings.Contains(v, tc.ns+".users") || !strings.Contains(v, "COLUMNS") || !strings.Contains(v, "email") {
				t.Fatalf("side panel:\n%s", v)
			}
			m = drive(t, m, keyMsg("enter"))
			v = view(m)
			if !strings.Contains(v, "rows 1–100") || !strings.Contains(v, "user1@example.com") || !strings.Contains(v, "NULL") {
				t.Fatalf("data view:\n%s", v)
			}
			m = drive(t, m, keyMsg("n"))
			if v := view(m); !strings.Contains(v, "rows 101–120") {
				t.Fatalf("page 2:\n%s", v)
			}
			m = drive(t, m, keyMsg("N"), keyMsg("enter"))
			v = view(m)
			if !strings.Contains(v, `"plan": "free"`) || !strings.Contains(v, "avatar-1") {
				t.Fatalf("record view:\n%s", v)
			}
			t.Logf("record view:\n%s", v)
			m = drive(t, m, keyMsg("esc"), keyMsg("esc"), keyMsg("d"))
			if v := view(m); !strings.Contains(v, tc.ddl) {
				t.Fatalf("DDL view:\n%s", v)
			}
			// The next namespace (* or the second one) has the sessions table.
			m = drive(t, m, keyMsg("esc"), keyMsg("s"))
			if v := view(m); !strings.Contains(v, "sessions") {
				t.Fatalf("next namespace:\n%s", v)
			}
			t.Logf("tables:\n%s", view(m))
		})
	}
}
