package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/alicebob/miniredis/v2"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/backend/kafka"
	"github.com/aurelius15/lode/internal/backend/kafka/kafkatest"
	"github.com/aurelius15/lode/internal/backend/redis"
	"github.com/aurelius15/lode/internal/backend/sqldb"
	"github.com/aurelius15/lode/internal/backend/sqldb/sqldbtest"
	"github.com/aurelius15/lode/internal/config"
)

// testConfig has a connection of every kind, a writable one and an
// invalid one, all with mcp: true; a writable prod one with mcp: true;
// and three that are not served: a prod one and a dev one without the
// key, and one with mcp: false. Passwords come from env: sources only.
const testConfig = `defaults:
  query_row_limit: 50
connections:
  - name: pg-local
    type: postgres
    url: postgres://app@localhost:5432/app
    password: env:LODE_TEST_PASSWORD
    env: local
    readonly: false
    mcp: true
  - name: pg-prod
    type: postgres
    url: postgres://app@localhost:5432/app
    env: prod
  - name: pg-prod-shared
    type: postgres
    url: postgres://app@localhost:5432/app
    env: prod
    readonly: false
    mcp: true
  - name: pg-unmarked
    type: postgres
    url: postgres://app@localhost:5432/app
    env: dev
  - name: pg-hidden
    type: postgres
    url: postgres://app@localhost:5432/app
    env: dev
    mcp: false
  - name: my-dev
    type: mysql
    url: mysql://app@localhost:3306/app
    env: dev
    mcp: true
  - name: cache
    type: redis
    url: redis://localhost:6379/0
    env: local
    readonly: false
    mcp: true
  - name: cache-cluster
    type: redis
    url: redis://localhost:7000/2
    mode: cluster
    env: local
    mcp: true
  - name: events
    type: kafka
    brokers: [localhost:9092]
    env: local
    readonly: false
    mcp: true
  - name: broken
    type: postgres
    env: dev
    mcp: true
`

// harness is a server over testConfig with fake backends, and a client
// connected to it in memory.
type harness struct {
	srv   *Server
	cs    *mcp.ClientSession
	sql   *sqldbtest.Fake
	kafka *kafkatest.Fake
	redis *miniredis.Miniredis
	log   *bytes.Buffer

	mu        sync.Mutex
	opened    []config.Connection // what the open functions received
	sqlOpens  atomic.Int32
	sqlCloses atomic.Int32
	changed   []string // SecretsChanged the next check reports
	checkDone atomic.Int32
}

func newHarness(t *testing.T, names ...string) *harness {
	t.Helper()
	cfg := config.Parse("c.yaml", []byte(testConfig))
	h := &harness{
		sql:   sqldbtest.New(sqldb.Postgres),
		kafka: kafkatest.New(),
		redis: miniredis.RunT(t),
		log:   &bytes.Buffer{},
	}
	record := func(c config.Connection) {
		h.mu.Lock()
		h.opened = append(h.opened, c)
		h.mu.Unlock()
	}
	srv, err := New(Options{
		Config: cfg,
		Names:  names,
		Check: func(_ context.Context, c *config.Connection) backend.Result {
			h.checkDone.Add(1)
			h.mu.Lock()
			changed := h.changed
			h.changed = nil
			h.mu.Unlock()
			if c.Name == "my-dev" {
				return backend.Result{Err: errors.New("dial tcp: connection refused")}
			}
			return backend.Result{OK: true, Version: "17.2", Latency: 1500 * time.Microsecond, SecretsChanged: changed}
		},
		OpenSQL: func(_ context.Context, c config.Connection, _ time.Duration) (sqldb.SQL, error) {
			record(c)
			h.sqlOpens.Add(1)
			return sharedSQL{h.sql, &h.sqlCloses}, nil
		},
		OpenKafka: func(_ context.Context, c config.Connection, _ time.Duration) (kafka.Kafka, error) {
			record(c)
			return h.kafka, nil
		},
		OpenRedis: func(_ context.Context, c config.Connection, timeout time.Duration) (redis.Redis, error) {
			record(c)
			// miniredis is standalone: a cluster connection gets DB 0,
			// as a cluster does.
			db := c.RedisDB()
			if c.IsCluster() {
				c.Mode, db = "", 0
			}
			c.URL = "redis://" + h.redis.Addr() + "/" + strconv.Itoa(db)
			return redis.Open(&c, redis.Options{Timeout: timeout, ReadOnly: c.IsReadOnly()})
		},
		Log: slog.New(slog.NewTextHandler(h.log, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Now: func() time.Time { return kafkatest.Base },
	})
	if err != nil {
		t.Fatal(err)
	}
	h.srv, h.cs = srv, connect(t, srv)
	return h
}

// connect connects a client to srv in memory; the cleanup closes both.
func connect(t *testing.T, srv *Server) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	ss, err := srv.MCP().Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cs.Close()
		_ = ss.Wait()
		srv.Close()
	})
	return cs
}

// call runs a tool and decodes its structured output into out (when the
// call succeeds). It returns the error text of a failed call, "" otherwise.
func (h *harness) call(t *testing.T, name string, args map[string]any, out any) string {
	t.Helper()
	res, err := h.cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if res.IsError {
		var b strings.Builder
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				b.WriteString(tc.Text)
			}
		}
		if b.Len() == 0 {
			t.Fatalf("%s: error result without text", name)
		}
		return b.String()
	}
	if out != nil {
		data, err := json.Marshal(res.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatalf("%s: decode %s: %v", name, data, err)
		}
	}
	return ""
}

// mustCall is call for a call that must succeed.
func (h *harness) mustCall(t *testing.T, name string, args map[string]any, out any) {
	t.Helper()
	if msg := h.call(t, name, args, out); msg != "" {
		t.Fatalf("%s(%v): %s", name, args, msg)
	}
}

// mustFail is call for a call that must fail with an error containing want.
func (h *harness) mustFail(t *testing.T, name string, args map[string]any, want string) {
	t.Helper()
	msg := h.call(t, name, args, nil)
	if msg == "" {
		t.Fatalf("%s(%v) succeeded, want an error containing %q", name, args, want)
	}
	if !strings.Contains(msg, want) {
		t.Fatalf("%s(%v) error = %q, want it to contain %q", name, args, msg, want)
	}
}

func TestSelect(t *testing.T) {
	cfg := config.Parse("c.yaml", []byte(testConfig))
	names := func(cs []*config.Connection) []string {
		var out []string
		for _, c := range cs {
			out = append(out, c.Name)
		}
		return out
	}
	conns, err := Select(cfg, nil)
	if got, want := names(conns), []string{"pg-local", "pg-prod-shared", "my-dev", "cache", "cache-cluster", "events", "broken"}; !slices.Equal(got, want) || err != nil {
		t.Errorf("Select(all) = %v, %v; want %v (mcp: true only)", got, err, want)
	}
	conns, err = Select(cfg, []string{"events", "pg-prod-shared", "events"})
	if got, want := names(conns), []string{"events", "pg-prod-shared"}; !slices.Equal(got, want) || err != nil {
		t.Errorf("Select(named) = %v, %v; want %v", got, err, want)
	}
	for _, tc := range []struct {
		names []string
		want  string
	}{
		{[]string{"events", "nope"}, `unknown connection "nope"`},
		// Naming a connection does not serve it without mcp: true.
		{[]string{"events", "pg-prod"}, `connection "pg-prod" is not served to coding agents: add mcp: true to it in the config`},
		{[]string{"pg-unmarked"}, `connection "pg-unmarked" is not served`},
		{[]string{"pg-hidden"}, `connection "pg-hidden" is not served`},
	} {
		if conns, err := Select(cfg, tc.names); err == nil || !strings.Contains(err.Error(), tc.want) || conns != nil {
			t.Errorf("Select(%v) = %v, %v; want an error with %q", tc.names, names(conns), err, tc.want)
		}
		if _, err := New(Options{Config: cfg, Names: tc.names}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("New(%v): %v; want an error with %q", tc.names, err, tc.want)
		}
	}

	// An invalid duplicate keeps its name (only valid duplicates are
	// renamed): it must not stand in for the entry without mcp: true.
	dup := config.Parse("c.yaml", []byte(`connections:
  - name: db
    type: redis
    url: redis://localhost:6379
  - name: db
    type: redis
    mcp: true
`))
	if conns, err := Select(dup, nil); len(conns) != 0 || err != nil {
		t.Errorf("Select(duplicates) = %v, %v; want none", names(conns), err)
	}
}

func TestToolsAreReadOnly(t *testing.T) {
	h := newHarness(t)
	res, err := h.cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, tool := range res.Tools {
		got = append(got, tool.Name)
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("%s is not annotated read-only", tool.Name)
		}
		if tool.Description == "" {
			t.Errorf("%s has no description", tool.Name)
		}
	}
	want := []string{
		"check_connection", "kafka_brokers", "kafka_describe_group", "kafka_describe_topic",
		"kafka_list_groups", "kafka_list_topics", "kafka_read_messages", "list_connections",
		"redis_command", "redis_get", "redis_info", "redis_scan", "redis_slowlog",
		"sql_describe_table", "sql_explain", "sql_list_schemas", "sql_list_tables", "sql_query",
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("tools = %v\nwant    %v", got, want)
	}
}

