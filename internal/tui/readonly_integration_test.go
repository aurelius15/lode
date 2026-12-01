//go:build integration

package tui

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	goredis "github.com/redis/go-redis/v9"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/backend/kafka"
	"github.com/aurelius15/lode/internal/backend/redis"
	"github.com/aurelius15/lode/internal/backend/sqldb"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

// readOnlyConfig is a config with a read-only connection to every
// compose service: Postgres by env: prod, the others by readonly: true.
const readOnlyConfig = `
defaults:
  timeout: 5s
  refresh: 1h
connections:
  - name: pg-ro
    type: postgres
    url: postgres://lode@localhost:15432/lode?sslmode=disable
    password: env:LODE_TEST_PASSWORD
    env: prod
  - name: mysql-ro
    type: mysql
    url: mysql://root@localhost:13306/lode
    password: env:LODE_TEST_PASSWORD
    env: dev
    readonly: true
  - name: mariadb-ro
    type: mariadb
    url: mariadb://root@localhost:13307/lode
    password: env:LODE_TEST_PASSWORD
    readonly: true
  - name: redis-ro
    type: redis
    url: redis://localhost:16379/0
    readonly: true
  - name: valkey-ro
    type: redis
    url: redis://default@localhost:16380/0
    password: env:LODE_TEST_PASSWORD
    readonly: true
  - name: cluster-ro
    type: redis
    url: redis://localhost:17000
    mode: cluster
    readonly: true
  - name: kafka-ro
    type: kafka
    brokers: [localhost:19092]
    readonly: true
`

func readOnlyModel(t *testing.T, timeout time.Duration) (Model, *config.Config, *secret.Resolver) {
	t.Helper()
	if os.Getenv("LODE_TEST_PASSWORD") == "" {
		t.Skip("LODE_TEST_PASSWORD not set (run via make it)")
	}
	old := cmdTimeout
	cmdTimeout = timeout
	t.Cleanup(func() { cmdTimeout = old })
	cfg := config.Parse("readonly.yaml", []byte(readOnlyConfig))
	for _, p := range cfg.Problems {
		if p.Severity == config.SeverityError {
			t.Fatalf("config: %s", p)
		}
	}
	secrets := secret.NewResolver(true)
	m := newModel(t, Options{
		Config:  cfg,
		Checker: func(context.Context, *config.Connection) backend.Result { return backend.Result{} },
		OpenSQL: func(ctx context.Context, c config.Connection, timeout time.Duration) (sqldb.SQL, error) {
			return backend.OpenSQL(ctx, secrets, &c, timeout)
		},
		OpenRedis: func(ctx context.Context, c config.Connection, timeout time.Duration) (redis.Redis, error) {
			return backend.OpenRedis(ctx, secrets, &c, timeout)
		},
		OpenKafka: func(ctx context.Context, c config.Connection, timeout time.Duration) (kafka.Kafka, error) {
			return backend.OpenKafka(ctx, secrets, &c, timeout)
		},
		StateDir: t.TempDir(),
		HomeDir:  t.TempDir(),
	}, 180, 40)
	t.Cleanup(func() { _, _ = m.quit() })
	return m, cfg, secrets
}

// hintsLack asserts that the status bar offers none of the given hints.
func hintsLack(t *testing.T, m Model, hints ...string) {
	t.Helper()
	lines := strings.Split(view(m), "\n")
	bar := lines[len(lines)-1]
	for _, h := range hints {
		if strings.Contains(bar, h) {
			t.Fatalf("read-only status bar offers %q: %s", h, bar)
		}
	}
}

