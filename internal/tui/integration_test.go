//go:build integration

package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/backend/kafka"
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
			// The seed's seven, plus the scratch tables (itTablePrefix)
			// internal/backend/sqldb's tests hold at the moment.
			count := fmt.Sprintf("%s · %d tables", tc.ns, 7+strings.Count(v, itTablePrefix))
			for _, want := range []string{count, "users", "wide_table", "Order Archive", "v_order_totals", "view"} {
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

// TestIntegrationKafkaWorkspace drives the real app against the seeded
// compose Kafka through example.config.yaml (M4 done-when): topics, a
// bounded read from oldest, filter, export and produce, without creating
// a consumer group.
func TestIntegrationKafkaWorkspace(t *testing.T) {
	if os.Getenv("LODE_TEST_PASSWORD") == "" {
		t.Skip("LODE_TEST_PASSWORD not set (run via make it)")
	}
	old := cmdTimeout
	// A following consumer's next batch blocks until a record arrives;
	// the synchronous driver gives up on it after this long.
	cmdTimeout = 3 * time.Second
	t.Cleanup(func() { cmdTimeout = old })

	cfg := config.Load("../../example.config.yaml")
	secrets := secret.NewResolver(true)
	open := func(ctx context.Context, c config.Connection, timeout time.Duration) (kafka.Kafka, error) {
		return backend.OpenKafka(ctx, secrets, &c, timeout)
	}
	adm, err := kgo.NewClient(kgo.SeedBrokers("localhost:19092"))
	if err != nil {
		t.Fatal(err)
	}
	defer adm.Close()
	groups := func() []string {
		ls, err := kadm.NewClient(adm).ListGroups(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return ls.Groups()
	}
	before := groups()

	home := t.TempDir()
	m := newModel(t, Options{Config: cfg, Checker: func(context.Context, *config.Connection) backend.Result { return backend.Result{} },
		OpenKafka: open, HomeDir: home, Now: time.Now}, 160, 40)
	defer func() { _, _ = m.quit() }()
	m = openByFilter(t, m, "kafka-local")
	v := view(m)
	for _, want := range []string{"lode.orders", "lode.users.cdc", "compact", "lode.paging"} {
		if !strings.Contains(v, want) {
			t.Fatalf("topics lack %q:\n%s", want, v)
		}
	}
	// Select lode.orders, stop following, read from oldest to the end.
	m = drive(t, m, append([]tea.Msg{keyMsg("/")}, typeKeys("lode.orders")...)...)
	m = drive(t, m, keyMsg("enter"))
	if v := view(m); !strings.Contains(v, "partitions 6 · RF 1 · cleanup delete") {
		t.Fatalf("side panel:\n%s", v)
	}
	m = drive(t, m, keyMsg("enter"), keyMsg("f"))
	m = drive(t, m, keyMsg("o"), tea.KeyMsg{Type: tea.KeyRight}, tea.KeyMsg{Type: tea.KeyRight}, keyMsg("enter"))
	if v := view(m); !strings.Contains(v, "lode.orders · from: oldest · end reached · 6") || !strings.Contains(v, "trace-id") {
		t.Fatalf("oldest:\n%s", v)
	}
	m = drive(t, m, append([]tea.Msg{keyMsg("/")}, typeKeys("re:order-8800[0-9]$")...)...)
	m = drive(t, m, keyMsg("enter"), keyMsg("e"), keyMsg("enter"))
	files, _ := filepath.Glob(filepath.Join(home, "Downloads", "kafka-local-lode.orders-*.jsonl"))
	if len(files) != 1 {
		t.Fatalf("export: %v\n%s", files, view(m))
	}
	data, _ := os.ReadFile(files[0])
	if n := strings.Count(string(data), "\n"); n != 10 || !strings.Contains(string(data), `"key":"order-88000"`) {
		t.Fatalf("exported %d lines:\n%.300s", n, data)
	}

	if added := newGroups(before, groups()); len(added) > 0 {
		t.Fatalf("browsing created consumer groups %v (before: %v)", added, before)
	}
}

// make it runs the packages at the same time against the same services,
// so a check here can see what another package's test creates meanwhile.
// Those tests name what they create with these prefixes, which lode and
// the seed never use.
const (
	// itTablePrefix: internal/backend/sqldb's scratch tables and views.
	itTablePrefix = "lode_it_"
	// itGroupPrefix: consumer groups (internal/backend/kafka's itGroup,
	// the offset-reset wizard's here).
	itGroupPrefix = "lode-it-"
)

// newGroups returns the groups in after that are not in before, other
// than those of tests running meanwhile (itGroupPrefix).
func newGroups(before, after []string) []string {
	var added []string
	for _, g := range after {
		if !strings.HasPrefix(g, itGroupPrefix) && !slices.Contains(before, g) {
			added = append(added, g)
		}
	}
	return added
}

// TestIntegrationQueryTab runs, cancels and exports queries through the
// Query tab on Postgres, MySQL and MariaDB (M3 done-when).
func TestIntegrationQueryTab(t *testing.T) {
	if os.Getenv("LODE_TEST_PASSWORD") == "" {
		t.Skip("LODE_TEST_PASSWORD not set (run via make it)")
	}
	old := cmdTimeout
	cmdTimeout = 10 * time.Second
	t.Cleanup(func() { cmdTimeout = old })

	cfg := config.Load("../../example.config.yaml")
	secrets := secret.NewResolver(true)
	open := func(ctx context.Context, c config.Connection, timeout time.Duration) (sqldb.SQL, error) {
		return backend.OpenSQL(ctx, secrets, &c, timeout)
	}
	cases := map[string]struct{ users, sleep, label string }{
		"pg-local":      {"public.users", "select pg_sleep(30)", "'User ' || id"},
		"pg-prod-sim":   {"public.users", "select pg_sleep(30)", "'User ' || id"},
		"mysql-local":   {"lode.users", "select sleep(30)", "concat('User ', id)"},
		"mariadb-local": {"lode.users", "select sleep(30)", "concat('User ', id)"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			m := newModel(t, Options{Config: cfg, Checker: func(context.Context, *config.Connection) backend.Result { return backend.Result{} },
				OpenSQL: open, HomeDir: home, StateDir: t.TempDir()}, 140, 40)
			defer func() { _, _ = m.quit() }()
			m = drive(t, openByFilter(t, m, name), keyMsg("2"))
			m = run(t, m, "select id, email, name from "+tc.users+" order by id")
			if v := view(m); !strings.Contains(v, "result · 120 rows") || !strings.Contains(v, "user1@example.com") {
				t.Fatalf("query:\n%s", v)
			}
			m = drive(t, m, keyMsg("esc"), keyMsg("e"), keyMsg("enter"))
			files, _ := filepath.Glob(filepath.Join(home, "Downloads", name+"-*.csv"))
			if len(files) != 1 {
				t.Fatalf("export: %v\n%s", files, view(m))
			}
			data, _ := os.ReadFile(files[0])
			if !strings.HasPrefix(string(data), "id,email,name\n1,user1@example.com,User 1\n") {
				t.Fatalf("csv:\n%.200s", data)
			}

			// A write: rows affected, or refused on the read-only connection.
			m = drive(t, m, keyMsg("i"), tea.KeyMsg{Type: tea.KeyCtrlU})
			m = run(t, m, "update "+tc.users+" set name = upper(name) where id <= 2")
			v := view(m)
			if name == "pg-prod-sim" {
				if !strings.Contains(v, "read-only") {
					t.Fatalf("read-only write:\n%s", v)
				}
			} else {
				if !strings.Contains(v, "2 rows affected") {
					t.Fatalf("update:\n%s", v)
				}
				// Put the seed back.
				m = drive(t, m, tea.KeyMsg{Type: tea.KeyCtrlU})
				m = run(t, m, "update "+tc.users+" set name = "+tc.label+" where id <= 2")
				if v := view(m); !strings.Contains(v, "2 rows affected") {
					t.Fatalf("revert:\n%s", v)
				}
			}

			// A long statement is cancelled with ctrl+c.
			cmdTimeout = 50 * time.Millisecond // shorter than a spinner tick
			m = drive(t, m, tea.KeyMsg{Type: tea.KeyCtrlU})
			m = run(t, m, tc.sleep)
			cmdTimeout = 10 * time.Second
			if !strings.Contains(view(m), "running") {
				t.Fatalf("not running:\n%s", view(m))
			}
			next, cmd := m.Update(keyMsg("ctrl+c"))
			if cmd != nil {
				t.Fatal("ctrl+c quit instead of cancelling")
			}
			m = next.(Model)
			if !strings.Contains(view(m), "result · cancelled") {
				t.Fatalf("cancel:\n%s", view(m))
			}
		})
	}
}