func TestListConnections(t *testing.T) {
	h := newHarness(t)
	var out listConnectionsOut
	h.mustCall(t, "list_connections", nil, &out)
	var names []string
	for _, c := range out.Connections {
		names = append(names, c.Name)
		if c.Name == "broken" && (c.Valid || len(c.Problems) == 0) {
			t.Errorf("broken = %+v, want invalid with problems", c)
		}
	}
	if !slices.Equal(names, []string{"pg-local", "pg-prod-shared", "my-dev", "cache", "cache-cluster", "events", "broken"}) {
		t.Errorf("connections = %v", names)
	}
	if out.Note != "" {
		t.Errorf("note = %q with connections served", out.Note)
	}
	// A connection without mcp: true is invisible: refused as unknown.
	for _, name := range []string{"pg-prod", "pg-unmarked", "pg-hidden"} {
		h.mustFail(t, "sql_list_schemas", map[string]any{"connection": name}, "unknown connection")
		h.mustFail(t, "check_connection", map[string]any{"connection": name}, "unknown connection")
	}
	// A prod connection with mcp: true is served, read-only.
	h.mustCall(t, "sql_list_schemas", map[string]any{"connection": "pg-prod-shared"}, nil)
	h.mustFail(t, "sql_list_schemas", map[string]any{"connection": "broken"}, "config errors")
	h.mustFail(t, "sql_list_schemas", map[string]any{"connection": "cache"}, "redis connection; use the redis_ tools")
	h.mustFail(t, "sql_list_schemas", map[string]any{}, "connection")
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, c := range h.opened {
		if c.Name == "pg-prod-shared" && !c.IsReadOnly() {
			t.Error("pg-prod-shared was opened writable")
		}
	}
}

// TestListConnectionsNone: with no connection marked mcp: true, the list
// is empty and tells the agent how the user serves one.
func TestListConnectionsNone(t *testing.T) {
	cfg := config.Parse("c.yaml", []byte("connections:\n  - name: db\n    type: redis\n    url: redis://localhost:6379\n"))
	srv, err := New(Options{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{srv: srv, cs: connect(t, srv)}
	var out listConnectionsOut
	h.mustCall(t, "list_connections", nil, &out)
	if len(out.Connections) != 0 || !strings.Contains(out.Note, "mcp: true") {
		t.Errorf("list = %+v, want none and a note naming mcp: true", out)
	}
}

// TestOpensReadOnly: every backend is opened read-only, also for
// connections with readonly: false (SPEC §7.4).
func TestOpensReadOnly(t *testing.T) {
	h := newHarness(t)
	h.mustCall(t, "sql_list_schemas", map[string]any{"connection": "pg-local"}, nil)
	h.mustCall(t, "redis_scan", map[string]any{"connection": "cache"}, nil)
	h.mustCall(t, "kafka_list_topics", map[string]any{"connection": "events"}, nil)
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.opened) != 3 {
		t.Fatalf("opened %d backends, want 3", len(h.opened))
	}
	for _, c := range h.opened {
		if !c.IsReadOnly() {
			t.Errorf("%s was opened writable", c.Name)
		}
	}
}

func TestCheckConnection(t *testing.T) {
	h := newHarness(t)
	var out checkOut
	h.mustCall(t, "check_connection", map[string]any{"connection": "pg-local"}, &out)
	if !out.OK || out.Version != "17.2" || out.LatencyMs == nil || *out.LatencyMs != 1.5 {
		t.Errorf("check = %+v", out)
	}
	out = checkOut{}
	h.mustCall(t, "check_connection", map[string]any{"connection": "my-dev"}, &out)
	if out.OK || !strings.Contains(out.Error, "connection refused") {
		t.Errorf("failed check = %+v", out)
	}
	h.mustFail(t, "check_connection", map[string]any{"connection": "pg-prod"}, "unknown connection")

	// A check that read a changed secret drops the backends opened with
	// the old one.
	h.mustCall(t, "sql_list_schemas", map[string]any{"connection": "pg-local"}, nil)
	h.mustCall(t, "sql_list_schemas", map[string]any{"connection": "pg-local"}, nil)
	if n := h.sqlOpens.Load(); n != 1 {
		t.Fatalf("opened %d times, want 1 (cached)", n)
	}
	h.mu.Lock()
	h.changed = []string{"env:LODE_TEST_PASSWORD"}
	h.mu.Unlock()
	h.mustCall(t, "check_connection", map[string]any{"connection": "pg-local"}, nil)
	h.mustCall(t, "sql_list_schemas", map[string]any{"connection": "pg-local"}, nil)
	if n, c := h.sqlOpens.Load(), h.sqlCloses.Load(); n != 2 || c != 1 {
		t.Errorf("after a changed secret: opened %d times, closed %d; want 2 and 1", n, c)
	}
}

func TestOpenOnce(t *testing.T) {
	h := newHarness(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			h.mustCall(t, "sql_list_schemas", map[string]any{"connection": "pg-local"}, nil)
		})
	}
	wg.Wait()
	if n := h.sqlOpens.Load(); n != 1 {
		t.Errorf("opened %d times, want 1", n)
	}
}

func TestSQLBrowse(t *testing.T) {
	h := newHarness(t)
	var schemas listSchemasOut
	h.mustCall(t, "sql_list_schemas", map[string]any{"connection": "pg-local"}, &schemas)
	if schemas.Engine != "postgres" || schemas.Default != "public" || !slices.Equal(schemas.Schemas, []string{"analytics", "public"}) {
		t.Errorf("schemas = %+v", schemas)
	}

	var tables listTablesOut
	h.mustCall(t, "sql_list_tables", map[string]any{"connection": "pg-local", "filter": "ORDER"}, &tables)
	var names []string
	for _, tb := range tables.Tables {
		names = append(names, tb.Name)
	}
	if tables.Schema != "public" || !slices.Equal(names, []string{"orders", "order_items", "v_order_totals"}) {
		t.Errorf("tables = %s %v", tables.Schema, names)
	}
	for _, tb := range tables.Tables {
		if tb.Name == "v_order_totals" && (tb.RowsEstimate != nil || tb.SizeBytes != nil) {
			t.Errorf("view has a row estimate or size: %+v", tb)
		}
		if tb.Name == "orders" && (tb.RowsEstimate == nil || *tb.RowsEstimate != 1_200_000) {
			t.Errorf("orders = %+v", tb)
		}
	}

	var d describeTableOut
	h.mustCall(t, "sql_describe_table", map[string]any{"connection": "pg-local", "table": "orders"}, &d)
	if d.Name != "orders" || len(d.Columns) == 0 || d.DDL == "" || d.DDLError != "" {
		t.Errorf("describe = %+v", d)
	}
	if d.Columns[0].Name != "id" || !slices.Contains(d.Columns[0].Key, sqldb.KeyPrimary) {
		t.Errorf("first column = %+v", d.Columns[0])
	}
	h.mustFail(t, "sql_describe_table", map[string]any{"connection": "pg-local"}, "table")
}

func TestSQLQuery(t *testing.T) {
	h := newHarness(t)
	var out queryOut
	h.mustCall(t, "sql_query", map[string]any{"connection": "pg-local", "statement": "select * from orders", "limit": 2}, &out)
	if len(out.Columns) == 0 || out.Columns[0].Name != "id" || len(out.Rows) != 2 || !out.Truncated {
		t.Errorf("query = %+v", out)
	}
	if id, ok := out.Rows[0][0].(float64); !ok || id != 1 {
		t.Errorf("first id = %#v, want the number 1", out.Rows[0][0])
	}

	// The limit defaults to 100 and is at most query_row_limit (50).
	var limits []int
	h.sql.SetQuery(func(_ string, limit int) (*sqldb.QueryResult, error) {
		limits = append(limits, limit)
		return &sqldb.QueryResult{RowsAffected: -1}, nil
	})
	h.mustCall(t, "sql_query", map[string]any{"connection": "pg-local", "statement": "select 1"}, nil)
	h.mustCall(t, "sql_query", map[string]any{"connection": "pg-local", "statement": "select 1", "limit": 10}, nil)
	h.mustCall(t, "sql_query", map[string]any{"connection": "pg-local", "statement": "select 1", "limit": 10_000}, nil)
	if !slices.Equal(limits, []int{50, 10, 50}) {
		t.Errorf("limits = %v, want [50 10 50]", limits)
	}
}

// TestSQLQueryRefusesWrites: statements that may write never reach the
// backend, also on a connection configured readonly: false.
func TestSQLQueryRefusesWrites(t *testing.T) {
	h := newHarness(t)
	for _, stmt := range []string{
		"delete from orders",
		"UPDATE orders SET status = 'x'",
		"insert into users values (1)",
		"drop table orders",
		"with d as (delete from orders returning *) select * from d",
		"select nextval('orders_id_seq')",
		"select pg_advisory_lock(1)",
		"set default_transaction_read_only = off",
	} {
		h.mustFail(t, "sql_query", map[string]any{"connection": "pg-local", "statement": stmt}, "read-only")
	}
	h.mustFail(t, "sql_query", map[string]any{"connection": "pg-local", "statement": "  ;  "}, "empty")
	if q := h.sql.Queries(); len(q) != 0 {
		t.Errorf("statements reached the backend: %q", q)
	}
}

