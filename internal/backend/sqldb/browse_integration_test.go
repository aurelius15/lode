//go:build integration

package sqldb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

// engine is one SQL service of testdata/docker-compose.yml, seeded by
// testdata/seed (make seed).
type engine struct {
	typ config.Type
	url string
	// ns is the URL's namespace, ns2 the second seeded one, sys a system
	// namespace.
	ns, ns2, sys string
}

var engines = []engine{
	{config.TypePostgres, "postgres://lode@localhost:15432/lode?sslmode=disable", "public", "analytics", "pg_catalog"},
	{config.TypeMySQL, "mysql://root@localhost:13306/lode", "lode", "lode_analytics", "mysql"},
	{config.TypeMariaDB, "mariadb://root@localhost:13307/lode", "lode", "lode_analytics", "mysql"},
}

// forEachEngine runs fn against every seeded engine.
func forEachEngine(t *testing.T, fn func(t *testing.T, ctx context.Context, db *DB, e engine)) {
	t.Helper()
	pw := os.Getenv("LODE_TEST_PASSWORD")
	if pw == "" {
		t.Skip("LODE_TEST_PASSWORD not set (run via make it)")
	}
	for _, e := range engines {
		t.Run(string(e.typ), func(t *testing.T) {
			c := &config.Connection{Name: "it", Type: e.typ, URL: e.url, Env: config.EnvProd, Valid: true}
			db, err := Open(c, secret.New(pw), 5*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			t.Cleanup(cancel)
			tables, err := db.Tables(ctx, e.ns)
			if err != nil {
				t.Fatal(err)
			}
			if findTable(tables, e.ns, "wide_table") == nil {
				t.Fatal("seed data missing: run make seed")
			}
			fn(t, ctx, db, e)
		})
	}
}

func findTable(ts []Table, ns, name string) *Table {
	for i := range ts {
		if ts[i].Namespace == ns && ts[i].Name == name {
			return &ts[i]
		}
	}
	return nil
}

func TestIntegrationNamespaces(t *testing.T) {
	forEachEngine(t, func(t *testing.T, ctx context.Context, db *DB, e engine) {
		if got := db.DefaultNamespace(); got != e.ns {
			t.Errorf("DefaultNamespace = %q, want %q", got, e.ns)
		}
		user, err := db.Namespaces(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(user, e.ns) || !slices.Contains(user, e.ns2) || slices.Contains(user, e.sys) {
			t.Errorf("user namespaces = %v", user)
		}
		if !slices.IsSorted(user) {
			t.Errorf("namespaces not sorted: %v", user)
		}
		all, err := db.Namespaces(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(all, e.sys) || len(all) <= len(user) {
			t.Errorf("with system: %v", all)
		}
	})
}

func TestIntegrationTables(t *testing.T) {
	forEachEngine(t, func(t *testing.T, ctx context.Context, db *DB, e engine) {
		ts, err := db.Tables(ctx, e.ns)
		if err != nil {
			t.Fatal(err)
		}
		for name, kind := range map[string]string{
			"users": KindTable, "orders": KindTable, "order_items": KindTable, "events_log": KindTable,
			"wide_table": KindTable, "Order Archive": KindTable, "v_order_totals": KindView,
		} {
			tb := findTable(ts, e.ns, name)
			if tb == nil {
				t.Errorf("%s missing", name)
				continue
			}
			if tb.Kind != kind {
				t.Errorf("%s kind = %q, want %q", name, tb.Kind, kind)
			}
		}
		if v := findTable(ts, e.ns, "v_order_totals"); v != nil && (v.Rows != -1 || v.Size != -1) {
			t.Errorf("view rows/size = %d/%d, want unknown", v.Rows, v.Size)
		}
		if o := findTable(ts, e.ns, "orders"); o != nil && (o.Rows < 100 || o.Rows > 1000 || o.Size <= 0) {
			t.Errorf("orders rows≈%d size %d", o.Rows, o.Size)
		}
		for _, tb := range ts {
			if tb.Namespace != e.ns {
				t.Errorf("table from another namespace: %+v", tb)
			}
		}

		all, err := db.Tables(ctx, AllNamespaces)
		if err != nil {
			t.Fatal(err)
		}
		if findTable(all, e.ns, "orders") == nil || findTable(all, e.ns2, "sessions") == nil {
			t.Errorf("* lacks seeded tables")
		}
		for _, tb := range all {
			if tb.Namespace == e.sys {
				t.Fatalf("* includes system namespace: %+v", tb)
			}
		}

		sys, err := db.Tables(ctx, e.sys)
		if err != nil || len(sys) == 0 {
			t.Errorf("system namespace tables: %d, %v", len(sys), err)
		}
	})
}

func TestIntegrationDescribe(t *testing.T) {
	forEachEngine(t, func(t *testing.T, ctx context.Context, db *DB, e engine) {
		det, err := db.Describe(ctx, e.ns, "orders")
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		cols := map[string]Column{}
		for _, c := range det.Columns {
			names = append(names, c.Name)
			cols[c.Name] = c
		}
		if strings.Join(names, ",") != "id,user_id,status,total,created_at,meta" {
			t.Errorf("columns = %v", names)
		}
		if k := strings.Join(cols["id"].Key, " "); k != "PK" {
			t.Errorf("id key = %q", k)
		}
		if k := strings.Join(cols["user_id"].Key, " "); k != "fk ix" {
			t.Errorf("user_id key = %q", k)
		}
		if cols["user_id"].Nullable || !cols["total"].Nullable {
			t.Errorf("nullability: user_id %v total %v", cols["user_id"].Nullable, cols["total"].Nullable)
		}
		if !strings.Contains(cols["status"].Default, "'pending'") || cols["total"].Default != "" {
			t.Errorf("defaults: status %q total %q", cols["status"].Default, cols["total"].Default)
		}
		if cols["created_at"].Default == "" {
			t.Error("created_at has no default")
		}
		if e.typ == config.TypePostgres && cols["id"].Extra != "identity always" {
			t.Errorf("id extra = %q", cols["id"].Extra)
		}
		if e.typ != config.TypePostgres && cols["id"].Extra != "auto_increment" {
			t.Errorf("id extra = %q", cols["id"].Extra)
		}

		if len(det.Indexes) < 3 || !det.Indexes[0].Primary || strings.Join(det.Indexes[0].Columns, ",") != "id" {
			t.Fatalf("indexes = %+v", det.Indexes)
		}
		var composite *Index
		for i := range det.Indexes {
			if det.Indexes[i].Name == "orders_status_created_idx" {
				composite = &det.Indexes[i]
			}
		}
		if composite == nil || strings.Join(composite.Columns, ",") != "status,created_at" || composite.Unique || composite.Method != "btree" {
			t.Errorf("composite index = %+v", composite)
		}

		if len(det.ForeignKeys) != 1 {
			t.Fatalf("foreign keys = %+v", det.ForeignKeys)
		}
		fk := det.ForeignKeys[0]
		if fk.RefNamespace != e.ns || fk.RefTable != "users" || strings.Join(fk.Columns, ",") != "user_id" || strings.Join(fk.RefColumns, ",") != "id" {
			t.Errorf("fk = %+v", fk)
		}
		if len(det.ReferencedBy) != 1 || det.ReferencedBy[0].Table != "order_items" || strings.Join(det.ReferencedBy[0].Columns, ",") != "order_id" {
			t.Errorf("referenced by = %+v", det.ReferencedBy)
		}
		if det.Size <= 0 || det.Kind != KindTable {
			t.Errorf("size %d kind %q", det.Size, det.Kind)
		}

		users, err := db.Describe(ctx, e.ns, "users")
		if err != nil {
			t.Fatal(err)
		}
		var refs []string
		for _, r := range users.ReferencedBy {
			refs = append(refs, r.Namespace+"."+r.Table)
		}
		slices.Sort(refs)
		if want := []string{e.ns2 + ".sessions", e.ns + ".orders"}; !slices.Equal(refs, sortedCopy(want)) {
			t.Errorf("users referenced by %v, want %v", refs, want)
		}
		for _, c := range users.Columns {
			if c.Name == "email" && strings.Join(c.Key, " ") != "uq" {
				t.Errorf("email key = %v", c.Key)
			}
		}

		items, err := db.Describe(ctx, e.ns, "order_items")
		if err != nil {
			t.Fatal(err)
		}
		if items.Indexes[0].Name == "" || strings.Join(items.Indexes[0].Columns, ",") != "order_id,line_no" {
			t.Errorf("composite primary key = %+v", items.Indexes[0])
		}

		view, err := db.Describe(ctx, e.ns, "v_order_totals")
		if err != nil {
			t.Fatal(err)
		}
		if view.Kind != KindView || len(view.Columns) != 4 || len(view.Indexes) != 0 {
			t.Errorf("view = %+v", view)
		}

		if _, err := db.Describe(ctx, e.ns, "no_such_table"); !errors.Is(err, ErrNotFound) {
			t.Errorf("missing table: %v", err)
		}
		if _, err := db.Describe(ctx, e.ns, "Order Archive"); err != nil {
			t.Errorf("quoted name: %v", err)
		}
	})
}

func sortedCopy(s []string) []string {
	out := slices.Clone(s)
	slices.Sort(out)
	return out
}

func TestIntegrationDDL(t *testing.T) {
	forEachEngine(t, func(t *testing.T, ctx context.Context, db *DB, e engine) {
		ddl, err := db.DDL(ctx, e.ns, "orders")
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("DDL:\n%s", ddl.SQL)
		for _, want := range []string{"CREATE TABLE", "orders_user_id_fkey", "REFERENCES", "orders_status_created_idx"} {
			if !strings.Contains(ddl.SQL, want) {
				t.Errorf("DDL lacks %q:\n%s", want, ddl.SQL)
			}
		}
		pg := e.typ == config.TypePostgres
		if ddl.Reconstructed != pg {
			t.Errorf("reconstructed = %v", ddl.Reconstructed)
		}
		if pg {
			for _, want := range []string{"-- Reconstructed by lode", "GENERATED ALWAYS AS IDENTITY", "CONSTRAINT orders_pkey PRIMARY KEY (id)", "CREATE INDEX orders_user_id_idx"} {
				if !strings.Contains(ddl.SQL, want) {
					t.Errorf("DDL lacks %q:\n%s", want, ddl.SQL)
				}
			}
		}

		view, err := db.DDL(ctx, e.ns, "v_order_totals")
		if err != nil || !strings.Contains(strings.ToUpper(view.SQL), "VIEW") {
			t.Errorf("view DDL: %v\n%s", err, view.SQL)
		}
		odd, err := db.DDL(ctx, e.ns, "Order Archive")
		if err != nil || !strings.Contains(odd.SQL, "Order ID") {
			t.Errorf("quoted DDL: %v\n%s", err, odd.SQL)
		}
		if _, err := db.DDL(ctx, e.ns, "no_such_table"); !errors.Is(err, ErrNotFound) {
			t.Errorf("missing table: %v", err)
		}
		if pg {
			ft, err := db.DDL(ctx, e.ns2, "remote_orders")
			want := "CREATE FOREIGN TABLE analytics.remote_orders (\n    id bigint NOT NULL,\n    status text\n) SERVER lode_loopback OPTIONS (schema_name 'public', table_name 'orders');"
			if err != nil || !strings.Contains(ft.SQL, want) {
				t.Errorf("foreign table DDL: %v\n%s", err, ft.SQL)
			}
			mv, err := db.DDL(ctx, e.ns2, "mv_status_counts")
			if err != nil || !strings.Contains(mv.SQL, "CREATE MATERIALIZED VIEW analytics.mv_status_counts AS") {
				t.Errorf("matview DDL: %v\n%s", err, mv.SQL)
			}
			// Regression (M2 follow-up): PARTITION OF, INHERITS, UNLOGGED,
			// COLLATE.
			for table, wants := range map[string][]string{
				"events_parted": {
					`note text COLLATE pg_catalog."C"`, ") PARTITION BY RANGE (day);",
					"CREATE INDEX events_parted_day_idx ON ONLY analytics.events_parted",
				},
				"events_parted_2026_01": {
					"CREATE TABLE analytics.events_parted_2026_01 PARTITION OF analytics.events_parted FOR VALUES FROM ('2026-01-01') TO ('2026-02-01');",
				},
				"events_parted_rest": {
					"CREATE TABLE analytics.events_parted_rest PARTITION OF analytics.events_parted DEFAULT;",
				},
				"cache_entries": {
					"CREATE UNLOGGED TABLE analytics.cache_entries (", `key text COLLATE pg_catalog."C" NOT NULL`,
				},
				"special_items": {
					"CREATE TABLE analytics.special_items (\n    discount numeric(5,2)\n) INHERITS (analytics.base_items);",
				},
			} {
				ddl, err := db.DDL(ctx, e.ns2, table)
				if err != nil {
					t.Errorf("%s: %v", table, err)
					continue
				}
				for _, want := range wants {
					if !strings.Contains(ddl.SQL, want) {
						t.Errorf("%s DDL lacks %q:\n%s", table, want, ddl.SQL)
					}
				}
				if strings.Contains(ddl.SQL, "CREATE INDEX events_parted_2026_01") {
					t.Errorf("%s DDL repeats the parent's index:\n%s", table, ddl.SQL)
				}
			}
		}
	})
}

// pageAll reads every page of a table and returns the rows and page sizes.
func pageAll(t *testing.T, ctx context.Context, db *DB, ns, table string, size int) ([][]any, []int, []Field, PageCursor) {
	t.Helper()
	var (
		rows   [][]any
		sizes  []int
		fields []Field
		cur    PageCursor
	)
	for range 50 {
		rs, next, err := db.Page(ctx, ns, table, cur, size)
		if err != nil {
			t.Fatalf("page after %+v: %v", cur, err)
		}
		fields = rs.Fields
		rows = append(rows, rs.Rows...)
		sizes = append(sizes, len(rs.Rows))
		if next.Offset != len(rows) {
			t.Fatalf("next offset %d, read %d rows", next.Offset, len(rows))
		}
		cur = next
		if next.Done {
			return rows, sizes, fields, cur
		}
	}
	t.Fatal("paging did not finish")
	return nil, nil, nil, cur
}

func TestIntegrationPage(t *testing.T) {
	forEachEngine(t, func(t *testing.T, ctx context.Context, db *DB, e engine) {
		t.Run("keyset", func(t *testing.T) {
			rows, sizes, fields, last := pageAll(t, ctx, db, e.ns, "orders", 100)
			if fmt.Sprint(sizes) != "[100 100 50]" {
				t.Errorf("page sizes = %v", sizes)
			}
			if !last.Keyset() || strings.Join(last.KeyColumns, ",") != "id" {
				t.Errorf("cursor = %+v", last)
			}
			if fields[0].Name != "id" {
				t.Fatalf("fields = %+v", fields)
			}
			for i, r := range rows {
				if r[0] != int64(i+1) {
					t.Fatalf("row %d id = %v (%T)", i, r[0], r[0])
				}
			}
		})
		t.Run("composite key", func(t *testing.T) {
			rows, sizes, _, last := pageAll(t, ctx, db, e.ns, "order_items", 64)
			if len(rows) != 500 || len(sizes) != 8 || strings.Join(last.KeyColumns, ",") != "order_id,line_no" {
				t.Fatalf("rows %d sizes %v cursor %+v", len(rows), sizes, last)
			}
			for i := 1; i < len(rows); i++ {
				a := [2]int64{rows[i-1][0].(int64), toInt(rows[i-1][1])}
				b := [2]int64{rows[i][0].(int64), toInt(rows[i][1])}
				if a[0] > b[0] || a[0] == b[0] && a[1] >= b[1] {
					t.Fatalf("rows %d,%d out of order: %v %v", i-1, i, a, b)
				}
			}
		})
		t.Run("binary or uuid key", func(t *testing.T) {
			rows, _, _, _ := pageAll(t, ctx, db, e.ns2, "sessions", 40)
			seen := map[string]bool{}
			for _, r := range rows {
				seen[fmt.Sprint(r[0])] = true
			}
			if len(rows) != 150 || len(seen) != 150 {
				t.Errorf("rows %d distinct %d", len(rows), len(seen))
			}
		})
		t.Run("key columns only", func(t *testing.T) {
			// On Postgres daily_stats has PRIMARY KEY (day) INCLUDE (orders).
			rows, _, _, last := pageAll(t, ctx, db, e.ns2, "daily_stats", 25)
			if len(rows) != 60 || strings.Join(last.KeyColumns, ",") != "day" {
				t.Errorf("rows %d cursor %+v", len(rows), last)
			}
		})
		if e.typ != config.TypePostgres {
			// Regression (M2 follow-up): keyset pages over DECIMAL / ENUM /
			// SET keys skipped or repeated rows.
			for table, total := range map[string]int{"keyset_decimal": 120, "keyset_enum": 150} {
				t.Run(table, func(t *testing.T) {
					rows, _, fields, last := pageAll(t, ctx, db, e.ns2, table, 25)
					if !last.OffsetOnly || last.Keyset() || len(last.KeyColumns) == 0 {
						t.Errorf("cursor = %+v", last)
					}
					seen := map[string]bool{}
					for _, r := range rows {
						seen[fmt.Sprint(r[:len(last.KeyColumns)])] = true
					}
					if len(rows) != total || len(seen) != total {
						t.Errorf("rows %d distinct %d, want %d (fields %v)", len(rows), len(seen), total, fields)
					}
				})
			}
		}
		t.Run("offset without primary key", func(t *testing.T) {
			rows, sizes, _, last := pageAll(t, ctx, db, e.ns, "events_log", 100)
			if fmt.Sprint(sizes) != "[100 100 30]" || last.Keyset() || len(rows) != 230 {
				t.Errorf("sizes %v cursor %+v", sizes, last)
			}
		})
		t.Run("quoted identifiers", func(t *testing.T) {
			rows, sizes, fields, last := pageAll(t, ctx, db, e.ns, "Order Archive", 2)
			if len(rows) != 3 || fmt.Sprint(sizes) != "[2 1]" || strings.Join(last.KeyColumns, ",") != "Order ID" {
				t.Errorf("rows %d sizes %v cursor %+v", len(rows), sizes, last)
			}
			if fields[1].Name != "select" || rows[2][1] != `it's "quoted"` || rows[1][1] != nil {
				t.Errorf("values = %v", rows)
			}
		})
		t.Run("wide table", func(t *testing.T) {
			rs, next, err := db.Page(ctx, e.ns, "wide_table", PageCursor{}, 100)
			if err != nil {
				t.Fatal(err)
			}
			if len(rs.Fields) != 50 || len(rs.Rows) != 40 || !next.Done {
				t.Errorf("fields %d rows %d done %v", len(rs.Fields), len(rs.Rows), next.Done)
			}
		})
		t.Run("view", func(t *testing.T) {
			rs, next, err := db.Page(ctx, e.ns, "v_order_totals", PageCursor{}, 50)
			if err != nil {
				t.Fatal(err)
			}
			if len(rs.Rows) != 50 || next.Done || next.Keyset() {
				t.Errorf("rows %d next %+v", len(rs.Rows), next)
			}
		})
	})
}

func toInt(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case string:
		var i int64
		_, _ = fmt.Sscan(n, &i)
		return i
	}
	return -1
}

// TestIntegrationValues checks the value types the Data view renders.
func TestIntegrationValues(t *testing.T) {
	forEachEngine(t, func(t *testing.T, ctx context.Context, db *DB, e engine) {
		rs, _, err := db.Page(ctx, e.ns, "users", PageCursor{}, 8)
		if err != nil {
			t.Fatal(err)
		}
		col := func(name string) int {
			i := fieldIndex(rs.Fields, name)
			if i < 0 {
				t.Fatalf("no column %q in %+v", name, rs.Fields)
			}
			return i
		}
		row := func(id int) []any { return rs.Rows[id-1] }

		if v := row(7)[col("name")]; v != nil {
			t.Errorf("NULL name = %#v", v)
		}
		if v, ok := row(1)[col("name")].(string); !ok || v != "User 1" {
			t.Errorf("name = %#v", row(1)[col("name")])
		}
		if v, ok := row(1)[col("profile")].(string); !ok || !strings.Contains(v, `"plan"`) {
			t.Errorf("json = %#v (%s)", row(1)[col("profile")], rs.Fields[col("profile")].Type)
		}
		if v, ok := row(4)[col("avatar")].([]byte); !ok || len(v) != 16 {
			t.Errorf("binary = %#v (%s)", row(4)[col("avatar")], rs.Fields[col("avatar")].Type)
		}
		if v, ok := row(1)[col("avatar")].([]byte); !ok || string(v) != "avatar-1" {
			t.Errorf("text in binary column = %#v", row(1)[col("avatar")])
		}
		created := row(1)[col("created_at")]
		if e.typ == config.TypePostgres {
			ts, ok := created.(time.Time)
			if !ok || !ts.Equal(time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)) {
				t.Errorf("timestamptz = %#v", created)
			}
			if _, ok := row(1)[col("is_active")].(bool); !ok {
				t.Errorf("boolean = %#v", row(1)[col("is_active")])
			}
		} else if s, ok := created.(string); !ok || !strings.HasPrefix(s, "2026-01-01 01:00:00") {
			t.Errorf("datetime = %#v", created)
		}
	})
}
