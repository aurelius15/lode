//go:build integration

package mcpserver

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/backend/kafka"
	"github.com/aurelius15/lode/internal/backend/redis"
	"github.com/aurelius15/lode/internal/backend/sqldb"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

// realHarness serves example.config.yaml's connections (make it) through
// the real backends, as `lode mcp` does.
func realHarness(t *testing.T, names ...string) (*harness, *config.Config, *secret.Resolver) {
	t.Helper()
	if os.Getenv("LODE_TEST_PASSWORD") == "" {
		t.Skip("LODE_TEST_PASSWORD not set (run via make it)")
	}
	cfg := config.Load("../../example.config.yaml")
	secrets := secret.NewResolver(true)
	srv, err := New(Options{
		Config: cfg,
		Names:  names,
		Check:  backend.NewChecker(secrets, 5*time.Second).Check,
		OpenSQL: func(ctx context.Context, c config.Connection, timeout time.Duration) (sqldb.SQL, error) {
			return backend.OpenSQL(ctx, secrets, &c, timeout)
		},
		OpenRedis: func(ctx context.Context, c config.Connection, timeout time.Duration) (redis.Redis, error) {
			return backend.OpenRedis(ctx, secrets, &c, timeout)
		},
		OpenKafka: func(ctx context.Context, c config.Connection, timeout time.Duration) (kafka.Kafka, error) {
			return backend.OpenKafka(ctx, secrets, &c, timeout)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return &harness{srv: srv, cs: connect(t, srv)}, cfg, secrets
}

// TestIntegrationMCPSQLReadOnly: on real servers, connections configured
// writable are read-only over MCP: the session says so, and a write the
// statement check cannot see (a user-defined function) is refused by the
// server.
func TestIntegrationMCPSQLReadOnly(t *testing.T) {
	h, cfg, secrets := realHarness(t, "pg-local", "mysql-local", "mariadb-local")
	for name, probe := range map[string]string{
		"pg-local":      "show default_transaction_read_only",
		"mysql-local":   "select @@transaction_read_only",
		"mariadb-local": "select @@tx_read_only",
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := cfg.Lookup(name)
			if c.IsReadOnly() {
				t.Fatalf("%s is read-only in the config; the test needs a writable one", name)
			}
			var out queryOut
			h.mustCall(t, "sql_query", map[string]any{"connection": name, "statement": probe}, &out)
			if len(out.Rows) != 1 || !slices.Contains([]any{"on", float64(1)}, out.Rows[0][0]) {
				t.Errorf("%s = %#v, want on / 1", probe, out.Rows)
			}
			var tables listTablesOut
			h.mustCall(t, "sql_list_tables", map[string]any{"connection": name}, &tables)
			if !slices.ContainsFunc(tables.Tables, func(tb tableOut) bool { return tb.Name == "users" }) {
				t.Errorf("tables = %+v, want the seeded users", tables.Tables)
			}
			var d describeTableOut
			h.mustCall(t, "sql_describe_table", map[string]any{"connection": name, "table": "users"}, &d)
			if len(d.Columns) == 0 || d.DDL == "" {
				t.Errorf("describe users = %+v", d)
			}
		})
	}

	// A function that writes: the statement check cannot see it, the
	// read-only session refuses it.
	c, _ := cfg.Lookup("pg-local")
	ctx := context.Background()
	rw, err := backend.OpenSQL(ctx, secrets, c, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rw.Close() }()
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS lode_it_mcp (n int)`,
		`CREATE OR REPLACE FUNCTION lode_it_mcp_write() RETURNS int LANGUAGE sql AS $$ INSERT INTO lode_it_mcp VALUES (1) RETURNING n $$`,
	} {
		if _, err := rw.Query(ctx, stmt, 0); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	t.Cleanup(func() {
		_, _ = rw.Query(context.Background(), `DROP FUNCTION IF EXISTS lode_it_mcp_write()`, 0)
		_, _ = rw.Query(context.Background(), `DROP TABLE IF EXISTS lode_it_mcp`, 0)
	})
	h.mustFail(t, "sql_query", map[string]any{"connection": "pg-local", "statement": "select lode_it_mcp_write()"}, "read-only transaction")
	// sql_explain with analyze runs the query, and the session refuses the
	// write the same way; a plain EXPLAIN plans it without running it.
	h.mustFail(t, "sql_explain", map[string]any{"connection": "pg-local", "statement": "select lode_it_mcp_write()", "analyze": true}, "read-only transaction")
	h.mustCall(t, "sql_explain", map[string]any{"connection": "pg-local", "statement": "select lode_it_mcp_write()"}, nil)
	res, err := rw.Query(ctx, `SELECT count(*) FROM lode_it_mcp`, 0)
	if err != nil {
		t.Fatal(err)
	}
	if n := res.Rows[0][0]; n != int64(0) {
		t.Errorf("lode_it_mcp has %v rows after a refused write, want 0", n)
	}
}

// TestIntegrationMCPSQLExplain: on real servers sql_explain returns each
// engine's plan in its format, and with analyze the actual rows and times.
func TestIntegrationMCPSQLExplain(t *testing.T) {
	h, _, _ := realHarness(t, "pg-local", "mysql-local", "mariadb-local")
	const query = "select id from users where name like '%a%'"
	for name, want := range map[string]struct{ format, actual string }{
		"pg-local":      {"text", "actual time="},
		"mysql-local":   {"tree", "actual time="},
		"mariadb-local": {"json", `"r_rows"`},
	} {
		t.Run(name, func(t *testing.T) {
			for _, analyze := range []bool{false, true} {
				var out explainOut
				h.mustCall(t, "sql_explain", map[string]any{"connection": name, "statement": query, "analyze": analyze}, &out)
				plan := strings.Join(out.Plan, "\n")
				if out.Format != want.format || out.Truncated || !strings.Contains(plan, "users") ||
					strings.Contains(plan, want.actual) != analyze {
					t.Errorf("analyze %v: format %q, truncated %v, plan:\n%s", analyze, out.Format, out.Truncated, plan)
				}
				// The other queries it takes: WITH, VALUES and (not on
				// MariaDB) TABLE.
				others := []string{"with u as (" + query + ") select count(*) from u", "values (1), (2)", "table users"}
				switch name {
				case "mysql-local":
					others[1] = "values row(1), row(2)"
				case "mariadb-local":
					others = others[:2]
				}
				for _, q := range others {
					var o explainOut
					h.mustCall(t, "sql_explain", map[string]any{"connection": name, "statement": q, "analyze": analyze}, &o)
					if len(o.Plan) == 0 {
						t.Errorf("%q, analyze %v: empty plan", q, analyze)
					}
				}
			}
		})
	}
}

// TestIntegrationMCPRedisReadOnly: writes and administration are refused
// before reaching real servers (Redis, Valkey, cluster), whose COMMAND
// flags the policy reads; lode's own fixed reads stay available.
func TestIntegrationMCPRedisReadOnly(t *testing.T) {
	h, _, _ := realHarness(t, "redis-local", "valkey-local", "redis-cluster")
	for _, name := range []string{"redis-local", "valkey-local", "redis-cluster"} {
		t.Run(name, func(t *testing.T) {
			conn := map[string]any{"connection": name}
			with := func(kv ...any) map[string]any {
				m := map[string]any{"connection": name}
				for i := 0; i+1 < len(kv); i += 2 {
					m[kv[i].(string)] = kv[i+1]
				}
				return m
			}
			for _, args := range [][]string{
				{"SET", "lode-it-mcp", "x"},
				{"DEL", "lode-it-mcp"},
				{"FLUSHDB"},
				{"CONFIG", "SET", "maxmemory", "1"},
				{"CLIENT", "LIST"},
			} {
				h.mustFail(t, "redis_command", with("args", args), "read-only")
			}
			h.mustFail(t, "redis_command", with("args", []string{"INFO"}), "redis_info")
			var c commandOut
			h.mustCall(t, "redis_command", with("args", []string{"EXISTS", "lode-it-mcp"}), &c)
			if c.Reply != float64(0) {
				t.Errorf("EXISTS lode-it-mcp = %#v after refused writes", c.Reply)
			}
			var scan scanOut
			h.mustCall(t, "redis_scan", with("limit", 5), &scan)
			if len(scan.Keys) == 0 {
				t.Error("scan found no seeded keys")
			}
			var info infoOut
			h.mustCall(t, "redis_info", conn, &info)
			if info.Version == "" || info.Role == "" {
				t.Errorf("info = %+v", info)
			}
			h.mustCall(t, "redis_slowlog", conn, nil)
		})
	}
}

// TestIntegrationMCPKafka reads the seeded topics without creating a
// consumer group.
func TestIntegrationMCPKafka(t *testing.T) {
	h, _, _ := realHarness(t, "kafka-local")
	conn := map[string]any{"connection": "kafka-local"}
	groupIDs := func() []string {
		var gs groupsOut
		h.mustCall(t, "kafka_list_groups", conn, &gs)
		var ids []string
		for _, g := range gs.Groups {
			if !strings.HasPrefix(g.ID, "lode-it") { // other packages' tests
				ids = append(ids, g.ID)
			}
		}
		slices.Sort(ids)
		return ids
	}
	before := groupIDs()

	var topics topicsOut
	h.mustCall(t, "kafka_list_topics", map[string]any{"connection": "kafka-local", "filter": "lode.orders"}, &topics)
	if len(topics.Topics) != 1 {
		t.Fatalf("topics = %+v", topics)
	}
	var msgs readOut
	h.mustCall(t, "kafka_read_messages", map[string]any{"connection": "kafka-local", "topic": "lode.orders", "start": "oldest", "limit": 7}, &msgs)
	if len(msgs.Messages) != 7 || !msgs.Truncated {
		t.Errorf("read %d messages, truncated %v; want 7, true", len(msgs.Messages), msgs.Truncated)
	}
	// A filter on a header: the seed gives one message this trace-id
	// (tools/kafkaseed), so the whole topic is read to find it.
	seven := uint64(7)
	msgs = readOut{}
	h.mustCall(t, "kafka_read_messages", map[string]any{"connection": "kafka-local", "topic": "lode.orders", "start": "oldest",
		"filter": fmt.Sprintf("trace-id=%016x", seven*0x9e3779b97f4a7c15)}, &msgs)
	if len(msgs.Messages) != 1 || msgs.Messages[0].Key == nil || *msgs.Messages[0].Key != "order-88007" || msgs.Truncated || msgs.Scanned < 600 {
		t.Errorf("header filter = %+v", msgs)
	}
	// Every message matches: the limit is shared between the six
	// partitions, one from each, not the first six to arrive.
	msgs = readOut{}
	h.mustCall(t, "kafka_read_messages", map[string]any{"connection": "kafka-local", "topic": "lode.orders", "start": "oldest",
		"limit": 6, "filter": "source=lode-seed"}, &msgs)
	parts := map[int32]bool{}
	for _, m := range msgs.Messages {
		parts[m.Partition] = true
	}
	if len(msgs.Messages) != 6 || len(parts) != 6 || !msgs.Truncated {
		t.Errorf("shared filter = %d messages from %d partitions, truncated %v", len(msgs.Messages), len(parts), msgs.Truncated)
	}
	// jq selects and reshapes one message among all of them, reading its
	// value and headers.
	msgs = readOut{}
	h.mustCall(t, "kafka_read_messages", map[string]any{"connection": "kafka-local", "topic": "lode.orders", "start": "oldest",
		"jq": `select(.value.order == 88123) | {key, amount: .value.amount, trace: (.headers | from_entries)["trace-id"]}`}, &msgs)
	if len(msgs.Messages) != 1 || len(msgs.Messages[0].Output) != 1 || msgs.Scanned < 600 || msgs.JQErrors != 0 {
		t.Fatalf("jq = %+v", msgs)
	}
	got, _ := msgs.Messages[0].Output[0].(map[string]any)
	n := uint64(123)
	if got["key"] != "order-88123" || got["amount"] != 133.23 || got["trace"] != fmt.Sprintf("%016x", n*0x9e3779b97f4a7c15) {
		t.Errorf("jq output = %v", got)
	}
	// count_by over the seeded messages: four types, 150 each; 37 SKUs,
	// the first eight once more than the others.
	msgs = readOut{}
	h.mustCall(t, "kafka_read_messages", map[string]any{"connection": "kafka-local", "topic": "lode.orders", "start": "oldest",
		"filter": "source=lode-seed", "count_by": ".value.type"}, &msgs)
	if msgs.Counts == nil || len(*msgs.Counts) != 4 || msgs.Matched != 600 || msgs.Truncated {
		t.Fatalf("count_by type = %+v", msgs)
	}
	for _, c := range *msgs.Counts {
		if c.Count != 150 {
			t.Errorf("count_by type: %v × %d, want 150", c.Value, c.Count)
		}
	}
	msgs = readOut{}
	h.mustCall(t, "kafka_read_messages", map[string]any{"connection": "kafka-local", "topic": "lode.orders", "start": "oldest",
		"filter": "source=lode-seed", "count_by": ".value.items[].sku", "limit": 5}, &msgs)
	if msgs.Counts == nil || len(*msgs.Counts) != 5 || (*msgs.Counts)[0] != (countOut{Value: "sku-0", Count: 17}) || msgs.Values != 37 || !msgs.Truncated {
		t.Errorf("count_by sku = %+v", msgs)
	}
	h.mustCall(t, "kafka_describe_topic", map[string]any{"connection": "kafka-local", "topic": "lode.orders"}, nil)
	h.mustCall(t, "kafka_brokers", conn, nil)

	if after := groupIDs(); !slices.Equal(before, after) {
		t.Errorf("groups changed by reading: %v → %v", before, after)
	}
}