func TestSQLQueryTimeout(t *testing.T) {
	h := newHarness(t)
	h.srv.queryTimeout = 50 * time.Millisecond
	h.sql.SetDelay(5 * time.Second)
	h.mustFail(t, "sql_query", map[string]any{"connection": "pg-local", "statement": "select 1"}, "longer than 50ms")
	h.mustFail(t, "sql_explain", map[string]any{"connection": "pg-local", "statement": "select 1", "analyze": true}, "longer than 50ms")
}

func TestSQLExplain(t *testing.T) {
	h := newHarness(t)
	var stmts []string
	var limits []int
	var rows [][]any
	h.sql.SetQuery(func(stmt string, limit int) (*sqldb.QueryResult, error) {
		stmts, limits = append(stmts, stmt), append(limits, limit)
		return &sqldb.QueryResult{ResultSet: sqldb.ResultSet{
			Fields: []sqldb.Field{{Name: "QUERY PLAN", Type: "TEXT"}}, Rows: rows, Elapsed: 2 * time.Millisecond,
		}, RowsAffected: -1}, nil
	})

	// Postgres prints a row per line.
	rows = [][]any{
		{"Seq Scan on orders  (cost=0.00..1.05 rows=5 width=8)"},
		{"  Filter: (status = 'paid'::text)"},
	}
	var out explainOut
	h.mustCall(t, "sql_explain", map[string]any{"connection": "pg-local", "statement": "select id from orders where status = 'paid';"}, &out)
	if out.Engine != "postgres" || out.Format != "text" || out.Truncated || out.ElapsedMs != 2 ||
		!slices.Equal(out.Plan, []string{rows[0][0].(string), rows[1][0].(string)}) {
		t.Errorf("explain = %+v", out)
	}
	h.mustCall(t, "sql_explain", map[string]any{"connection": "pg-local", "statement": "select 1", "analyze": true}, nil)
	want := []string{
		"EXPLAIN (FORMAT TEXT) select id from orders where status = 'paid'",
		"EXPLAIN (ANALYZE, BUFFERS, FORMAT TEXT) select 1",
	}
	if !slices.Equal(stmts, want) || !slices.Equal(limits, []int{maxPlanRows, maxPlanRows}) {
		t.Errorf("statements = %q, limits = %v; want %q, %d rows", stmts, limits, want, maxPlanRows)
	}

	// MySQL and MariaDB print one value holding every line (as text or
	// bytes); a line longer than a value's limit is cut and says so.
	long := strings.Repeat("x", maxValueBytes+100)
	rows = [][]any{{[]byte("-> Filter: (orders.status = 'paid')\r\n    -> Table scan on orders\n")}, {nil}, {long}}
	out = explainOut{}
	h.mustCall(t, "sql_explain", map[string]any{"connection": "pg-local", "statement": "select 1"}, &out)
	if len(out.Plan) != 3 || out.Plan[0] != "-> Filter: (orders.status = 'paid')" || out.Plan[1] != "    -> Table scan on orders" ||
		!strings.HasSuffix(out.Plan[2], "…") || len(out.Plan[2]) > maxValueBytes+len("…") || !out.Truncated {
		t.Errorf("explain = %q, truncated = %v", out.Plan, out.Truncated)
	}

	// A plan with more rows than were read says so.
	h.sql.SetQuery(func(string, int) (*sqldb.QueryResult, error) {
		return &sqldb.QueryResult{ResultSet: sqldb.ResultSet{Rows: [][]any{{"Append"}}}, Truncated: true, RowsAffected: -1}, nil
	})
	out = explainOut{}
	h.mustCall(t, "sql_explain", map[string]any{"connection": "pg-local", "statement": "select 1"}, &out)
	if !slices.Equal(out.Plan, []string{"Append"}) || !out.Truncated {
		t.Errorf("explain = %q, truncated = %v; want the row read, truncated", out.Plan, out.Truncated)
	}
}

// TestSQLExplainRefusesWrites: sql_explain takes only one query and
// refuses what sql_query refuses, with analyze or without; nothing
// refused reaches the backend.
func TestSQLExplainRefusesWrites(t *testing.T) {
	h := newHarness(t)
	for stmt, want := range map[string]string{
		// Queries that may write: refused as sql_query refuses them.
		"with d as (delete from orders returning *) select * from d": "read-only",
		"select nextval('orders_id_seq')":                            "read-only",
		"select pg_advisory_lock(1)":                                 "read-only",
		"select * from orders for update":                            "read-only",
		"select * into new_orders from orders":                       "read-only",
		// Not one query.
		"delete from orders":                 "can be explained",
		"UPDATE orders SET status = 'x'":     "can be explained",
		"analyze orders":                     "can be explained",
		"show work_mem":                      "can be explained",
		"select 1; delete from orders":       "can be explained",
		"explain analyze delete from orders": "EXPLAIN or DESCRIBE already",
		"explain analyze select 1":           "analyze: true",
	} {
		for _, analyze := range []bool{false, true} {
			h.mustFail(t, "sql_explain", map[string]any{"connection": "pg-local", "statement": stmt, "analyze": analyze}, want)
		}
	}
	h.mustFail(t, "sql_explain", map[string]any{"connection": "pg-local", "statement": "  ;  "}, "empty")
	h.mustFail(t, "sql_explain", map[string]any{"connection": "cache", "statement": "select 1"}, "redis_ tools")
	if q := h.sql.Queries(); len(q) != 0 {
		t.Errorf("statements reached the backend: %q", q)
	}
}

func TestQueryResultLimits(t *testing.T) {
	long := strings.Repeat("é", maxValueBytes) // 2 bytes a rune
	rows := make([][]any, 5000)
	for i := range rows {
		rows[i] = []any{int64(i), strings.Repeat("x", 100), nil, []byte{0xff, 0x00}, 2.5, time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)}
	}
	rows[0][1] = long
	res := &sqldb.QueryResult{
		ResultSet: sqldb.ResultSet{
			Fields: []sqldb.Field{{Name: "id", Type: "INT8"}, {Name: "s", Type: "TEXT"}, {Name: "n", Type: "TEXT"},
				{Name: "b", Type: "BYTEA"}, {Name: "f", Type: "FLOAT8"}, {Name: "d", Type: "DATE"}},
			Rows: rows,
		},
		RowsAffected: -1,
	}
	out := queryResult(res)
	if !out.Truncated || len(out.Rows) == 0 || len(out.Rows) >= len(rows) {
		t.Fatalf("rows = %d, truncated = %v: the result limit did not apply", len(out.Rows), out.Truncated)
	}
	if n := jsonSize(out.Rows); n > maxResultBytes+maxValueBytes*2 {
		t.Errorf("rows are %d bytes, want about %d at most", n, maxResultBytes)
	}
	s := out.Rows[0][1].(string)
	if len(s) > maxValueBytes+len("…") || !strings.HasSuffix(s, "…") || !strings.HasPrefix(s, "é") {
		t.Errorf("long value not cut on a rune boundary: %d bytes", len(s))
	}
	if got := cellValue(int64(1) << 60); got != "1152921504606846976" {
		t.Errorf("2^60 = %#v, want text", got)
	}
	if got := cellValue(uint64(1) << 53); got != uint64(1)<<53 {
		t.Errorf("2^53 = %#v, want the number", got)
	}
	if got := out.Rows[1][2:]; got[0] != nil || got[1] != "0xff00" || got[2] != 2.5 || got[3] != "2026-01-02" {
		t.Errorf("values = %#v", got)
	}
}

