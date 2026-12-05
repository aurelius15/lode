package complete

import (
	"slices"
	"strings"
	"testing"

	"github.com/aurelius15/lode/internal/backend/sqldb"
)

func pgCatalog() *sqldb.Catalog {
	return &sqldb.Catalog{
		Path: []string{"pg_catalog", "public"},
		Tables: []sqldb.CatalogTable{
			{Namespace: "analytics", Name: "daily_stats", Kind: sqldb.KindTable},
			{Namespace: "pg_catalog", Name: "pg_class", Kind: sqldb.KindTable},
			{Namespace: "pg_catalog", Name: "pg_stat_activity", Kind: sqldb.KindView},
			{Namespace: "public", Name: "Order Archive", Kind: sqldb.KindTable},
			{Namespace: "public", Name: "order_items", Kind: sqldb.KindTable},
			{Namespace: "public", Name: "orders", Kind: sqldb.KindTable},
			{Namespace: "public", Name: "users", Kind: sqldb.KindTable},
			{Namespace: "public", Name: "v_order_totals", Kind: sqldb.KindView},
		},
	}
}

var sampleColumns = map[TableRef][]sqldb.Column{
	{"public", "orders"}:               {{Name: "id", Type: "bigint"}, {Name: "user_id", Type: "bigint"}, {Name: "status", Type: "text"}, {Name: "total", Type: "numeric"}},
	{"public", "users"}:                {{Name: "id", Type: "bigint"}, {Name: "email", Type: "text"}, {Name: "user", Type: "text"}},
	{"public", "Order Archive"}:        {{Name: "Order ID", Type: "bigint"}, {Name: "select", Type: "text"}},
	{"analytics", "daily_stats"}:       {{Name: "day", Type: "date"}, {Name: "visits", Type: "integer"}},
	{"pg_catalog", "pg_stat_activity"}: {{Name: "pid", Type: "integer"}, {Name: "state", Type: "text"}},
}

func sampleCols(t TableRef) ([]sqldb.Column, bool) {
	c := sampleColumns[t]
	return c, true
}

// at completes text with the cursor at "|".
func at(t *testing.T, s *SQL, text string) (Result, []TableRef) {
	t.Helper()
	i := strings.Index(text, "|")
	if i < 0 {
		t.Fatalf("no cursor in %q", text)
	}
	text = text[:i] + text[i+1:]
	return s.Complete(text, len([]rune(text[:i])))
}

func texts(r Result) []string {
	out := make([]string, len(r.Items))
	for i, it := range r.Items {
		out[i] = it.Text
	}
	return out
}

func TestSQLKeywordsFollowTheTypedCase(t *testing.T) {
	s := NewSQL(sqldb.Postgres, pgCatalog(), sampleCols)
	r, _ := at(t, s, "sel|")
	if got := texts(r); !slices.Equal(got, []string{"select"}) || r.Before != 3 || r.After != 0 || !r.Auto {
		t.Errorf("sel: %v %+v", got, r)
	}
	r, _ = at(t, s, "SEL|")
	if got := texts(r); !slices.Equal(got, []string{"SELECT"}) {
		t.Errorf("SEL: %v", got)
	}
	r, _ = at(t, s, "select|")
	if !r.Exact() {
		t.Errorf("select is not exact: %v", texts(r))
	}
	// Without a prefix keywords follow the statement's first word.
	r, _ = at(t, s, "select * from orders |")
	if r.Auto || len(r.Items) == 0 || r.Items[0].Text != strings.ToLower(r.Items[0].Text) {
		t.Errorf("after orders: auto %v, %v", r.Auto, texts(r)[:3])
	}
	// The cursor inside a word replaces all of it.
	r, _ = at(t, s, "SE|LECT")
	if r.Before != 2 || r.After != 4 {
		t.Errorf("inside a word: %+v", r)
	}
}

