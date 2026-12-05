package sqldb

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
)

func TestQuoteIdent(t *testing.T) {
	cases := []struct {
		f    Flavor
		in   string
		want string
	}{
		{Postgres, "orders", `"orders"`},
		{Postgres, `Order "Archive"`, `"Order ""Archive"""`},
		{Postgres, `x"; DROP TABLE users; --`, `"x""; DROP TABLE users; --"`},
		{MySQL, "orders", "`orders`"},
		{MySQL, "a`b", "`a``b`"},
		{MariaDB, "x`; DROP TABLE users; --", "`x``; DROP TABLE users; --`"},
	}
	for _, c := range cases {
		if got := quoteIdent(c.f, c.in); got != c.want {
			t.Errorf("quoteIdent(%s, %q) = %s, want %s", c.f, c.in, got, c.want)
		}
	}
}

func TestPageQueryPostgres(t *testing.T) {
	q, args := pageQuery(Postgres, "public", "orders", PageCursor{}, 101)
	if q != `SELECT * FROM "public"."orders" LIMIT 101` || args != nil {
		t.Errorf("first OFFSET page: %s %v", q, args)
	}
	q, _ = pageQuery(Postgres, "public", "events", PageCursor{Offset: 200}, 101)
	if q != `SELECT * FROM "public"."events" LIMIT 101 OFFSET 200` {
		t.Errorf("OFFSET page: %s", q)
	}
	q, args = pageQuery(Postgres, "public", "orders", PageCursor{KeyColumns: []string{"id"}}, 101)
	if q != `SELECT * FROM "public"."orders" ORDER BY "id" LIMIT 101` || args != nil {
		t.Errorf("first keyset page: %s %v", q, args)
	}
	cur := PageCursor{KeyColumns: []string{"order_id", "line no"}, After: []any{int64(7), int64(2)}, Offset: 100}
	q, args = pageQuery(Postgres, "public", "order_items", cur, 101)
	want := `SELECT * FROM "public"."order_items" WHERE ("order_id", "line no") > ($1, $2) ORDER BY "order_id", "line no" LIMIT 101`
	if q != want || fmt.Sprint(args) != "[7 2]" {
		t.Errorf("keyset page:\n got %s %v\nwant %s", q, args, want)
	}
}

func TestPageQueryMySQL(t *testing.T) {
	cur := PageCursor{KeyColumns: []string{"a", "b", "c"}, After: []any{1, "x", 3}}
	q, args := pageQuery(MySQL, "lode", "t", cur, 51)
	want := "SELECT * FROM `lode`.`t` WHERE ((`a` > ?) OR (`a` = ? AND `b` > ?) OR (`a` = ? AND `b` = ? AND `c` > ?)) ORDER BY `a`, `b`, `c` LIMIT 51"
	if q != want {
		t.Errorf("got  %s\nwant %s", q, want)
	}
	if fmt.Sprint(args) != "[1 1 x 1 x 3]" {
		t.Errorf("args = %v", args)
	}
	if got := strings.Count(q, "?"); got != len(args) {
		t.Errorf("%d placeholders for %d args", got, len(args))
	}
	q, args = pageQuery(MariaDB, "lode", "events_log", PageCursor{Offset: 100}, 101)
	if q != "SELECT * FROM `lode`.`events_log` LIMIT 101 OFFSET 100" || args != nil {
		t.Errorf("OFFSET page: %s %v", q, args)
	}
}