func TestRedisTools(t *testing.T) {
	h := newHarness(t)
	ok(t, h.redis.Set("user:1", "alice"))
	h.redis.HSet("user:1:profile", "name", "alice", "city", "Kyiv")
	if _, err := h.redis.RPush("queue", "a", "b", "c"); err != nil {
		t.Fatal(err)
	}
	ok(t, h.redis.Set("other", "x"))
	h.redis.SetTTL("user:1", time.Minute)
	h.redis.Select(1)
	ok(t, h.redis.Set("only-in-db1", "y"))
	h.redis.Select(0)

	var scan scanOut
	h.mustCall(t, "redis_scan", map[string]any{"connection": "cache", "match": "user:*"}, &scan)
	var keys []string
	for _, k := range scan.Keys {
		keys = append(keys, k.Key)
		if k.Key == "user:1" && (k.Type != "string" || k.TTLMs == nil || *k.TTLMs <= 0) {
			t.Errorf("user:1 = %+v", k)
		}
	}
	slices.Sort(keys)
	if !scan.Complete || !slices.Equal(keys, []string{"user:1", "user:1:profile"}) {
		t.Errorf("scan = %v complete=%v", keys, scan.Complete)
	}
	scan = scanOut{}
	h.mustCall(t, "redis_scan", map[string]any{"connection": "cache", "limit": 2}, &scan)
	if len(scan.Keys) != 2 || scan.Complete {
		t.Errorf("limited scan = %+v", scan)
	}
	scan = scanOut{}
	h.mustCall(t, "redis_scan", map[string]any{"connection": "cache", "db": 1}, &scan)
	if len(scan.Keys) != 1 || scan.Keys[0].Key != "only-in-db1" {
		t.Errorf("db 1 scan = %+v", scan)
	}

	var v getOut
	h.mustCall(t, "redis_get", map[string]any{"connection": "cache", "key": "user:1:profile"}, &v)
	if v.Type != "hash" || len(v.Items) != 2 || v.Total == nil || *v.Total != 2 {
		t.Errorf("hash = %+v", v)
	}
	v = getOut{}
	h.mustCall(t, "redis_get", map[string]any{"connection": "cache", "key": "queue", "count": 2}, &v)
	if v.Type != "list" || len(v.Items) != 2 || !v.Truncated || v.Items[1].Index == nil || *v.Items[1].Index != 1 || v.Items[1].Value != "b" {
		t.Errorf("list = %+v", v)
	}
	v = getOut{}
	h.mustCall(t, "redis_get", map[string]any{"connection": "cache", "key": "user:1"}, &v)
	if v.Type != "string" || v.Value != "alice" {
		t.Errorf("string = %+v", v)
	}
	h.mustFail(t, "redis_get", map[string]any{"connection": "cache", "key": "missing"}, "no such key")

	var c commandOut
	h.mustCall(t, "redis_command", map[string]any{"connection": "cache", "args": []string{"HGETALL", "user:1:profile"}}, &c)
	// RESP3 maps are [key, value] pairs.
	if arr, ok := c.Reply.([]any); !ok || len(arr) != 2 || !slices.Equal(arr[0].([]any), []any{"city", "Kyiv"}) {
		t.Errorf("HGETALL = %#v", c.Reply)
	}
	c = commandOut{}
	h.mustCall(t, "redis_command", map[string]any{"connection": "cache", "args": []string{"GET", "only-in-db1"}, "db": 1}, &c)
	if c.Reply != "y" {
		t.Errorf("GET in db 1 = %#v", c.Reply)
	}
	h.mustFail(t, "redis_command", map[string]any{"connection": "cache", "args": []string{"HGET", "queue", "x"}}, "WRONGTYPE")
	h.mustFail(t, "redis_command", map[string]any{"connection": "cache", "args": []string{}}, "empty")
}

// TestRedisCommandRefusesWrites: a connection configured readonly: false
// is read-only over MCP; nothing that may write reaches the server.
func TestRedisCommandRefusesWrites(t *testing.T) {
	h := newHarness(t)
	ok(t, h.redis.Set("k", "v"))
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"SET", "k", "w"}, "read-only"},
		{[]string{"DEL", "k"}, "read-only"},
		{[]string{"EXPIRE", "k", "1"}, "read-only"},
		{[]string{"FLUSHDB"}, "read-only"},
		{[]string{"CONFIG", "SET", "maxmemory", "1"}, "read-only"},
		{[]string{"EVAL", "return redis.call('del', 'k')", "0"}, "read-only"},
		{[]string{"KEYS", "*"}, "KEYS is blocked"},
		{[]string{"SELECT", "1"}, "db argument"},
		{[]string{"SUBSCRIBE", "ch"}, "streams messages"},
		{[]string{"MULTI"}, "not supported"},
	} {
		h.mustFail(t, "redis_command", map[string]any{"connection": "cache", "args": tc.args}, tc.want)
	}
	if got, err := h.redis.Get("k"); err != nil || got != "v" {
		t.Errorf("k = %q, %v after refused writes", got, err)
	}
	h.mustFail(t, "redis_scan", map[string]any{"connection": "cache", "db": -1}, "negative")

	// A cluster ignores the DB in its URL (config warns); only an
	// explicit other DB is refused.
	h.mustCall(t, "redis_scan", map[string]any{"connection": "cache-cluster"}, nil)
	h.mustCall(t, "redis_scan", map[string]any{"connection": "cache-cluster", "db": 0}, nil)
	h.mustFail(t, "redis_scan", map[string]any{"connection": "cache-cluster", "db": 1}, "only DB 0")
}

func TestKafkaTools(t *testing.T) {
	h := newHarness(t)
	var topics topicsOut
	h.mustCall(t, "kafka_list_topics", map[string]any{"connection": "events"}, &topics)
	var names []string
	for _, tp := range topics.Topics {
		names = append(names, tp.Name)
	}
	if slices.Contains(names, "__consumer_offsets") || !slices.Contains(names, "orders.events") {
		t.Errorf("topics = %v", names)
	}
	topics = topicsOut{}
	h.mustCall(t, "kafka_list_topics", map[string]any{"connection": "events", "include_internal": true, "filter": "consumer"}, &topics)
	if len(topics.Topics) != 1 || topics.Topics[0].Name != "__consumer_offsets" || !topics.Topics[0].Internal {
		t.Errorf("internal topics = %+v", topics)
	}

	var d describeTopicOut
	h.mustCall(t, "kafka_describe_topic", map[string]any{"connection": "events", "topic": "orders.events"}, &d)
	if len(d.Partitions) != 3 || d.Topic.Partitions != 3 || len(d.Partitions[1].ISR) != 1 {
		t.Errorf("describe = %+v", d)
	}

	var msgs readOut
	h.mustCall(t, "kafka_read_messages", map[string]any{"connection": "events", "topic": "orders.events", "start": "newest-2"}, &msgs)
	if len(msgs.Messages) != 6 || msgs.Truncated || msgs.Start != "newest-2" {
		t.Fatalf("newest-2 = %+v", msgs)
	}
	m := msgs.Messages[0]
	if m.Partition != 0 || m.Key == nil || !strings.HasPrefix(*m.Key, "order-") || m.Value == nil || len(m.Headers) != 1 {
		t.Errorf("first message = %+v", m)
	}
	for i := 1; i < len(msgs.Messages); i++ {
		a, b := msgs.Messages[i-1], msgs.Messages[i]
		if a.Partition > b.Partition || a.Partition == b.Partition && a.Offset >= b.Offset {
			t.Errorf("messages not by partition, offset: %+v then %+v", a, b)
		}
	}

	msgs = readOut{}
	h.mustCall(t, "kafka_read_messages", map[string]any{"connection": "events", "topic": "orders.events", "start": "oldest", "limit": 5}, &msgs)
	if len(msgs.Messages) != 5 || !msgs.Truncated {
		t.Errorf("limited read = %d messages, truncated %v", len(msgs.Messages), msgs.Truncated)
	}
	msgs = readOut{}
	h.mustCall(t, "kafka_read_messages", map[string]any{"connection": "events", "topic": "orders.events", "partition": 2, "start": "offset:1"}, &msgs)
	if len(msgs.Messages) != 3 || msgs.Messages[0].Offset != 1 || msgs.Messages[0].Partition != 2 {
		t.Errorf("offset read = %+v", msgs)
	}
	msgs = readOut{}
	h.mustCall(t, "kafka_read_messages", map[string]any{"connection": "events", "topic": "users.audit", "start": "oldest"}, &msgs)
	if len(msgs.Messages) != 1 || msgs.Messages[0].ValueEncoding != "base64" || msgs.Messages[0].Key != nil {
		t.Errorf("binary read = %+v", msgs)
	}
	msgs = readOut{}
	h.mustCall(t, "kafka_read_messages", map[string]any{"connection": "events", "topic": "payments.events", "start": "time:-15m"}, &msgs)
	if len(msgs.Messages) != 0 || msgs.Start != "2026-11-30T18:09:51Z" {
		t.Errorf("time read = %+v", msgs)
	}
	h.mustFail(t, "kafka_read_messages", map[string]any{"connection": "events", "topic": "orders.events", "start": "newest"}, "newest-N")
	h.mustFail(t, "kafka_read_messages", map[string]any{"connection": "events", "topic": "orders.events", "start": "offset:3"}, "needs a partition")
	h.mustFail(t, "kafka_read_messages", map[string]any{"connection": "events", "topic": "orders.events", "start": "sideways"}, "use oldest")

	var groups groupsOut
	h.mustCall(t, "kafka_list_groups", map[string]any{"connection": "events"}, &groups)
	if len(groups.Groups) != 4 {
		t.Errorf("groups = %+v", groups)
	}
	var g describeGroupOut
	h.mustCall(t, "kafka_describe_group", map[string]any{"connection": "events", "group": "orders-indexer"}, &g)
	if g.Group.ID != "orders-indexer" || len(g.Members) != 2 || len(g.Partitions) == 0 || g.Members[0].Assigned[0].Topic != "orders.events" {
		t.Errorf("group = %+v", g)
	}
	var b brokersOut
	h.mustCall(t, "kafka_brokers", map[string]any{"connection": "events"}, &b)
	if len(b.Brokers) == 0 || b.Topics == 0 {
		t.Errorf("brokers = %+v", b)
	}

	// Reading never produces or commits.
	if len(h.kafka.Produced()) != 0 {
		t.Errorf("produced %d records", len(h.kafka.Produced()))
	}
	if h.kafka.Consumers() != 0 {
		t.Errorf("%d consumers still running", h.kafka.Consumers())
	}
}