// SPEC §7.1, §11: on read-only SQL connections the server refuses writes
// from the Query tab, and the Activity tab neither offers nor sends
// cancel / terminate — a session another client runs keeps running; the
// backend refuses both too.
func TestIntegrationReadOnlySQL(t *testing.T) {
	m, cfg, secrets := readOnlyModel(t, 2*time.Second)
	pw := secret.New(os.Getenv("LODE_TEST_PASSWORD"))
	cases := []struct{ name, sleep, table string }{
		{"pg-ro", "SELECT pg_sleep(30) AS lode_ro_probe", "lode_ro_probe_pg"},
		{"mysql-ro", "SELECT SLEEP(30) AS lode_ro_probe", "lode_ro_probe_my"},
		{"mariadb-ro", "SELECT SLEEP(30) AS lode_ro_probe", "lode_ro_probe_ma"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := cfg.Lookup(tc.name)
			rwConn := *c
			rwConn.Env, rwConn.ReadOnly = config.EnvDev, new(false)
			rw, err := sqldb.Open(&rwConn, pw, 5*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer rw.Close()
			defer func() { _, _ = rw.Query(context.Background(), "DROP TABLE IF EXISTS "+tc.table, 1) }()
			probeCtx, stopProbe := context.WithCancel(context.Background())
			defer stopProbe()
			done := make(chan error, 1)
			go func() {
				_, err := rw.Query(probeCtx, tc.sleep, 1)
				done <- err
			}()

			m := drive(t, m, keyMsg("h"))
			m = openByFilter(t, m, tc.name)
			requireView(t, m, "READ-ONLY")

			// Query: the server refuses the write.
			m = drive(t, m, keyMsg("2"), paste("CREATE TABLE "+tc.table+" (id int)"), tea.KeyMsg{Type: tea.KeyCtrlR})
			requireView(t, m, "refused: the connection is read-only")

			// Activity: find the probe, then x / X are refused.
			m = drive(t, m, keyMsg("esc"), keyMsg("3"), keyMsg("a"), keyMsg("/"))
			m = drive(t, m, typeKeys("lode_ro_probe")...)
			m = drive(t, m, keyMsg("enter"))
			for range 20 {
				if strings.Contains(view(m), "▸") {
					break
				}
				time.Sleep(200 * time.Millisecond)
				m = drive(t, m, keyMsg("r"))
			}
			requireView(t, m, "▸", "lode_ro_probe")
			hintsLack(t, m, "x cancel", "X terminate")
			m = drive(t, m, keyMsg("x"))
			requireView(t, m, "read-only connection: cancelling queries is disabled")
			m = drive(t, m, keyMsg("X"))
			requireView(t, m, "read-only connection: terminating sessions is disabled")
			select {
			case err := <-done:
				t.Fatalf("the probe session ended: %v", err)
			case <-time.After(300 * time.Millisecond):
			}

			// The backend refuses on its own.
			ro, err := backend.OpenSQL(context.Background(), secrets, c, 5*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer ro.Close()
			for _, terminate := range []bool{false, true} {
				if err := ro.Cancel(context.Background(), "1", terminate); !errors.Is(err, sqldb.ErrReadOnly) {
					t.Fatalf("Cancel(terminate=%v) on a read-only backend: %v", terminate, err)
				}
			}
			// The write never happened.
			res, err := rw.Query(context.Background(), "SELECT 1 FROM information_schema.tables WHERE table_name = '"+tc.table+"'", 1)
			if err != nil || len(res.Rows) != 0 {
				t.Fatalf("the refused CREATE TABLE created the table: %v %v", res, err)
			}
		})
	}
}

// SPEC §7.1, §11: on read-only Redis connections the Keys tab neither
// offers nor sends TTL changes or deletes, the Console refuses SET, DEL
// and FLUSHDB before sending them, and Activity refuses to kill clients
// while it (and Info) still read the server.
func TestIntegrationReadOnlyRedis(t *testing.T) {
	m, _, secrets := readOnlyModel(t, 2*time.Second)
	pw := os.Getenv("LODE_TEST_PASSWORD")
	clients := map[string]goredis.UniversalClient{
		"redis-ro":   goredis.NewClient(&goredis.Options{Addr: "localhost:16379"}),
		"valkey-ro":  goredis.NewClient(&goredis.Options{Addr: "localhost:16380", Username: "default", Password: pw}),
		"cluster-ro": goredis.NewClusterClient(&goredis.ClusterOptions{Addrs: []string{"localhost:17000"}}),
	}
	for name, rw := range clients {
		t.Run(name, func(t *testing.T) {
			defer rw.Close()
			ctx := context.Background()
			key := "lode:ro:probe:" + name
			if err := rw.Set(ctx, key, "kept", time.Hour).Err(); err != nil {
				t.Fatal(err)
			}
			defer rw.Del(ctx, key)

			m := drive(t, m, keyMsg("h"))
			m = openByFilter(t, m, name)
			m = drive(t, m, keyMsg("/"))
			m = drive(t, m, typeKeys(key)...)
			m = drive(t, m, keyMsg("enter"))
			requireView(t, m, "▸ "+key)
			hintsLack(t, m, "T TTL", "x delete")
			m = drive(t, m, keyMsg("x"))
			requireView(t, m, "read-only connection: deleting keys is disabled")
			m = drive(t, m, keyMsg("T"))
			requireView(t, m, "read-only connection: setting TTLs is disabled")

			m = drive(t, m, keyMsg("2"))
			for _, cmd := range []string{"SET " + key + " changed", "DEL " + key, "FLUSHDB"} {
				m = drive(t, m, paste(cmd), keyMsg("enter"))
				requireView(t, m, "(refused)")
			}

			m = drive(t, m, keyMsg("esc"), keyMsg("3"))
			requireView(t, m, "clients · ")
			hintsLack(t, m, "x kill")
			m = drive(t, m, keyMsg("x"))
			requireView(t, m, "read-only connection: killing clients is disabled")
			m = drive(t, m, keyMsg("4"))
			requireView(t, m, "SERVER", "MEMORY")

			if v, err := rw.Get(ctx, key).Result(); err != nil || v != "kept" {
				t.Fatalf("probe key changed: %q %v", v, err)
			}
			if ttl := rw.TTL(ctx, key).Val(); ttl <= 0 {
				t.Fatalf("probe TTL changed: %v", ttl)
			}
			c, _ := m.home.Config().Lookup(name)
			ro, err := backend.OpenRedis(ctx, secrets, c, 5*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer ro.Close()
			if err := ro.Delete(ctx, key); !errors.Is(err, redis.ErrReadOnly) {
				t.Fatalf("Delete on a read-only backend: %v", err)
			}
			if err := ro.KillClient(ctx, "", 1); !errors.Is(err, redis.ErrReadOnly) {
				t.Fatalf("KillClient on a read-only backend: %v", err)
			}
		})
	}
}

// SPEC §7.1, §11: on a read-only Kafka connection producing and offset
// resets are neither offered nor sent; the backend refuses to produce.
func TestIntegrationReadOnlyKafka(t *testing.T) {
	m, _, secrets := readOnlyModel(t, 2*time.Second)
	m = openByFilter(t, m, "kafka-ro")
	requireView(t, m, "lode.orders")
	hintsLack(t, m, "p produce")
	m = drive(t, m, keyMsg("p"))
	requireView(t, m, "read-only connection: producing is disabled")

	m = drive(t, m, keyMsg("3"))
	requireView(t, m, "lode-seed-lagging")
	hintsLack(t, m, "o reset")
	m = drive(t, m, keyMsg("o"))
	requireView(t, m, "read-only connection: offset reset is disabled")

	m = drive(t, m, keyMsg("4"))
	requireView(t, m, "brokers · 1")

	c, _ := m.home.Config().Lookup("kafka-ro")
	ro, err := backend.OpenKafka(context.Background(), secrets, c, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	_, err = ro.Produce(context.Background(), kafka.ProduceRecord{Topic: "lode.orders", Partition: kafka.AllPartitions, Value: []byte("x")})
	if !errors.Is(err, kafka.ErrReadOnly) {
		t.Fatalf("Produce on a read-only backend: %v", err)
	}
	if err := ro.ApplyReset(context.Background(), "lode-seed-lagging", nil); !errors.Is(err, kafka.ErrReadOnly) {
		t.Fatalf("ApplyReset on a read-only backend: %v", err)
	}
}