func TestOrderKeys(t *testing.T) {
	cases := []struct {
		pk         []string
		pkOffset   bool
		order      Order
		want       string
		offsetOnly bool
	}{
		{[]string{"id"}, false, Order{}, "id", false},
		{nil, false, Order{}, "", false},
		{[]string{"amount"}, true, Order{}, "amount", true},
		{[]string{"id"}, false, Order{Column: "id", Desc: true}, "id", false},
		{[]string{"order_id", "line_no"}, false, Order{Column: "order_id"}, "order_id,line_no", false},
		{[]string{"amount"}, true, Order{Column: "amount", Desc: true}, "amount", true},
		{[]string{"id"}, false, Order{Column: "created_at"}, "created_at,id", true},
		{[]string{"order_id", "line_no"}, false, Order{Column: "line_no"}, "line_no,order_id", true},
		{nil, false, Order{Column: "level", Desc: true}, "level", true},
	}
	for _, c := range cases {
		keys, offsetOnly := OrderKeys(c.pk, c.pkOffset, c.order)
		if strings.Join(keys, ",") != c.want || offsetOnly != c.offsetOnly {
			t.Errorf("OrderKeys(%v, %v, %+v) = %v %v, want %s %v", c.pk, c.pkOffset, c.order, keys, offsetOnly, c.want, c.offsetOnly)
		}
	}
	if !(Order{}).IsZero() || (Order{Column: "id"}).IsZero() {
		t.Error("IsZero")
	}
}

func TestPageQueryOrder(t *testing.T) {
	desc := Order{Column: "id", Desc: true}
	q, args := pageQuery(Postgres, "public", "orders", PageCursor{Order: desc, KeyColumns: []string{"id"}}, 101)
	if q != `SELECT * FROM "public"."orders" ORDER BY "id" DESC LIMIT 101` || args != nil {
		t.Errorf("first descending keyset page: %s %v", q, args)
	}
	cur := PageCursor{Order: Order{Column: "order_id", Desc: true}, KeyColumns: []string{"order_id", "line_no"}, After: []any{int64(7), int64(2)}, Offset: 100}
	q, args = pageQuery(Postgres, "public", "order_items", cur, 101)
	want := `SELECT * FROM "public"."order_items" WHERE ("order_id", "line_no") < ($1, $2) ORDER BY "order_id" DESC, "line_no" DESC LIMIT 101`
	if q != want || fmt.Sprint(args) != "[7 2]" {
		t.Errorf("descending keyset page:\n got %s %v\nwant %s", q, args, want)
	}
	cur = PageCursor{Order: Order{Column: "a", Desc: true}, KeyColumns: []string{"a", "b"}, After: []any{1, "x"}}
	q, args = pageQuery(MySQL, "lode", "t", cur, 51)
	want = "SELECT * FROM `lode`.`t` WHERE ((`a` < ?) OR (`a` = ? AND `b` < ?)) ORDER BY `a` DESC, `b` DESC LIMIT 51"
	if q != want || fmt.Sprint(args) != "[1 1 x]" {
		t.Errorf("MySQL descending keyset page:\n got %s %v\nwant %s", q, args, want)
	}
	// Any other column pages with OFFSET, the key breaking ties in the
	// same direction.
	cur = PageCursor{Order: Order{Column: "created at", Desc: true}, KeyColumns: []string{"created at", "id"}, OffsetOnly: true, After: []any{"x", 1}, Offset: 200}
	q, args = pageQuery(Postgres, "public", "orders", cur, 101)
	if q != `SELECT * FROM "public"."orders" ORDER BY "created at" DESC, "id" DESC LIMIT 101 OFFSET 200` || args != nil {
		t.Errorf("ordered OFFSET page: %s %v", q, args)
	}
	cur = PageCursor{Order: Order{Column: "level"}, KeyColumns: []string{"level"}, OffsetOnly: true}
	q, _ = pageQuery(MariaDB, "lode", "events_log", cur, 101)
	if q != "SELECT * FROM `lode`.`events_log` ORDER BY `level` LIMIT 101" {
		t.Errorf("first ordered page without a key: %s", q)
	}
	if !(PageCursor{Order: desc}).first() {
		t.Error("a cursor with only an order is the first page")
	}
}