func TestKafkaReadTimeout(t *testing.T) {
	h := newHarness(t)
	h.srv.readTimeout = 50 * time.Millisecond
	h.kafka.SetDelay(5 * time.Second)
	h.mustFail(t, "kafka_read_messages", map[string]any{"connection": "events", "topic": "orders.events"}, "timed out after 50ms")
}

// TestDebugLogHoldsNoData: the debug log names tools and connections, but
// never statements, keys or arguments, also when a call fails (SPEC §8).
func TestDebugLogHoldsNoData(t *testing.T) {
	h := newHarness(t)
	h.sql.SetQuery(func(stmt string, _ int) (*sqldb.QueryResult, error) {
		return nil, errors.New(`syntax error at or near "secret_table_xyz"`)
	})
	h.mustFail(t, "sql_query", map[string]any{"connection": "pg-local", "statement": "select * from secret_table_xyz"}, "syntax error")
	h.mustFail(t, "sql_explain", map[string]any{"connection": "pg-local", "statement": "select * from secret_table_xyz"}, "syntax error")
	ok(t, h.redis.Set("secret-key-abc", "v"))
	h.mustCall(t, "redis_command", map[string]any{"connection": "cache", "args": []string{"GET", "secret-key-abc"}}, nil)
	log := h.log.String()
	for _, s := range []string{"secret_table_xyz", "secret-key-abc"} {
		if strings.Contains(log, s) {
			t.Errorf("debug log contains %q:\n%s", s, log)
		}
	}
	if !strings.Contains(log, "tool=sql_query") || !strings.Contains(log, "tool=sql_explain") || !strings.Contains(log, "conn=pg-local") {
		t.Errorf("debug log does not name the tool and connection:\n%s", log)
	}
}

func TestParseStart(t *testing.T) {
	now := time.Date(2026, 11, 30, 18, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		in   string
		one  bool
		want kafka.Start
	}{
		{"", false, kafka.Start{Kind: kafka.StartNewestMinus, N: 10}},
		{"oldest", false, kafka.Start{Kind: kafka.StartOldest}},
		{"Newest-1,000", false, kafka.Start{Kind: kafka.StartNewestMinus, N: 1000}},
		{"offset:42", true, kafka.Start{Kind: kafka.StartOffset, N: 42}},
	} {
		got, err := parseStart(tc.in, tc.one, now)
		if err != nil || got != tc.want {
			t.Errorf("parseStart(%q) = %+v, %v; want %+v", tc.in, got, err, tc.want)
		}
	}
	got, err := parseStart("time:-1h", false, now)
	if err != nil || !got.Time.Equal(now.Add(-time.Hour)) {
		t.Errorf("time:-1h = %+v, %v", got, err)
	}
	for _, bad := range []string{"newest", "newest-0", "offset:1", "time:", "later"} {
		if _, err := parseStart(bad, false, now); err == nil {
			t.Errorf("parseStart(%q) succeeded", bad)
		}
	}
}

func TestCacheClose(t *testing.T) {
	c := newCache[*closer]()
	ctx := context.Background()
	a, err := c.get(ctx, "a", func(context.Context) (*closer, error) { return &closer{}, nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.get(ctx, "b", func(context.Context) (*closer, error) { return nil, errors.New("no") }); err == nil {
		t.Fatal("a failed open succeeded")
	}
	b, err := c.get(ctx, "b", func(context.Context) (*closer, error) { return &closer{}, nil })
	if err != nil {
		t.Fatal("a failed open was cached:", err)
	}
	c.drop(func(k string) bool { return k == "a" })
	if !a.closed.Load() || b.closed.Load() {
		t.Errorf("drop(a): a closed %v, b closed %v", a.closed.Load(), b.closed.Load())
	}
	// A call waiting for another's open gives up with its context.
	slow := make(chan struct{})
	go func() {
		_, _ = c.get(ctx, "slow", func(context.Context) (*closer, error) {
			<-slow
			return &closer{}, nil
		})
	}()
	time.Sleep(10 * time.Millisecond)
	cctx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if _, err := c.get(cctx, "slow", func(context.Context) (*closer, error) { return &closer{}, nil }); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("waiting get = %v, want the context's deadline", err)
	}
	close(slow)

	c.close()
	if !b.closed.Load() {
		t.Error("close left b open")
	}
	if _, err := c.get(ctx, "a", func(context.Context) (*closer, error) { return &closer{}, nil }); !errors.Is(err, errClosed) {
		t.Errorf("get after close = %v", err)
	}
}

// sharedSQL hands out the one fake, counting Close instead of closing it.
type sharedSQL struct {
	sqldb.SQL
	closes *atomic.Int32
}

func (s sharedSQL) Close() error {
	s.closes.Add(1)
	return nil
}

// ok fails the test when preparing miniredis fails.
func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func cellValue(v any) any {
	out, _ := cell(v, "INT8", maxValueBytes)
	return out
}

type closer struct{ closed atomic.Bool }

func (c *closer) Close() error {
	c.closed.Store(true)
	return nil
}

// TestResultsFitInline: big results stay under the 50,000 characters
// past which Claude Code saves a tool result to a file instead of showing
// it to the model.
func TestResultsFitInline(t *testing.T) {
	h := newHarness(t)
	rows := make([][]any, 1000)
	for i := range rows {
		rows[i] = []any{int64(i), strings.Repeat("v", 300)}
	}
	h.sql.SetQuery(func(string, int) (*sqldb.QueryResult, error) {
		return &sqldb.QueryResult{ResultSet: sqldb.ResultSet{
			Fields: []sqldb.Field{{Name: "id", Type: "INT8"}, {Name: "s", Type: "TEXT"}}, Rows: rows,
		}, RowsAffected: -1}, nil
	})
	for i := range 1000 {
		ok(t, h.redis.Set(fmt.Sprintf("%s:%04d", strings.Repeat("k", 150), i), "v"))
	}
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"sql_query", map[string]any{"connection": "pg-local", "statement": "select * from big", "limit": 1000}},
		{"sql_explain", map[string]any{"connection": "pg-local", "statement": "select * from big", "analyze": true}},
		{"redis_scan", map[string]any{"connection": "cache", "limit": 1000}},
	} {
		res, err := h.cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tc.tool, Arguments: tc.args})
		if err != nil || res.IsError {
			t.Fatalf("%s: %v %+v", tc.tool, err, res)
		}
		text := res.Content[0].(*mcp.TextContent).Text
		if n := utf8.RuneCountInString(text); n >= 50_000 {
			t.Errorf("%s: %d characters, want under 50,000", tc.tool, n)
		}
		if !strings.Contains(text, `"truncated":true`) && !strings.Contains(text, `"complete":false`) {
			t.Errorf("%s: a cut result does not say so", tc.tool)
		}
	}
}

func TestShare(t *testing.T) {
	for _, tc := range []struct {
		avail map[int32]int64
		limit int64
		want  map[int32]int64
		more  bool
	}{
		{map[int32]int64{0: 10, 1: 10, 2: 10}, 20, map[int32]int64{0: 7, 1: 7, 2: 6}, true},
		{map[int32]int64{0: 1, 1: 100, 2: 0}, 20, map[int32]int64{0: 1, 1: 19}, true},
		{map[int32]int64{0: 3, 1: 4}, 20, map[int32]int64{0: 3, 1: 4}, false},
		{map[int32]int64{0: 5, 1: 5, 2: 5}, 2, map[int32]int64{0: 1, 1: 1}, true},
		{map[int32]int64{}, 20, map[int32]int64{}, false},
	} {
		got, more := share(tc.avail, tc.limit)
		var sum int64
		for _, n := range got {
			sum += n
		}
		if more != tc.more || sum != min(tc.limit, sumOf(tc.avail)) || len(got) != len(tc.want) {
			t.Errorf("share(%v, %d) = %v, %v; want %v, %v", tc.avail, tc.limit, got, more, tc.want, tc.more)
		}
		for p, n := range tc.want {
			if d := got[p] - n; d < -1 || d > 1 {
				t.Errorf("share(%v, %d)[%d] = %d, want about %d", tc.avail, tc.limit, p, got[p], n)
			}
		}
	}
}

func sumOf(m map[int32]int64) int64 {
	var s int64
	for _, n := range m {
		s += n
	}
	return s
}

// TestKafkaReadSharesPartitions: a limited read samples every partition,
// not whichever answered first; newest-N reads the newest of each.
func TestKafkaReadSharesPartitions(t *testing.T) {
	h := newHarness(t)
	var msgs readOut
	h.mustCall(t, "kafka_read_messages", map[string]any{"connection": "events", "topic": "orders.events", "start": "newest-4", "limit": 3}, &msgs)
	if len(msgs.Messages) != 3 || !msgs.Truncated {
		t.Fatalf("read = %+v", msgs)
	}
	for i, m := range msgs.Messages {
		// orders.events has 4 records a partition, offsets 0–3.
		if m.Partition != int32(i) || m.Offset != 3 {
			t.Errorf("message %d = partition %d offset %d, want partition %d offset 3 (the newest)", i, m.Partition, m.Offset, i)
		}
	}
	msgs = readOut{}
	h.mustCall(t, "kafka_read_messages", map[string]any{"connection": "events", "topic": "orders.events", "start": "oldest", "limit": 3}, &msgs)
	for i, m := range msgs.Messages {
		if m.Partition != int32(i) || m.Offset != 0 {
			t.Errorf("oldest message %d = partition %d offset %d", i, m.Partition, m.Offset)
		}
	}
	msgs = readOut{}
	h.mustCall(t, "kafka_read_messages", map[string]any{"connection": "events", "topic": "payments.events", "start": "time:-1m"}, &msgs)
	if len(msgs.Messages) != 0 || msgs.Truncated {
		t.Errorf("empty window = %+v", msgs)
	}
}

