//go:build integration

package sqldb

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/aurelius15/lode/internal/config"
)

// TestIntegrationOrderIndex checks which seeded indexes OrderIndex reports
// as serving the Data view's order by a column (then the primary key).
func TestIntegrationOrderIndex(t *testing.T) {
	forEachEngine(t, func(t *testing.T, ctx context.Context, db *DB, e engine) {
		pg := e.typ == config.TypePostgres
		pkey := map[bool]string{true: "orders_pkey", false: "PRIMARY"}[pg]
		// orders_status_created_idx is (status, created_at): InnoDB cannot
		// read it in (status, id) order; Postgres sorts each status's rows
		// by id, cheap with the seed's 250 rows (runs of about 63).
		status := map[bool]string{true: "orders_status_created_idx", false: ""}[pg]
		for col, want := range map[string]string{
			"id":         pkey,
			"user_id":    "orders_user_id_idx", // InnoDB: (user_id, id); Postgres: runs of 2–3
			"status":     status,
			"created_at": "", // second part of orders_status_created_idx
			"total":      "",
			"missing":    "",
		} {
			got, err := db.OrderIndex(ctx, e.ns, "orders", col)
			if err != nil || got != want {
				t.Errorf("orders.%s: %q %v, want %q", col, got, err, want)
			}
		}
		for _, c := range [][2]string{
			{e.ns, "v_order_totals"}, // views have no indexes
			{e.ns, "events_log"},
			{e.ns, "lode_it_no_such_table"},
		} {
			if got, err := db.OrderIndex(ctx, c[0], c[1], "user_id"); err != nil || got != "" {
				t.Errorf("%s.%s: %q %v", c[0], c[1], got, err)
			}
		}
		if got, err := db.OrderIndex(ctx, e.ns, "Order Archive", "Order ID"); err != nil || got == "" {
			t.Errorf(`"Order Archive"."Order ID": %q %v`, got, err)
		}
		if pg {
			// No primary key: the order is the column alone.
			if got, err := db.OrderIndex(ctx, e.ns2, "events_parted", "day"); err != nil || got != "events_parted_day_idx" {
				t.Errorf("partitioned table: %q %v", got, err)
			}
		}
	})
}