func TestServingIndex(t *testing.T) {
	part := func(index, col string, desc bool) indexPart {
		return indexPart{index: index, primary: index == "PRIMARY", column: col, desc: desc}
	}
	parts := []indexPart{
		part("PRIMARY", "id", false),
		part("ix_user", "user_id", false),
		part("ix_status", "status", false), part("ix_status", "created_at", false),
		part("ix_e", "e", true),
		part("ix_g", "g", true), part("ix_g", "id", true),
		part("ix_expr", "", false),
		part("ix_h", "h", false), part("ix_h", "", false),
	}
	cases := []struct {
		keys     []string
		appendPK bool
		want     string
	}{
		{[]string{"id"}, true, "PRIMARY"},
		{[]string{"id"}, false, "PRIMARY"},
		{[]string{"user_id", "id"}, true, "ix_user"}, // InnoDB: (user_id, id)
		{[]string{"user_id", "id"}, false, ""},       // Postgres, MyISAM
		{[]string{"status", "id"}, true, ""},         // (status, created_at, id)
		{[]string{"e", "id"}, true, ""},              // (e DESC, id ASC): no one direction
		{[]string{"g", "id"}, true, "ix_g"},          // the key is in the index already
		{[]string{"g", "id"}, false, "ix_g"},         // both descending: read backwards
		{[]string{"h", "id"}, true, ""},              // expression part
		{[]string{"status", "created_at"}, false, "ix_status"},
		{[]string{"total", "id"}, true, ""},
		{nil, true, ""},
	}
	for _, c := range cases {
		if got := servingIndex(parts, c.keys, c.appendPK); got != c.want {
			t.Errorf("servingIndex(%v, appendPK %v) = %q, want %q", c.keys, c.appendPK, got, c.want)
		}
	}
	if got := servingIndex(parts[1:2], []string{"user_id", "id"}, true); got != "" {
		t.Errorf("without a primary key nothing is appended: %q", got)
	}
	parts[1].unique = true
	if name, unique := leadingIndex(parts, "user_id"); name != "ix_user" || !unique {
		t.Errorf("leadingIndex(user_id) = %q %v", name, unique)
	}
	if name, _ := leadingIndex(parts, "created_at"); name != "" {
		t.Errorf("leadingIndex(created_at) = %q, a second part does not lead", name)
	}
}