// TestKafkaReadFilter: a filter searches the whole range, matching the
// key, the value or a header as key=value, and shares the limit between
// the partitions by their matches.
func TestKafkaReadFilter(t *testing.T) {
	h := newHarness(t)
	// orders.events: record i is at partition i%3, offset i/3, with key
	// order-<88200+i>, type created (p0), paid (p1) or shipped (p2) and
	// the header trace-id=9f2c<i as 4 hex digits>.
	read := func(args map[string]any) readOut {
		t.Helper()
		args["connection"], args["topic"] = "events", "orders.events"
		var out readOut
		h.mustCall(t, "kafka_read_messages", args, &out)
		return out
	}
	// One header among all the messages: the whole range is read.
	out := read(map[string]any{"start": "oldest", "filter": "TRACE-ID=9f2c000a"})
	if len(out.Messages) != 1 || out.Truncated || out.Scanned != 12 {
		t.Fatalf("header filter = %+v", out)
	}
	if m := out.Messages[0]; m.Partition != 1 || m.Offset != 3 || *m.Key != "order-88210" || len(m.Headers) != 1 {
		t.Errorf("header match = %+v", m)
	}
	// A regular expression, per header.
	out = read(map[string]any{"start": "oldest", "filter": `re:^trace-id=9f2c000[0-2]$`})
	if len(out.Messages) != 3 || out.Truncated {
		t.Errorf("regex filter = %+v", out)
	}
	// Values match too; newest-N searches the last N of each partition.
	out = read(map[string]any{"start": "newest-2", "filter": `"paid"`})
	if len(out.Messages) != 2 || out.Truncated || out.Scanned != 6 ||
		out.Messages[0].Partition != 1 || out.Messages[0].Offset != 2 || out.Messages[1].Offset != 3 {
		t.Errorf("newest-2 paid = %+v", out)
	}
	// More matches than the limit: one from each partition, the first
	// ones, and the read stops once more could not change that.
	out = read(map[string]any{"start": "oldest", "filter": "trace-id", "limit": 3})
	if len(out.Messages) != 3 || !out.Truncated || out.Scanned >= 12 {
		t.Fatalf("limited filter = %+v", out)
	}
	for i, m := range out.Messages {
		if m.Partition != int32(i) || m.Offset != 0 {
			t.Errorf("limited message %d = partition %d offset %d, want partition %d offset 0", i, m.Partition, m.Offset, i)
		}
	}
	// One partition with more matches than the limit: the search stops
	// after one more and says the result is truncated.
	out = read(map[string]any{"start": "oldest", "partition": 0, "filter": "created", "limit": 2})
	if len(out.Messages) != 2 || !out.Truncated || out.Scanned != 3 || out.Messages[1].Offset != 1 {
		t.Errorf("one partition, limit 2 = %+v", out)
	}
	// newest-N: the newest matches of each partition.
	out = read(map[string]any{"start": "newest-4", "filter": "order-", "limit": 3})
	if len(out.Messages) != 3 || !out.Truncated {
		t.Fatalf("newest filter = %+v", out)
	}
	for i, m := range out.Messages {
		if m.Partition != int32(i) || m.Offset != 3 {
			t.Errorf("newest message %d = partition %d offset %d, want partition %d offset 3", i, m.Partition, m.Offset, i)
		}
	}
	// Nothing matches: an empty result that says how much was read.
	out = read(map[string]any{"start": "oldest", "filter": "nothing"})
	if len(out.Messages) != 0 || out.Truncated || out.Scanned != 12 {
		t.Errorf("no match = %+v", out)
	}
	// An empty filter, or re: alone, filters nothing.
	out = read(map[string]any{"start": "oldest", "filter": "re:"})
	if len(out.Messages) != 12 || out.Scanned != 0 {
		t.Errorf("empty filter = %+v", out)
	}
	h.mustFail(t, "kafka_read_messages", map[string]any{"connection": "events", "topic": "orders.events", "filter": "re:("}, "filter: error parsing regexp")

	h.srv.readTimeout = 50 * time.Millisecond
	h.kafka.SetDelay(5 * time.Second)
	h.mustFail(t, "kafka_read_messages", map[string]any{"connection": "events", "topic": "orders.events", "filter": "x"}, "timed out after 50ms")
	if h.kafka.Consumers() != 0 {
		t.Errorf("%d consumers still running", h.kafka.Consumers())
	}
}

// TestKafkaReadJQ: jq selects and reshapes messages as kcat | jq -c
// does, after the filter, and shares the limit between partitions by
// matches as the filter does.
func TestKafkaReadJQ(t *testing.T) {
	h := newHarness(t)
	// orders.events: record i is at partition i%3, offset i/3, with key
	// order-<88200+i>, value {"type": created (p0), paid (p1) or shipped
	// (p2), "order": 88200+i, "amount": <100+i>.90} and the header
	// trace-id=9f2c<i as 4 hex digits>.
	read := func(args map[string]any) readOut {
		t.Helper()
		args["connection"], args["topic"] = "events", "orders.events"
		var out readOut
		h.mustCall(t, "kafka_read_messages", args, &out)
		return out
	}
	outputs := func(out readOut) string {
		var b strings.Builder
		for _, m := range out.Messages {
			data, _ := json.Marshal(m.Output)
			fmt.Fprintf(&b, "%d/%d %s\n", m.Partition, m.Offset, data)
		}
		return b.String()
	}

	// select on the parsed value, and a projection in place of the
	// message.
	out := read(map[string]any{"start": "oldest", "jq": `select(.value.type == "paid") | {key, order: .value.order}`})
	want := `1/0 [{"key":"order-88201","order":88201}]
1/1 [{"key":"order-88204","order":88204}]
1/2 [{"key":"order-88207","order":88207}]
1/3 [{"key":"order-88210","order":88210}]
`
	if got := outputs(out); got != want || out.Truncated || out.Scanned != 12 || out.JQErrors != 0 {
		t.Errorf("select paid = %+v\n%s", out, got)
	}
	if m := out.Messages[0]; m.Key != nil || m.Value != nil || m.Headers != nil || m.Timestamp == "" {
		t.Errorf("a jq message keeps key, value or headers: %+v", m)
	}
	// Headers by name; the filter runs first.
	out = read(map[string]any{"start": "oldest", "filter": "shipped", "jq": `(.headers | from_entries)["trace-id"]`})
	if got := outputs(out); got != "2/0 [\"9f2c0002\"]\n2/1 [\"9f2c0005\"]\n2/2 [\"9f2c0008\"]\n2/3 [\"9f2c000b\"]\n" {
		t.Errorf("filter then jq = %s", got)
	}
	// Several outputs for one message; numbers stay as written.
	out = read(map[string]any{"start": "oldest", "partition": 0, "limit": 1, "jq": `.value | .amount, (keys | length)`})
	// (The test client decodes numbers as floats, so 100.90 reads 100.9.)
	if got := outputs(out); got != "0/0 [100.9,3]\n" || !out.Truncated {
		t.Errorf("several outputs = %s, truncated %v", got, out.Truncated)
	}
	// Every message matches: the limit is shared and the search stops
	// early, as with a filter.
	out = read(map[string]any{"start": "oldest", "jq": ".offset", "limit": 3})
	if got := outputs(out); got != "0/0 [0]\n1/0 [0]\n2/0 [0]\n" || !out.Truncated || out.Scanned >= 12 {
		t.Errorf("limit 3 = %s, %+v", got, out)
	}
	// newest-N: the newest matches of each partition.
	out = read(map[string]any{"start": "newest-2", "jq": `select(.value.amount > 108) | .value.order`})
	if got := outputs(out); got != "0/3 [88209]\n1/3 [88210]\n2/2 [88208]\n2/3 [88211]\n" || out.Scanned != 6 {
		t.Errorf("newest-2 = %s, %+v", got, out)
	}
	// A program that fails on a message skips it and says so.
	out = read(map[string]any{"start": "oldest", "jq": `if .offset == 0 then .value.type.x else .offset end`})
	if len(out.Messages) != 9 || out.JQErrors != 3 || !strings.Contains(out.JQError, "string") {
		t.Errorf("failing program = %d messages, %d errors, %q", len(out.Messages), out.JQErrors, out.JQError)
	}
	// Outputs stop at a result's size; an output nested too deep to
	// walk is an error, not a crash.
	out = read(map[string]any{"start": "oldest", "partition": 0, "limit": 1, "jq": "range(100000)"})
	if len(out.Messages) != 1 || !out.Truncated || len(out.Messages[0].Output) >= 100000 || jsonSize(out.Messages) > maxResultBytes+256 {
		t.Errorf("many outputs = %d outputs (%d bytes), truncated %v", len(out.Messages[0].Output), jsonSize(out.Messages), out.Truncated)
	}
	out = read(map[string]any{"start": "oldest", "partition": 0, "jq": "reduce range(20000) as $_ (null; [.])"})
	if len(out.Messages) != 0 || out.JQErrors != 4 || !strings.Contains(out.JQError, "deeper than") {
		t.Errorf("too deep = %+v", out)
	}
	h.mustFail(t, "kafka_read_messages", map[string]any{"connection": "events", "topic": "orders.events", "jq": ".value |"}, "jq: ")
	h.mustFail(t, "kafka_read_messages", map[string]any{"connection": "events", "topic": "orders.events", "jq": "env.HOME, input"}, "jq: ")
}