// TestIntegrationOrderIndexKinds creates tables with indexes that cannot
// serve an order (partial, expression, hash, prefix, another operator
// class, collation or NULLS placement, invisible, mixed directions, a
// column followed by another than the key, large runs) next to ones that
// can.
func TestIntegrationOrderIndexKinds(t *testing.T) {
	forEachQueryEngine(t, func(t *testing.T, ctx context.Context, e engine) {
		db := openEngine(t, e, config.EnvDev)
		table := fmt.Sprintf("lode_it_order_%d", time.Now().UnixNano())
		exec := func(q string) {
			t.Helper()
			if _, err := db.db.ExecContext(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		var (
			want  map[string]bool
			other = map[string]map[string]bool{} // more tables: column → served
		)
		switch e.typ {
		case config.TypePostgres:
			q := "public." + table
			t.Cleanup(func() { _, _ = db.db.ExecContext(context.Background(), "DROP TABLE IF EXISTS "+q) })
			exec("CREATE TABLE " + q + " (id int PRIMARY KEY, a int, b text, c int, d int, e int, n int, g int, h int, u int NOT NULL)")
			exec("CREATE INDEX " + table + "_a ON " + q + " (a) WHERE a > 0")
			exec("CREATE INDEX " + table + "_b ON " + q + " (b text_pattern_ops)")
			exec("CREATE INDEX " + table + "_b_c ON " + q + ` (b COLLATE "C")`)
			exec("CREATE INDEX " + table + "_c ON " + q + " USING hash (c)")
			exec("CREATE INDEX " + table + "_d ON " + q + " ((d + 1))")
			exec("CREATE INDEX " + table + "_e ON " + q + " (e DESC, id DESC)")
			exec("CREATE INDEX " + table + "_n ON " + q + " (n NULLS FIRST)")
			exec("CREATE INDEX " + table + "_g ON " + q + " (g)")
			exec("CREATE INDEX " + table + "_h ON " + q + " (h)")
			exec("CREATE UNIQUE INDEX " + table + "_u ON " + q + " (u)")
			exec("INSERT INTO " + q + " (id, a, b, c, d, e, n, g, h, u) SELECT i, i, 'x', i, i, i, i, 1, i, i FROM generate_series(1, 3000) AS i")
			exec("ANALYZE " + q)
			want = map[string]bool{
				"id": true, "a": false, "b": false, "c": false, "d": false,
				"e": true,  // (e DESC, id DESC): read forwards or backwards
				"n": false, // NULLS FIRST ascending: not a plain ORDER BY n
				"g": false, // one value: a run of 3,000 rows
				"h": true,  // distinct values: runs of one row
				"u": true,  // unique and NOT NULL
			}
		default:
			invisible := "INVISIBLE"
			if e.typ == config.TypeMariaDB {
				invisible = "IGNORED"
			}
			name := func(s string) string { return quoteIdent(db.flavor, e.ns) + "." + s }
			q, mem, isam := name(table), name(table+"_mem"), name(table+"_isam")
			t.Cleanup(func() {
				_, _ = db.db.ExecContext(context.Background(), "DROP TABLE IF EXISTS "+q+", "+mem+", "+isam)
			})
			exec("CREATE TABLE " + q + ` (id int PRIMARY KEY, a int, b varchar(100), c int, e int, f int, g int,
    KEY a_hidden (a) ` + invisible + `, KEY b_prefix (b(10)), KEY ec (e, c), KEY e_desc (e DESC),
    KEY f_idx (f), KEY g_id (g DESC, id DESC)) ENGINE=InnoDB`)
			exec("CREATE TABLE " + mem + " (id int PRIMARY KEY, c int, KEY c_hash (c)) ENGINE=MEMORY")
			exec("CREATE TABLE " + isam + " (id int PRIMARY KEY, f int, KEY f_idx (f)) ENGINE=MyISAM")
			want = map[string]bool{
				"id": true, "a": false, "b": false, "c": false,
				"e": false, // (e, c, id) and (e DESC, id ASC)
				"f": true,  // InnoDB stores (f, id)
				"g": true,  // (g DESC, id DESC)
			}
			// MEMORY indexes are HASH, the primary key's too; MyISAM does
			// not append the primary key to (f).
			other[table+"_mem"] = map[string]bool{"id": false, "c": false}
			other[table+"_isam"] = map[string]bool{"id": true, "f": false}
		}
		other[table] = want
		for tb, cols := range other {
			for col, ok := range cols {
				got, err := db.OrderIndex(ctx, e.ns, tb, col)
				if err != nil || (got != "") != ok {
					t.Errorf("%s.%s: %q %v, want an index: %v", tb, col, got, err, ok)
				}
			}
		}
	})
}

// pageFrom reads every page from start on, checking that offsets add up.
func pageFrom(t *testing.T, ctx context.Context, db *DB, ns, table string, start PageCursor, size int) ([][]any, []Field, PageCursor) {
	t.Helper()
	var (
		rows   [][]any
		fields []Field
	)
	cur := start
	for range 100 {
		rs, next, err := db.Page(ctx, ns, table, cur, size)
		if err != nil {
			t.Fatalf("page after %+v: %v", cur, err)
		}
		if next.Order != start.Order {
			t.Fatalf("next cursor lost the order: %+v", next)
		}
		fields = rs.Fields
		rows = append(rows, rs.Rows...)
		if next.Offset != len(rows) {
			t.Fatalf("next offset %d, read %d rows", next.Offset, len(rows))
		}
		cur = next
		if next.Done {
			return rows, fields, cur
		}
	}
	t.Fatal("paging did not finish")
	return nil, nil, cur
}

// compareValues orders two non-NULL values of one column as the server
// sorts them: numbers (also DECIMAL text), times, then text.
func compareValues(a, b any) int {
	switch a := a.(type) {
	case int64:
		return cmpOrdered(a, b.(int64))
	case float64:
		return cmpOrdered(a, b.(float64))
	case time.Time:
		return a.Compare(b.(time.Time))
	case string:
		bs := b.(string)
		fa, errA := strconv.ParseFloat(a, 64)
		fb, errB := strconv.ParseFloat(bs, 64)
		if errA == nil && errB == nil {
			return cmpOrdered(fa, fb)
		}
		return cmpOrdered(a, bs)
	}
	panic(fmt.Sprintf("compareValues: %T", a))
}

func cmpOrdered[T int64 | float64 | string](a, b T) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// checkOrdered fails unless column col of rows is sorted in direction
// desc, with every NULL together at one end, and the key columns are
// distinct.
func checkOrdered(t *testing.T, rows [][]any, col int, desc bool, keys []int) {
	t.Helper()
	seen := map[string]bool{}
	var (
		nulls []int
		prev  any
	)
	for i, r := range rows {
		var k []any
		for _, c := range keys {
			k = append(k, r[c])
		}
		s := fmt.Sprint(k...)
		if seen[s] {
			t.Fatalf("row %d repeats key %s", i, s)
		}
		seen[s] = true
		v := r[col]
		if v == nil {
			nulls = append(nulls, i)
			continue
		}
		if prev != nil {
			c := compareValues(prev, v)
			if desc && c < 0 || !desc && c > 0 {
				t.Fatalf("rows before %d out of order: %v %v", i, prev, v)
			}
		}
		prev = v
	}
	if n := len(nulls); n > 0 && (nulls[n-1]-nulls[0] != n-1 || nulls[0] != 0 && nulls[n-1] != len(rows)-1) {
		t.Fatalf("NULLs not together at one end: rows %v", nulls)
	}
}

func TestIntegrationPageOrder(t *testing.T) {
	forEachEngine(t, func(t *testing.T, ctx context.Context, db *DB, e engine) {
		t.Run("primary key descending", func(t *testing.T) {
			rows, _, last := pageFrom(t, ctx, db, e.ns, "orders", PageCursor{Order: Order{Column: "id", Desc: true}}, 100)
			if len(rows) != 250 || !last.Keyset() {
				t.Fatalf("rows %d cursor %+v", len(rows), last)
			}
			for i, r := range rows {
				if r[0] != int64(250-i) {
					t.Fatalf("row %d id = %v", i, r[0])
				}
			}
		})
		t.Run("composite key descending", func(t *testing.T) {
			rows, _, last := pageFrom(t, ctx, db, e.ns, "order_items", PageCursor{Order: Order{Column: "order_id", Desc: true}}, 64)
			if len(rows) != 500 || !last.Keyset() {
				t.Fatalf("rows %d cursor %+v", len(rows), last)
			}
			for i := 1; i < len(rows); i++ {
				a := [2]int64{rows[i-1][0].(int64), toInt(rows[i-1][1])}
				b := [2]int64{rows[i][0].(int64), toInt(rows[i][1])}
				if a[0] < b[0] || a[0] == b[0] && a[1] <= b[1] {
					t.Fatalf("rows %d,%d out of order: %v %v", i-1, i, a, b)
				}
			}
		})
		t.Run("second key column", func(t *testing.T) {
			rows, _, last := pageFrom(t, ctx, db, e.ns, "order_items", PageCursor{Order: Order{Column: "line_no"}}, 64)
			if len(rows) != 500 || last.Keyset() || fmt.Sprint(last.KeyColumns) != "[line_no order_id]" {
				t.Fatalf("rows %d cursor %+v", len(rows), last)
			}
			checkOrdered(t, rows, 1, false, []int{0, 1})
		})
		t.Run("indexed column", func(t *testing.T) {
			rows, _, last := pageFrom(t, ctx, db, e.ns, "orders", PageCursor{Order: Order{Column: "user_id", Desc: true}}, 100)
			if len(rows) != 250 || last.Keyset() || fmt.Sprint(last.KeyColumns) != "[user_id id]" {
				t.Fatalf("rows %d cursor %+v", len(rows), last)
			}
			checkOrdered(t, rows, 1, true, []int{0})
		})
		t.Run("column without index", func(t *testing.T) {
			rows, _, _ := pageFrom(t, ctx, db, e.ns, "orders", PageCursor{Order: Order{Column: "created_at", Desc: true}}, 100)
			if len(rows) != 250 {
				t.Fatalf("rows %d", len(rows))
			}
			checkOrdered(t, rows, 4, true, []int{0})
		})
		t.Run("nullable column", func(t *testing.T) {
			for _, desc := range []bool{false, true} {
				rows, _, _ := pageFrom(t, ctx, db, e.ns, "orders", PageCursor{Order: Order{Column: "total", Desc: desc}}, 100)
				if len(rows) != 250 {
					t.Fatalf("rows %d", len(rows))
				}
				checkOrdered(t, rows, 3, desc, []int{0})
			}
		})
		t.Run("no primary key", func(t *testing.T) {
			rows, _, last := pageFrom(t, ctx, db, e.ns, "events_log", PageCursor{Order: Order{Column: "at", Desc: true}}, 100)
			if len(rows) != 230 || fmt.Sprint(last.KeyColumns) != "[at]" || !last.OffsetOnly {
				t.Fatalf("rows %d cursor %+v", len(rows), last)
			}
			checkOrdered(t, rows, 0, true, []int{0})
		})
		t.Run("quoted identifiers", func(t *testing.T) {
			rows, fields, _ := pageFrom(t, ctx, db, e.ns, "Order Archive", PageCursor{Order: Order{Column: "select", Desc: true}}, 2)
			if len(rows) != 3 || fields[1].Name != "select" {
				t.Fatalf("rows %d fields %+v", len(rows), fields)
			}
			checkOrdered(t, rows, 1, true, []int{0})
		})
		t.Run("view", func(t *testing.T) {
			rows, fields, _ := pageFrom(t, ctx, db, e.ns, "v_order_totals", PageCursor{Order: Order{Column: "orders", Desc: true}}, 50)
			if len(rows) != 120 || fields[2].Name != "orders" {
				t.Fatalf("rows %d fields %+v", len(rows), fields)
			}
			for i := 1; i < len(rows); i++ {
				if toInt(rows[i-1][2]) < toInt(rows[i][2]) {
					t.Fatalf("rows %d,%d out of order", i-1, i)
				}
			}
		})
		if e.typ != config.TypePostgres {
			t.Run("OffsetOnly key", func(t *testing.T) {
				rows, _, last := pageFrom(t, ctx, db, e.ns2, "keyset_decimal", PageCursor{Order: Order{Column: "amount", Desc: true}}, 25)
				if len(rows) != 120 || !last.OffsetOnly {
					t.Fatalf("rows %d cursor %+v", len(rows), last)
				}
				checkOrdered(t, rows, 0, true, []int{0})
			})
		}
		t.Run("unknown column", func(t *testing.T) {
			if _, _, err := db.Page(ctx, e.ns, "orders", PageCursor{Order: Order{Column: "lode_it_missing"}}, 10); err == nil {
				t.Fatal("ordering by a missing column should fail")
			}
		})
	})
}