func TestPgLargestRun(t *testing.T) {
	f := func(v float64) sql.NullFloat64 { return sql.NullFloat64{Float64: v, Valid: true} }
	var unknown sql.NullFloat64
	cases := []struct {
		name                  string
		rows                  float64
		distinct, nulls, freq sql.NullFloat64
		want                  float64
		ok                    bool
	}{
		{"never analysed", 1000, unknown, unknown, unknown, 0, false},
		{"distinct unknown", 1000, f(0), f(0), unknown, 0, false},
		{"unique", 1e6, f(-1), f(0), unknown, 1, true},
		{"half distinct", 1e6, f(-0.5), f(0), unknown, 2, true},
		{"four values", 1.2e6, f(4), f(0), f(0.4), 480000, true},
		{"many values", 1e6, f(5000), f(0), unknown, 200, true},
		{"many NULLs", 1e6, f(-0.9), f(0.1), unknown, 100000, true},
		{"rows unknown", -1, f(4), f(0), unknown, 0, false},
	}
	for _, c := range cases {
		got, ok := pgLargestRun(c.rows, c.distinct, c.nulls, c.freq)
		if ok != c.ok || ok && (got < c.want*0.999 || got > c.want*1.001) {
			t.Errorf("%s: %v %v, want %v %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestPlaceholders(t *testing.T) {
	if got := placeholders(Postgres, 3); got != "$1, $2, $3" {
		t.Errorf("postgres: %s", got)
	}
	if got := placeholders(MySQL, 2); got != "?, ?" {
		t.Errorf("mysql: %s", got)
	}
}

func TestKeyValues(t *testing.T) {
	fields := []Field{{Name: "ID"}, {Name: "name"}, {Name: "line"}}
	row := []any{int64(1), "x", int64(3)}
	vals, ok := keyValues(fields, row, []string{"line", "id"})
	if !ok || fmt.Sprint(vals) != "[3 1]" {
		t.Errorf("vals = %v ok = %v", vals, ok)
	}
	if _, ok := keyValues(fields, row, []string{"missing"}); ok {
		t.Error("missing key column should fail")
	}
}

func TestPageCursor(t *testing.T) {
	var c PageCursor
	if !c.first() || c.Keyset() {
		t.Fatal("zero cursor is the first page")
	}
	if (PageCursor{Offset: 100}).first() || (PageCursor{After: []any{1}}).first() {
		t.Fatal("cursors with a position are not first")
	}
	if !(PageCursor{KeyColumns: []string{"id"}}).Keyset() {
		t.Fatal("cursor with key columns is keyset")
	}
	if (PageCursor{KeyColumns: []string{"id"}, OffsetOnly: true}).Keyset() {
		t.Fatal("OffsetOnly cursor is not keyset")
	}
}

// Regression (M2 follow-up): MySQL compares DECIMAL keys as doubles and
// ENUM / SET keys as strings while ORDER BY sorts them exactly / by index,
// so keyset pages could skip or repeat rows. Such keys order OFFSET pages.
func TestPageQueryOffsetOnlyKey(t *testing.T) {
	cur := PageCursor{KeyColumns: []string{"amount", "kind"}, OffsetOnly: true, After: []any{"1.5", "b"}, Offset: 100}
	q, args := pageQuery(MySQL, "lode", "t", cur, 101)
	if q != "SELECT * FROM `lode`.`t` ORDER BY `amount`, `kind` LIMIT 101 OFFSET 100" || args != nil {
		t.Errorf("got %s %v", q, args)
	}
	q, _ = pageQuery(MySQL, "lode", "t", PageCursor{KeyColumns: []string{"amount"}, OffsetOnly: true}, 101)
	if q != "SELECT * FROM `lode`.`t` ORDER BY `amount` LIMIT 101" {
		t.Errorf("first page: %s", q)
	}
}

func TestMySQLKeysetType(t *testing.T) {
	for _, typ := range []string{"int", "BIGINT", "varchar", "char", "binary", "varbinary", "date", "datetime", "timestamp", "text"} {
		if !mysqlKeysetType(typ) {
			t.Errorf("%s should allow keyset paging", typ)
		}
	}
	for _, typ := range []string{"decimal", "float", "double", "enum", "set", "bit", "json", "uuid", "inet6", "geometry"} {
		if mysqlKeysetType(typ) {
			t.Errorf("%s must not use keyset paging", typ)
		}
	}
}

func TestIsBinaryType(t *testing.T) {
	cases := []struct {
		f    Flavor
		typ  string
		want bool
	}{
		{Postgres, "BYTEA", true},
		{Postgres, "JSONB", false},
		{Postgres, "TEXT", false},
		{MySQL, "BLOB", true},
		{MySQL, "MEDIUMBLOB", true},
		{MySQL, "VARBINARY", true},
		{MySQL, "BINARY", true},
		{MySQL, "BIT", true},
		{MySQL, "TEXT", false},
		{MySQL, "VARCHAR", false},
		{MySQL, "JSON", false},
		{MariaDB, "DATETIME", false},
		{MariaDB, "DECIMAL", false},
	}
	for _, c := range cases {
		if got := isBinaryType(c.f, c.typ); got != c.want {
			t.Errorf("isBinaryType(%s, %s) = %v", c.f, c.typ, got)
		}
	}
}

func TestAssignKeys(t *testing.T) {
	det := &TableDetail{
		Columns: []Column{{Name: "id"}, {Name: "user_id"}, {Name: "email"}, {Name: "note"}, {Name: "a"}},
		Indexes: []Index{
			{Name: "pk", Primary: true, Unique: true, Columns: []string{"id"}},
			{Name: "uq", Unique: true, Columns: []string{"email"}},
			{Name: "ix", Columns: []string{"user_id", "lower(note)"}},
			{Name: "ix2", Columns: []string{"id", "a"}},
		},
		ForeignKeys: []ForeignKey{{Columns: []string{"user_id"}}},
	}
	assignKeys(det)
	want := map[string]string{"id": "PK ix", "user_id": "fk ix", "email": "uq", "note": "", "a": "ix"}
	for _, c := range det.Columns {
		if got := strings.Join(c.Key, " "); got != want[c.Name] {
			t.Errorf("%s key = %q, want %q", c.Name, got, want[c.Name])
		}
	}
}

func TestGroupForeignKeys(t *testing.T) {
	rows := []fkRow{
		{"items_order_fk", "public", "items", "order_id", "public", "orders", "id"},
		{"orders_parent_fk", "public", "orders", "parent_id", "public", "orders", "id"},
		{"orders_user_fk", "public", "orders", "tenant", "public", "users", "tenant"},
		{"orders_user_fk", "public", "orders", "user_id", "public", "users", "id"},
		{"sessions_order_fk", "analytics", "sessions", "order_id", "public", "orders", "id"},
	}
	out, in := groupForeignKeys(rows, "public", "orders")
	if len(out) != 2 || out[1].Name != "orders_user_fk" || strings.Join(out[1].Columns, ",") != "tenant,user_id" ||
		strings.Join(out[1].RefColumns, ",") != "tenant,id" {
		t.Errorf("out = %+v", out)
	}
	var in1 []string
	for _, fk := range in {
		in1 = append(in1, fk.Namespace+"."+fk.Table+"."+fk.Name)
	}
	if strings.Join(in1, " ") != "public.items.items_order_fk public.orders.orders_parent_fk analytics.sessions.sessions_order_fk" {
		t.Errorf("in = %v", in1)
	}
}

func TestGroupIndexes(t *testing.T) {
	ixs := groupIndexes([]indexRow{
		{"pk", true, true, "btree", "a"},
		{"pk", true, true, "btree", "b"},
		{"ix", false, false, "hash", "c"},
	})
	if len(ixs) != 2 || strings.Join(ixs[0].Columns, ",") != "a,b" || !ixs[0].Primary || ixs[1].Method != "hash" {
		t.Errorf("indexes = %+v", ixs)
	}
}

func TestMySQLDefault(t *testing.T) {
	null := sql.NullString{}
	str := func(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }
	cases := []struct {
		f     Flavor
		def   sql.NullString
		extra string
		want  string
	}{
		{MySQL, null, "", ""},
		{MySQL, str("pending"), "", "'pending'"},
		{MySQL, str("it's"), "", "'it''s'"},
		{MySQL, str(""), "", "''"},
		{MySQL, str("CURRENT_TIMESTAMP"), "DEFAULT_GENERATED", "CURRENT_TIMESTAMP"},
		{MariaDB, str("NULL"), "", ""},
		{MariaDB, str("'pending'"), "", "'pending'"},
		{MariaDB, str("current_timestamp()"), "", "current_timestamp()"},
		{MariaDB, null, "", ""},
	}
	for _, c := range cases {
		if got := mysqlDefault(c.f, c.def, c.extra); got != c.want {
			t.Errorf("mysqlDefault(%s, %v, %q) = %q, want %q", c.f, c.def, c.extra, got, c.want)
		}
	}
}

func TestMySQLExtra(t *testing.T) {
	cases := map[[2]string]string{
		{"auto_increment", ""}:                                "auto_increment",
		{"DEFAULT_GENERATED", ""}:                             "",
		{"DEFAULT_GENERATED on update CURRENT_TIMESTAMP", ""}: "on update current_timestamp",
		{"VIRTUAL GENERATED", "lower(a)"}:                     "generated as (lower(a)) virtual",
		{"STORED GENERATED", "a + 1"}:                         "generated as (a + 1) stored",
	}
	for in, want := range cases {
		if got := mysqlExtra(in[0], in[1]); got != want {
			t.Errorf("mysqlExtra(%q) = %q, want %q", in[0], got, want)
		}
	}
}

func TestMySQLKind(t *testing.T) {
	for typ, want := range map[string]string{
		"BASE TABLE": KindTable, "SYSTEM VERSIONED": KindTable, "VIEW": KindView,
		"SYSTEM VIEW": KindView, "SEQUENCE": KindSequence,
	} {
		if got := mysqlKind(typ); got != want {
			t.Errorf("mysqlKind(%q) = %q", typ, got)
		}
	}
}

func TestPostgresKindAndRows(t *testing.T) {
	for relkind, want := range map[string]string{"r": KindTable, "p": KindPartitioned, "v": KindView, "m": KindMatView, "f": KindForeign} {
		if got := pgKind(relkind); got != want {
			t.Errorf("pgKind(%q) = %q", relkind, got)
		}
	}
	const pg13, pg17 = 130016, 170002
	if pgRows(KindView, 0, 0, pg17) != -1 || pgRows(KindPartitioned, 10, 1, pg17) != -1 ||
		pgRows(KindTable, 42, 1, pg17) != 42 || pgRows(KindTable, -1, 0, pg17) != -1 {
		t.Error("pgRows")
	}
	// Regression (M2 follow-up): Postgres 13 reports never analysed tables
	// with reltuples 0 and relpages 0; they are unknown, not empty.
	if got := pgRows(KindTable, 0, 0, pg13); got != -1 {
		t.Errorf("pg13 never analysed = %d, want -1", got)
	}
	if got := pgRows(KindTable, 0, 3, pg13); got != 0 {
		t.Errorf("pg13 analysed empty-ish table = %d, want 0", got)
	}
	if got := pgRows(KindTable, 0, 0, pg17); got != 0 {
		t.Errorf("pg17 analysed empty table = %d, want 0", got)
	}
}

func TestPostgresCreateTable(t *testing.T) {
	cols := []pgColumn{
		{name: "id", quoted: "id", typ: "bigint", identity: "a", notNull: true, local: true},
		{name: "Name", quoted: `"Name"`, typ: "text", def: "'x'::text", local: true, collation: `pg_catalog."C"`},
		{name: "n", quoted: "n", typ: "integer", def: "(id * 2)", generated: "s", local: true},
		{name: "s", quoted: "s", typ: "bigint", identity: "d", notNull: true, local: true},
	}
	cons := [][2]string{{"t_pkey", "PRIMARY KEY (id)"}}
	got := pgCreateTable(pgTableDef{relkind: "p", name: "public.t", partKey: "RANGE (id)", cols: cols, cons: cons})
	want := `CREATE TABLE public.t (
    id bigint GENERATED ALWAYS AS IDENTITY NOT NULL,
    "Name" text COLLATE pg_catalog."C" DEFAULT 'x'::text,
    n integer GENERATED ALWAYS AS ((id * 2)) STORED,
    s bigint GENERATED BY DEFAULT AS IDENTITY NOT NULL,
    CONSTRAINT t_pkey PRIMARY KEY (id)
) PARTITION BY RANGE (id);
`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if got := pgCreateTable(pgTableDef{relkind: "f", name: "public.ft", server: "SERVER s", cols: cols[:1]}); !strings.HasPrefix(got, "CREATE FOREIGN TABLE public.ft (") || !strings.HasSuffix(got, ") SERVER s;\n") {
		t.Errorf("foreign table: %s", got)
	}
}

// Regression (M2 follow-up): the reconstructed DDL lacked PARTITION OF,
// INHERITS, UNLOGGED and COLLATE.
func TestPostgresCreateTableInheritance(t *testing.T) {
	inherited := []pgColumn{
		{name: "id", quoted: "id", typ: "bigint", notNull: true},
		{name: "day", quoted: "day", typ: "date", notNull: true},
	}
	part := pgTableDef{
		relkind: "r", name: "public.ev_2026", partition: true, parents: "public.ev",
		bound: "FOR VALUES FROM ('2026-01-01') TO ('2027-01-01')", cols: inherited,
	}
	if got, want := pgCreateTable(part), "CREATE TABLE public.ev_2026 PARTITION OF public.ev FOR VALUES FROM ('2026-01-01') TO ('2027-01-01');\n"; got != want {
		t.Errorf("partition:\n got %s\nwant %s", got, want)
	}
	part.cons = [][2]string{{"ev_2026_day_check", "CHECK (day > '2026-01-01'::date)"}}
	part.partKey = "LIST (id)"
	want := "CREATE TABLE public.ev_2026 PARTITION OF public.ev (\n    CONSTRAINT ev_2026_day_check CHECK (day > '2026-01-01'::date)\n) FOR VALUES FROM ('2026-01-01') TO ('2027-01-01') PARTITION BY LIST (id);\n"
	if got := pgCreateTable(part); got != want {
		t.Errorf("sub-partitioned partition:\n got %s\nwant %s", got, want)
	}

	// M7 follow-up: options set on the partition's own columns (NOT NULL,
	// DEFAULT, a dropped default) come back with WITH OPTIONS, before its
	// constraints; columns as inherited are left out.
	part.partKey = ""
	part.partCols = []pgPartColumn{
		{quoted: "id", def: "nextval('ev_id_seq'::regclass)", parentDef: "nextval('ev_id_seq'::regclass)"},
		{quoted: "day", notNull: true},
		{quoted: `"Note"`, def: "'child'::text", parentDef: "'parent'::text", notNull: true},
		{quoted: "qty", parentDef: "1"},
		{quoted: "src", def: "'x'::text"},
	}
	want = "CREATE TABLE public.ev_2026 PARTITION OF public.ev (\n" +
		"    day WITH OPTIONS NOT NULL,\n" +
		"    \"Note\" WITH OPTIONS DEFAULT 'child'::text NOT NULL,\n" +
		"    qty WITH OPTIONS DEFAULT NULL,\n" +
		"    src WITH OPTIONS DEFAULT 'x'::text,\n" +
		"    CONSTRAINT ev_2026_day_check CHECK (day > '2026-01-01'::date)\n" +
		") FOR VALUES FROM ('2026-01-01') TO ('2027-01-01');\n"
	if got := pgCreateTable(part); got != want {
		t.Errorf("partition with column options:\n got %s\nwant %s", got, want)
	}
	part.cons = nil
	part.partCols = part.partCols[:1]
	if got := pgCreateTable(part); got != "CREATE TABLE public.ev_2026 PARTITION OF public.ev FOR VALUES FROM ('2026-01-01') TO ('2027-01-01');\n" {
		t.Errorf("partition with inherited columns only: %s", got)
	}

	child := pgTableDef{
		relkind: "r", name: "public.special", parents: "public.base, public.other",
		cols: append(inherited, pgColumn{name: "extra", quoted: "extra", typ: "text", local: true}),
	}
	want = "CREATE TABLE public.special (\n    extra text\n) INHERITS (public.base, public.other);\n"
	if got := pgCreateTable(child); got != want {
		t.Errorf("inherits:\n got %s\nwant %s", got, want)
	}
	child.cols = inherited
	if got := pgCreateTable(child); got != "CREATE TABLE public.special () INHERITS (public.base, public.other);\n" {
		t.Errorf("inherits without own columns: %s", got)
	}

	unlogged := pgTableDef{relkind: "r", name: "public.cache", persistence: "u", cols: []pgColumn{{quoted: "k", typ: "text", local: true}}}
	if got := pgCreateTable(unlogged); got != "CREATE UNLOGGED TABLE public.cache (\n    k text\n);\n" {
		t.Errorf("unlogged: %s", got)
	}
}

func TestSystemNamespaces(t *testing.T) {
	for _, s := range []string{"pg_catalog", "information_schema", "pg_toast"} {
		if !isPostgresSystemSchema(s) {
			t.Errorf("%s should be a system schema", s)
		}
	}
	if isPostgresSystemSchema("public") || isPostgresSystemSchema("pg_catalogue") {
		t.Error("user schema treated as system")
	}
	for _, s := range []string{"mysql", "information_schema", "performance_schema", "sys"} {
		if !isMySQLSystemDatabase(s) {
			t.Errorf("%s should be a system database", s)
		}
	}
	if isMySQLSystemDatabase("lode") {
		t.Error("user database treated as system")
	}
}