func TestSQLTables(t *testing.T) {
	s := NewSQL(sqldb.Postgres, pgCatalog(), sampleCols)
	r, _ := at(t, s, "select * from or|")
	got := texts(r)
	want := []string{`"Order Archive"`, "order_items", "orders", "v_order_totals"}
	if !slices.Equal(got[:4], want) {
		t.Errorf("tables: %v", got)
	}
	if r.Items[2].Detail != "table" || r.Items[3].Detail != "view" {
		t.Errorf("details: %+v", r.Items[:4])
	}
	// Only keywords that may stand for a table, after the names.
	if slices.Contains(got, "or") || slices.Contains(got, "order by") {
		t.Errorf("keywords that cannot follow FROM: %v", got)
	}
	r, _ = at(t, s, "select * from o|")
	if got := texts(r); slices.Index(got, "only") < slices.Index(got, "orders") {
		t.Errorf("FROM ONLY: %v", got)
	}
	if r, _ = at(t, NewSQL(sqldb.MySQL, nil, nil), "select * from o|"); slices.Contains(texts(r), "only") {
		t.Errorf("FROM ONLY on MySQL: %v", texts(r))
	}
	// Tables outside the path are offered qualified; system ones rank
	// after the user's.
	r, _ = at(t, s, "select * from da|")
	if got := texts(r); !slices.Contains(got, "analytics.daily_stats") {
		t.Errorf("da: %v", got)
	}
	r, _ = at(t, s, "SELECT * FROM pg_st|")
	if got := texts(r); len(got) == 0 || got[0] != "pg_stat_activity" {
		t.Errorf("pg_st: %v", got)
	}
	// After schema. its tables.
	r, _ = at(t, s, "select * from analytics.|")
	if got := texts(r); !slices.Equal(got, []string{"daily_stats"}) || !r.Auto {
		t.Errorf("analytics.: %v auto %v", got, r.Auto)
	}
	// FROM lists and joins.
	r, _ = at(t, s, "select * from orders, us|")
	if got := texts(r); len(got) == 0 || got[0] != "users" {
		t.Errorf("from list: %v", got)
	}
	r, _ = at(t, s, "select * from orders o left join us|")
	if got := texts(r); len(got) == 0 || got[0] != "users" {
		t.Errorf("join: %v", got)
	}
	// A quote opened by the user is closed.
	r, _ = at(t, s, `select * from "Ord|`)
	if got := texts(r); len(got) == 0 || got[0] != `"Order Archive"` || r.Before != 4 || r.Prefix != "Ord" {
		t.Errorf("quoted: %v %+v", got, r)
	}
}

func TestSQLColumns(t *testing.T) {
	s := NewSQL(sqldb.Postgres, pgCatalog(), sampleCols)
	r, need := at(t, s, "select st| from orders")
	if got := texts(r); len(got) == 0 || got[0] != "status" || r.Items[0].Detail != "text" || len(need) != 0 {
		t.Errorf("st: %v need %v", got, need)
	}
	r, _ = at(t, s, "select o.| from orders o")
	if got := texts(r); !slices.Equal(got, []string{"id", "status", "total", "user_id"}) || !r.Auto {
		t.Errorf("o.: %v", got)
	}
	r, _ = at(t, s, "select * from orders o join users u on u.|")
	if got := texts(r); !slices.Equal(got, []string{"email", "id", `"user"`}) {
		t.Errorf("u.: %v", got)
	}
	r, _ = at(t, s, "select * from orders o join users u on o.user_id = u.id where e|")
	if got := texts(r); len(got) == 0 || got[0] != "email" || r.Items[0].Detail != "users · text" {
		t.Errorf("e: %v %+v", got, r.Items)
	}
	r, _ = at(t, s, "update orders set to|")
	if got := texts(r); len(got) == 0 || got[0] != "total" {
		t.Errorf("set: %v", got)
	}
	r, _ = at(t, s, "insert into orders (us|")
	if got := texts(r); len(got) == 0 || got[0] != "user_id" {
		t.Errorf("insert: %v", got)
	}
	r, _ = at(t, s, `select | from "Order Archive"`)
	if got := texts(r); len(got) < 2 || got[0] != `"Order ID"` || got[1] != `"select"` {
		t.Errorf("quoted columns: %v", got)
	}
	// Columns match inside the name too, after prefix matches.
	r, _ = at(t, s, "select * from orders where id|")
	if got := texts(r); len(got) < 2 || got[0] != "id" || got[1] != "user_id" {
		t.Errorf("substring: %v", got)
	}
	// Unqualified names resolve in the path; schema.table. qualifies.
	r, _ = at(t, s, "select pg_stat_activity.| from pg_stat_activity")
	if got := texts(r); !slices.Equal(got, []string{"pid", "state"}) {
		t.Errorf("table.: %v", got)
	}
	r, _ = at(t, s, "select analytics.daily_stats.v|")
	if got := texts(r); !slices.Equal(got, []string{"visits"}) {
		t.Errorf("ns.table.: %v", got)
	}
	// Functions get their parenthesis.
	r, _ = at(t, s, "select cou|")
	if got := texts(r); !slices.Contains(got, "count(") {
		t.Errorf("count: %v", got)
	}
	r, _ = at(t, s, "select cou|(*)")
	if got := texts(r); !slices.Contains(got, "count") {
		t.Errorf("count before (: %v", got)
	}
}