// TestKafkaReadCountBy: count_by counts the messages of the whole range
// by a jq expression, after filter and jq, most frequent first.
func TestKafkaReadCountBy(t *testing.T) {
	h := newHarness(t)
	read := func(args map[string]any) readOut {
		t.Helper()
		args["connection"], args["topic"] = "events", "orders.events"
		var out readOut
		h.mustCall(t, "kafka_read_messages", args, &out)
		return out
	}
	counts := func(out readOut) string {
		if out.Counts == nil {
			return "no counts"
		}
		data, _ := json.Marshal(*out.Counts)
		return string(data)
	}

	out := read(map[string]any{"start": "oldest", "count_by": ".value.type"})
	if got := counts(out); got != `[{"value":"created","count":4},{"value":"paid","count":4},{"value":"shipped","count":4}]` ||
		len(out.Messages) != 0 || out.Matched != 12 || out.Scanned != 12 || out.Values != 3 || out.Truncated {
		t.Errorf("by type = %s, %+v", got, out)
	}
	// After a filter and a jq select; ties by value.
	out = read(map[string]any{"start": "oldest", "filter": "re:trace-id=9f2c000[0-9a]$", "jq": "select(.value.amount > 105)", "count_by": ".partition"})
	if got := counts(out); got != `[{"value":0,"count":2},{"value":1,"count":2},{"value":2,"count":2}]` {
		t.Errorf("filter, jq, count_by = %s, %+v", got, out)
	}
	if out.Matched != 6 || out.Scanned != 12 {
		t.Errorf("filter, jq, count_by: matched %d, scanned %d", out.Matched, out.Scanned)
	}
	// Several values per message, on each output of jq; the limit is the
	// number of values.
	out = read(map[string]any{"start": "newest-1", "jq": ".value", "count_by": "keys[]", "limit": 2})
	if got := counts(out); got != `[{"value":"amount","count":3},{"value":"order","count":3}]` || out.Values != 3 || !out.Truncated || out.Scanned != 3 {
		t.Errorf("keys, limit 2 = %s, %+v", got, out)
	}
	// Failures are counted and the read goes on.
	out = read(map[string]any{"start": "oldest", "count_by": "if .partition == 1 then error(\"p1\") else .headers[0].key end"})
	if got := counts(out); got != `[{"value":"trace-id","count":8}]` || out.JQErrors != 4 || !strings.Contains(out.JQError, "p1") || out.Matched != 8 {
		t.Errorf("failing count_by = %s, %+v", got, out)
	}
	out = read(map[string]any{"start": "oldest", "count_by": "range(2000)"})
	if len(*out.Counts) != 0 || out.JQErrors != 12 || !strings.Contains(out.JQError, "more than 1000 values") {
		t.Errorf("too many values = %+v", out)
	}
	// Long values are counted whole and shown cut.
	out = read(map[string]any{"start": "oldest", "count_by": `("x" * 5000) + (.partition | tostring)`})
	if got := out.Counts; got == nil || len(*got) != 3 || out.Values != 3 || !out.Truncated || (*got)[0].Count != 4 {
		t.Errorf("long values = %+v", out)
	}
	// Nothing to count: an empty list, not an error.
	out = read(map[string]any{"start": "oldest", "filter": "nothing", "count_by": "."})
	if out.Counts == nil || len(*out.Counts) != 0 || out.Scanned != 12 {
		t.Errorf("nothing = %+v", out)
	}
	h.mustFail(t, "kafka_read_messages", map[string]any{"connection": "events", "topic": "orders.events", "count_by": "{"}, "count_by: ")
}

// TestKafkaJQTimeout: a jq program that runs for ever, and a count that
// runs out of time, end with the read and return what they have.
func TestKafkaJQTimeout(t *testing.T) {
	h := newHarness(t)
	h.srv.readTimeout = 50 * time.Millisecond
	oldest := kafka.Start{Kind: kafka.StartOldest}
	forever, err := compileJQ("range(1e15) | empty")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	out, err := h.srv.read(context.Background(), h.kafka, "orders.events", kafka.AllPartitions, oldest, 20, &query{jq: forever})
	if err != nil || len(out.Messages) != 0 || !out.Truncated || out.Scanned != 1 || time.Since(start) > 5*time.Second {
		t.Errorf("endless program = %+v, %v after %s", out, err, time.Since(start))
	}
	byType, _ := compileJQ(".value.type")
	out, err = h.srv.read(context.Background(), stalling{h.kafka}, "orders.events", kafka.AllPartitions, oldest, 20, &query{countBy: byType})
	if err != nil || out.Counts == nil || len(*out.Counts) != 1 || !out.Truncated || out.Scanned != 1 || out.Matched != 1 {
		t.Errorf("stalled count = %+v, %v", out, err)
	}
	if h.kafka.Consumers() != 0 {
		t.Errorf("%d consumers still running", h.kafka.Consumers())
	}
}

// stalling is a Kafka whose reads deliver one record, then nothing until
// they are stopped.
type stalling struct{ *kafkatest.Fake }

func (s stalling) Consume(ctx context.Context, spec kafka.ConsumeSpec) (<-chan kafka.Record, <-chan error) {
	in, errs := s.Fake.Consume(ctx, spec)
	out := make(chan kafka.Record)
	go func() {
		defer close(out)
		if r, ok := <-in; ok {
			select {
			case out <- r:
			case <-ctx.Done():
			}
		}
		<-ctx.Done()
		for range in {
			continue
		}
	}()
	return out, errs
}

// TestKafkaSearchTimeout: a search that runs out of time after reading
// something returns what it found, truncated, instead of failing.
func TestKafkaSearchTimeout(t *testing.T) {
	h := newHarness(t)
	h.srv.readTimeout = 50 * time.Millisecond
	k := stalling{h.kafka}
	oldest := kafka.Start{Kind: kafka.StartOldest}
	for _, c := range []struct {
		filter string
		want   int
	}{{"order-88200", 1}, {"nothing", 0}} {
		f, err := kafka.ParseFilter(c.filter)
		if err != nil {
			t.Fatal(err)
		}
		out, err := h.srv.read(context.Background(), k, "orders.events", kafka.AllPartitions, oldest, 20, &query{filter: f})
		if err != nil {
			t.Fatalf("%s: %v", c.filter, err)
		}
		if len(out.Messages) != c.want || !out.Truncated || out.Scanned != 1 {
			t.Errorf("%s: %+v", c.filter, out)
		}
	}
	// Without a filter a read that times out keeps what it read too.
	out, err := h.srv.read(context.Background(), k, "orders.events", kafka.AllPartitions, oldest, 20, nil)
	if err != nil || len(out.Messages) != 1 || !out.Truncated || out.Scanned != 0 {
		t.Errorf("unfiltered: %+v, %v", out, err)
	}
	if h.kafka.Consumers() != 0 {
		t.Errorf("%d consumers still running", h.kafka.Consumers())
	}
}

// generated is a Kafka over generated partitions whose reads deliver
// the records in runs from random partitions, as a broker's fetches do.
// A record's value says whether it matches ("m") or not ("-"); a
// partition marked in marker ends with a transaction marker, an offset
// that is read but never delivered.
type generated struct {
	*kafkatest.Fake
	parts  [][]bool
	marker []bool
	rng    *rand.Rand
}

func (g generated) Resolve(_ context.Context, _ string, _ int32, start kafka.Start) (kafka.Positions, error) {
	pos := kafka.Positions{}
	for p, recs := range g.parts {
		hi := int64(len(recs))
		r := kafka.Range{High: hi}
		if start.Kind == kafka.StartNewestMinus {
			r.Start = max(hi-start.N, 0)
		}
		pos[int32(p)] = r
	}
	return pos, nil
}