func TestSQLNeedsColumns(t *testing.T) {
	loaded := map[TableRef]bool{}
	cols := func(t TableRef) ([]sqldb.Column, bool) {
		if !loaded[t] {
			return nil, false
		}
		return sampleColumns[t], true
	}
	s := NewSQL(sqldb.Postgres, pgCatalog(), cols)
	r, need := at(t, s, "select | from orders o join nope n on true")
	if !slices.Equal(need, []TableRef{{"public", "orders"}}) || !r.Partial {
		t.Errorf("need %v, partial %v", need, r.Partial)
	}
	loaded[TableRef{"public", "orders"}] = true
	r, need = at(t, s, "select | from orders o join nope n on true")
	if len(need) != 0 || !slices.Contains(texts(r), "status") {
		t.Errorf("need %v, %v", need, texts(r))
	}
	// The table being typed is not looked up.
	_, need = at(t, s, "select * from user|")
	if len(need) != 0 {
		t.Errorf("typing a table needs %v", need)
	}
	// Without a catalog: keywords and functions only.
	s = NewSQL(sqldb.Postgres, nil, nil)
	r, need = at(t, s, "select * from orders or|")
	if len(need) != 0 || !r.Partial || !slices.Contains(texts(r), "order by") {
		t.Errorf("no catalog: %v need %v", texts(r), need)
	}
}

func TestSQLNothingInLiteralsAndComments(t *testing.T) {
	s := NewSQL(sqldb.Postgres, pgCatalog(), sampleCols)
	for _, text := range []string{
		"select * from orders where status = 'pen|",
		"select 1 -- sel|",
		"select /* sel| */ 1",
		"select $$ sel| $$",
		"select * from orders limit 10|",
		"select $1|",
	} {
		if r, _ := at(t, s, text); len(r.Items) != 0 {
			t.Errorf("%q: %v", text, texts(r))
		}
	}
	// After a closed literal completion works again.
	if r, _ := at(t, s, "select * from orders where status = 'x' an|"); !slices.Contains(texts(r), "and") {
		t.Errorf("after a literal: %v", texts(r))
	}
	// Only the statement at the cursor counts.
	if r, _ := at(t, s, "select * from orders; sel|"); !slices.Equal(texts(r), []string{"select"}) {
		t.Errorf("second statement: %v", texts(r))
	}
}

func TestSQLMySQL(t *testing.T) {
	cat := &sqldb.Catalog{
		Path: []string{"app"},
		Tables: []sqldb.CatalogTable{
			{Namespace: "app", Name: "Order Archive", Kind: sqldb.KindTable},
			{Namespace: "app", Name: "orders", Kind: sqldb.KindTable},
			{Namespace: "information_schema", Name: "TABLES", Kind: sqldb.KindView},
		},
	}
	s := NewSQL(sqldb.MySQL, cat, func(t TableRef) ([]sqldb.Column, bool) {
		return []sqldb.Column{{Name: "select", Type: "text"}, {Name: "Status", Type: "varchar(20)"}}, true
	})
	r, _ := at(t, s, "select * from or|")
	if got := texts(r); len(got) < 2 || got[0] != "`Order Archive`" || got[1] != "orders" {
		t.Errorf("tables: %v", got)
	}
	r, _ = at(t, s, "select * from `Ord|")
	if got := texts(r); len(got) == 0 || got[0] != "`Order Archive`" {
		t.Errorf("backtick: %v", got)
	}
	r, _ = at(t, s, "select | from ORDERS")
	if got := texts(r); len(got) < 2 || got[0] != "`select`" || got[1] != "Status" {
		t.Errorf("columns: %v", got)
	}
	r, _ = at(t, s, "select * from information_schema.ta|")
	if got := texts(r); !slices.Equal(got, []string{"TABLES"}) {
		t.Errorf("system: %v", got)
	}
	// MySQL reads "…" as a string.
	if r, _ := at(t, s, `select "or|`); len(r.Items) != 0 {
		t.Errorf("string: %v", texts(r))
	}
	r, _ = at(t, s, "desc or|")
	if got := texts(r); len(got) == 0 || got[0] != "`Order Archive`" {
		t.Errorf("desc: %v", got)
	}
	r, _ = at(t, s, "select group_con|")
	if got := texts(r); !slices.Equal(got, []string{"group_concat("}) {
		t.Errorf("functions: %v", got)
	}
}

func TestQuoteIdent(t *testing.T) {
	for _, c := range []struct {
		f          sqldb.Flavor
		name, want string
	}{
		{sqldb.Postgres, "orders", "orders"},
		{sqldb.Postgres, "Orders", `"Orders"`},
		{sqldb.Postgres, "user", `"user"`},
		{sqldb.Postgres, "status", "status"},
		{sqldb.Postgres, "Order Archive", `"Order Archive"`},
		{sqldb.Postgres, `a"b`, `"a""b"`},
		{sqldb.Postgres, "1x", `"1x"`},
		{sqldb.Postgres, "x$1", "x$1"},
		{sqldb.MySQL, "Orders", "Orders"},
		{sqldb.MySQL, "select", "`select`"},
		{sqldb.MySQL, "key", "`key`"},
		{sqldb.MySQL, "a`b", "`a``b`"},
		{sqldb.MySQL, "123", "`123`"},
		{sqldb.MariaDB, "user", "user"},
	} {
		if got := QuoteIdent(c.f, c.name); got != c.want {
			t.Errorf("QuoteIdent(%v, %q) = %s, want %s", c.f, c.name, got, c.want)
		}
	}
}