func (g generated) Consume(ctx context.Context, spec kafka.ConsumeSpec) (<-chan kafka.Record, <-chan error) {
	next := maps.Clone(spec.Offsets)
	var order []kafka.Record
	for {
		var open []int32
		for p, o := range next {
			if o < spec.Until[p] {
				open = append(open, p)
			}
		}
		if len(open) == 0 {
			break
		}
		slices.Sort(open)
		p := open[g.rng.IntN(len(open))]
		for n := 1 + g.rng.IntN(4); n > 0 && next[p] < spec.Until[p]; n-- {
			o := next[p]
			next[p]++
			if g.marker[p] && o == int64(len(g.parts[p]))-1 {
				continue
			}
			v := "-"
			if g.parts[p][o] {
				v = "m"
			}
			order = append(order, kafka.Record{Partition: p, Offset: o, Value: []byte(v)})
		}
	}
	out, errs := make(chan kafka.Record), make(chan error)
	go func() {
		defer close(errs)
		defer close(out)
		for _, r := range order {
			select {
			case out <- r:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, errs
}

// TestKafkaSearchStopsEarlyOnlyWhenSettled: a search that stops early
// returns what reading every message would, truncated flag included.
func TestKafkaSearchStopsEarlyOnlyWhenSettled(t *testing.T) {
	h := newHarness(t)
	f, err := kafka.ParseFilter("m")
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range 3000 {
		parts := make([][]bool, 1+rng.IntN(5))
		marker := make([]bool, len(parts))
		for p := range parts {
			parts[p] = make([]bool, rng.IntN(12))
			for o := range parts[p] {
				parts[p][o] = rng.IntN(3) > 0
			}
			if len(parts[p]) > 0 && rng.IntN(4) == 0 {
				marker[p] = true
				parts[p][len(parts[p])-1] = false
			}
		}
		limit := 1 + rng.IntN(8)
		start := kafka.Start{Kind: kafka.StartOldest}
		if rng.IntN(3) == 0 {
			start = kafka.Start{Kind: kafka.StartNewestMinus, N: int64(1 + rng.IntN(10))}
		}
		// What reading every message gives.
		window := func(p int) []bool {
			if start.Kind == kafka.StartNewestMinus {
				return parts[p][max(len(parts[p])-int(start.N), 0):]
			}
			return parts[p]
		}
		counts, matched := map[int32]int64{}, map[int32][]int64{}
		var total int
		for p := range parts {
			first := len(parts[p]) - len(window(p))
			for o, m := range window(p) {
				if m {
					matched[int32(p)] = append(matched[int32(p)], int64(first+o))
					total++
				}
			}
			counts[int32(p)] = int64(min(len(matched[int32(p)]), limit))
		}
		alloc, _ := share(counts, int64(limit))
		var want []string
		for p := range parts {
			offs := matched[int32(p)]
			n := int(alloc[int32(p)])
			if start.Kind == kafka.StartNewestMinus {
				offs = offs[len(offs)-n:]
			} else {
				offs = offs[:n]
			}
			for _, o := range offs {
				want = append(want, fmt.Sprintf("%d/%d", p, o))
			}
		}
		wantTruncated := len(want) < total

		out, err := h.srv.read(context.Background(), generated{h.kafka, parts, marker, rng}, "t", kafka.AllPartitions, start, limit, &query{filter: f})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, m := range out.Messages {
			got = append(got, fmt.Sprintf("%d/%d", m.Partition, m.Offset))
		}
		if !slices.Equal(got, want) || out.Truncated != wantTruncated {
			t.Fatalf("case %d (%v, markers %v, limit %d, start %s): got %v truncated %v, want %v truncated %v",
				i, parts, marker, limit, start, got, out.Truncated, want, wantTruncated)
		}
	}
}

// TestSettled: a search for the first matches stops only when no
// partition still being read could get a larger share.
func TestSettled(t *testing.T) {
	type part struct {
		matched int64
		done    bool
	}
	for _, c := range []struct {
		parts []part
		limit int
		want  bool
	}{
		{[]part{{1, false}, {1, false}}, 4, false},           // under the limit
		{[]part{{3, false}, {3, false}}, 4, true},            // each has more than its 2
		{[]part{{3, false}, {2, false}}, 4, false},           // the second has only its share
		{[]part{{3, false}, {2, true}}, 4, true},             // ... but it is done
		{[]part{{9, false}, {0, false}}, 4, false},           // the second may still match
		{[]part{{9, false}, {0, true}}, 4, true},             // the first takes the whole limit
		{[]part{{4, false}, {0, true}, {0, true}}, 4, false}, // the whole limit, exactly: more may follow
		{[]part{{5, false}, {0, true}, {0, true}}, 4, true},  // one more than the limit
		{[]part{{5, false}, {1, true}}, 4, true},             // 3 + 1, more than 3
		{[]part{{3, false}, {1, true}}, 4, false},            // 3 + 1, exactly 3
	} {
		found := map[int32]*hits{}
		for i, p := range c.parts {
			found[int32(i)] = &hits{matched: p.matched, done: p.done}
		}
		if got := settled(found, c.limit); got != c.want {
			t.Errorf("settled(%+v, %d) = %v, want %v", c.parts, c.limit, got, c.want)
		}
	}
}

// TestRedisSideEffectsRefused: commands the flag policy lets through but
// that act on the server or other clients never run.
func TestRedisSideEffectsRefused(t *testing.T) {
	h := newHarness(t)
	sub := h.redis.NewSubscriber()
	sub.Subscribe("ch")
	defer sub.Close()
	for _, args := range [][]string{
		{"PUBLISH", "ch", "x"},
		{"spublish", "ch", "x"},
		{"EVAL_RO", "return redis.call('publish', 'ch', 'x')", "0"},
		{"EVALSHA_RO", "abc", "0"},
		{"FCALL_RO", "f", "0"},
		{"SCRIPT", "LOAD", "return 1"},
	} {
		h.mustFail(t, "redis_command", map[string]any{"connection": "cache", "args": args}, "lode mcp is read-only")
	}
	if n := len(sub.Messages()); n != 0 {
		t.Errorf("subscriber got %d messages", n)
	}
}

func TestFitReplyNested(t *testing.T) {
	inner := make([]any, 5000)
	for i := range inner {
		inner[i] = strings.Repeat("e", 100)
	}
	v, cut := fitReply([]any{[]any{"stream", inner}})
	if !cut {
		t.Fatal("a nested reply over the limit was not cut")
	}
	// The budget counts values; brackets and commas add a little.
	if n := jsonSize(v); n > maxResultBytes+maxResultBytes/16 {
		t.Errorf("trimmed reply is %d bytes, want about %d at most", n, maxResultBytes)
	}
	if got, cut := fitReply([]any{int64(1), "a", nil}); cut || len(got.([]any)) != 3 {
		t.Errorf("small reply = %#v, %v", got, cut)
	}
}

func TestWideRowFits(t *testing.T) {
	fields := make([]sqldb.Field, 100)
	row := make([]any, 100)
	for i := range fields {
		fields[i] = sqldb.Field{Name: fmt.Sprintf("c%d", i), Type: "TEXT"}
		row[i] = strings.Repeat("w", maxValueBytes)
	}
	out := queryResult(&sqldb.QueryResult{ResultSet: sqldb.ResultSet{Fields: fields, Rows: [][]any{row, row}}, RowsAffected: -1})
	if n := jsonSize(out.Rows); n > maxResultBytes+maxValueBytes || !out.Truncated || len(out.Rows) == 0 {
		t.Errorf("wide rows: %d rows, %d bytes, truncated %v", len(out.Rows), n, out.Truncated)
	}
}

// TestCacheRetriesDroppedSlot: a call that waited for an open whose slot
// was dropped (a changed secret) opens afresh instead of failing.
func TestCacheRetriesDroppedSlot(t *testing.T) {
	c := newCache[*closer]()
	ctx := context.Background()
	release := make(chan struct{})
	first := make(chan error, 1)
	go func() {
		_, err := c.get(ctx, "k", func(context.Context) (*closer, error) {
			<-release
			return &closer{}, nil
		})
		first <- err
	}()
	time.Sleep(10 * time.Millisecond)
	second := make(chan error, 1)
	var opened atomic.Int32
	go func() {
		_, err := c.get(ctx, "k", func(context.Context) (*closer, error) {
			opened.Add(1)
			return &closer{}, nil
		})
		second <- err
	}()
	time.Sleep(10 * time.Millisecond)
	c.drop(func(string) bool { return true })
	close(release)
	if err := <-first; err != nil {
		t.Errorf("first get = %v", err)
	}
	if err := <-second; err != nil {
		t.Errorf("second get = %v", err)
	}
	// The first get's open was dropped as stale, so it opened again; the
	// second reuses that one or opens its own, but never fails.
	if opened.Load() > 1 {
		t.Errorf("second get opened %d times, want at most 1", opened.Load())
	}
	c.close()
}

// TestListConnectionsOwnProblems: a served connection lists only its own
// entry's problems, not those of an invalid entry that shares its name,
// also when every entry's line is 0 (connections: is an alias).
func TestListConnectionsOwnProblems(t *testing.T) {
	cfg := config.Parse("c.yaml", []byte(`x-list: &list
  - name: db
    type: redis
    url: redis://localhost:6379
    mcp: true
  - name: db
    type: redis
    env: production
connections: *list
`))
	srv, err := New(Options{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{srv: srv, cs: connect(t, srv)}
	var out listConnectionsOut
	h.mustCall(t, "list_connections", nil, &out)
	if len(out.Connections) != 1 || !out.Connections[0].Valid || len(out.Connections[0].Problems) != 0 {
		t.Errorf("list = %+v, want db, valid, without the other entry's problems", out)
	}
}
