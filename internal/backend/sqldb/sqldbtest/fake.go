// Package sqldbtest provides an in-memory sqldb.SQL with fixed sample data
// for UI tests.
package sqldbtest

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aurelius15/lode/internal/backend/sqldb"
)

// Fake is an in-memory SQL backend. Every method honours ctx and Delay;
// Err, when set, fails every call. It is safe for concurrent use.
type Fake struct {
	mu sync.Mutex

	flavor     sqldb.Flavor
	defaultNS  string
	namespaces []string
	system     []string
	tables     []sqldb.Table
	details    map[string]*sqldb.TableDetail
	ddls       map[string]sqldb.DDL
	data       map[string]*sqldb.ResultSet
	keys       map[string][]string

	// Err makes every call fail with it.
	Err error
	// Delay is added to every call (cancelled by ctx).
	Delay time.Duration

	calls   map[string]int
	closed  bool
	admin   *adminState // Activity, Cancel, Info (admin.go)
	queryFn func(stmt string, limit int) (*sqldb.QueryResult, error)
	queries []string
}

var _ sqldb.SQL = (*Fake)(nil)

func key(ns, table string) string { return ns + "." + table }

// SetErr sets Err safely while requests may run.
func (f *Fake) SetErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Err = err
}

// SetDelay sets Delay safely while requests may run.
func (f *Fake) SetDelay(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Delay = d
}

// Calls returns how often a method was called.
func (f *Fake) Calls(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[method]
}

// Closed reports whether Close was called.
func (f *Fake) Closed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

func (f *Fake) enter(ctx context.Context, method string) error {
	f.mu.Lock()
	f.calls[method]++
	err, delay, closed := f.Err, f.Delay, f.closed
	f.mu.Unlock()
	if closed {
		return fmt.Errorf("sqldbtest: %s on a closed backend", method)
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return err
}

// Flavor implements sqldb.Browser.
func (f *Fake) Flavor() sqldb.Flavor { return f.flavor }

// DefaultNamespace implements sqldb.Browser.
func (f *Fake) DefaultNamespace() string { return f.defaultNS }

// Namespaces implements sqldb.Browser.
func (f *Fake) Namespaces(ctx context.Context, includeSystem bool) ([]string, error) {
	if err := f.enter(ctx, "Namespaces"); err != nil {
		return nil, err
	}
	out := slices.Clone(f.namespaces)
	if includeSystem {
		out = append(out, f.system...)
		slices.Sort(out)
	}
	return out, nil
}

// Tables implements sqldb.Browser.
func (f *Fake) Tables(ctx context.Context, ns string) ([]sqldb.Table, error) {
	if err := f.enter(ctx, "Tables"); err != nil {
		return nil, err
	}
	var out []sqldb.Table
	for _, t := range f.tables {
		if t.Namespace == ns || ns == sqldb.AllNamespaces && slices.Contains(f.namespaces, t.Namespace) {
			out = append(out, t)
		}
	}
	return out, nil
}

// Describe implements sqldb.Browser.
func (f *Fake) Describe(ctx context.Context, ns, table string) (*sqldb.TableDetail, error) {
	if err := f.enter(ctx, "Describe"); err != nil {
		return nil, err
	}
	if d, ok := f.details[key(ns, table)]; ok {
		c := *d
		return &c, nil
	}
	for _, t := range f.tables {
		if t.Namespace == ns && t.Name == table {
			return &sqldb.TableDetail{Table: t}, nil
		}
	}
	return nil, sqldb.ErrNotFound
}

// DDL implements sqldb.Browser.
func (f *Fake) DDL(ctx context.Context, ns, table string) (sqldb.DDL, error) {
	if err := f.enter(ctx, "DDL"); err != nil {
		return sqldb.DDL{}, err
	}
	if d, ok := f.ddls[key(ns, table)]; ok {
		return d, nil
	}
	return sqldb.DDL{}, sqldb.ErrNotFound
}

// Page implements sqldb.Browser. It pages by offset whatever the cursor
// kind, but reports key columns like the real backend. Rows in an Order
// are sorted by that column (NULLs last, ties in key order) and Desc
// reverses them.
func (f *Fake) Page(ctx context.Context, ns, table string, after sqldb.PageCursor, size int) (*sqldb.ResultSet, sqldb.PageCursor, error) {
	if err := f.enter(ctx, "Page"); err != nil {
		return nil, sqldb.PageCursor{}, err
	}
	rs, ok := f.data[key(ns, table)]
	if !ok {
		return nil, sqldb.PageCursor{}, sqldb.ErrNotFound
	}
	if size <= 0 {
		size = sqldb.DefaultPageSize
	}
	rows := rs.Rows
	if o := after.Order; !o.IsZero() {
		col := slices.IndexFunc(rs.Fields, func(fl sqldb.Field) bool { return fl.Name == o.Column })
		if col < 0 {
			return nil, sqldb.PageCursor{}, fmt.Errorf("column %q does not exist", o.Column)
		}
		rows = slices.Clone(rows)
		slices.SortStableFunc(rows, func(a, b []any) int { return compare(a[col], b[col]) })
		if o.Desc {
			slices.Reverse(rows)
		}
	}
	start := min(after.Offset, len(rows))
	end := min(start+size, len(rows))
	out := &sqldb.ResultSet{Fields: rs.Fields, Rows: rows[start:end], Elapsed: 3 * time.Millisecond}
	keys, offsetOnly := sqldb.OrderKeys(f.keys[key(ns, table)], false, after.Order)
	next := sqldb.PageCursor{Order: after.Order, KeyColumns: keys, OffsetOnly: offsetOnly, Offset: end, Done: end >= len(rows)}
	if !next.Done && next.Keyset() {
		next.After = []any{rows[end-1][0]}
	}
	return out, next, nil
}

// compare orders two sample values of one column; NULL sorts last.
func compare(a, b any) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return 1
	case b == nil:
		return -1
	}
	switch a := a.(type) {
	case int64:
		if b, ok := b.(int64); ok {
			return cmp.Compare(a, b)
		}
	case time.Time:
		if b, ok := b.(time.Time); ok {
			return a.Compare(b)
		}
	}
	return strings.Compare(fmt.Sprint(a), fmt.Sprint(b))
}

// OrderIndex implements sqldb.Browser: the first btree index of the
// table's details whose first column is column (the real backends are
// stricter).
func (f *Fake) OrderIndex(ctx context.Context, ns, table, column string) (string, error) {
	if err := f.enter(ctx, "OrderIndex"); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if d, ok := f.details[key(ns, table)]; ok {
		for _, ix := range d.Indexes {
			if len(ix.Columns) > 0 && ix.Columns[0] == column && ix.Method == "btree" {
				return ix.Name, nil
			}
		}
	}
	return "", nil
}

// Catalog implements sqldb.Completer: every table, the default namespace
// as the path (with pg_catalog first on Postgres).
func (f *Fake) Catalog(ctx context.Context) (*sqldb.Catalog, error) {
	if err := f.enter(ctx, "Catalog"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	cat := &sqldb.Catalog{Path: []string{f.defaultNS}}
	if f.flavor == sqldb.Postgres {
		cat.Path = []string{"pg_catalog", f.defaultNS}
	}
	for _, t := range f.tables {
		cat.Tables = append(cat.Tables, sqldb.CatalogTable{Namespace: t.Namespace, Name: t.Name, Kind: t.Kind})
	}
	slices.SortFunc(cat.Tables, func(a, b sqldb.CatalogTable) int {
		return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name))
	})
	return cat, nil
}

// SetQuery replaces the default answers of Query.
func (f *Fake) SetQuery(fn func(stmt string, limit int) (*sqldb.QueryResult, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queryFn = fn
}

// Queries returns the statements Query ran, oldest first.
func (f *Fake) Queries() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.queries)
}

// Query implements sqldb.Querier. By default a statement that only reads
// returns the sample rows of the first known table it names ("select …
// from orders"), or one row with the value 1; anything else affects 3
// rows. Results take 38 ms.
func (f *Fake) Query(ctx context.Context, stmt string, limit int) (*sqldb.QueryResult, error) {
	stmt = sqldb.TrimStatement(stmt)
	if sqldb.Blank(f.flavor, stmt) {
		return nil, sqldb.ErrEmptyStatement
	}
	if err := f.enter(ctx, "Query"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.queries = append(f.queries, stmt)
	fn := f.queryFn
	f.mu.Unlock()
	if fn != nil {
		return fn(stmt, limit)
	}
	res := &sqldb.QueryResult{RowsAffected: -1}
	res.Elapsed = 38 * time.Millisecond
	if sqldb.MayWrite(f.flavor, stmt) {
		res.RowsAffected = 3
		if f.flavor == sqldb.Postgres {
			words := strings.Fields(strings.ToUpper(stmt))
			switch words[0] {
			case "INSERT":
				res.Command = "INSERT 0 3"
			case "UPDATE", "DELETE", "MERGE":
				res.Command = words[0] + " 3"
			default:
				res.RowsAffected = 0
				res.Command = strings.Join(words[:min(2, len(words))], " ")
			}
		}
		res.SessionReset = sqldb.ChangesSession(f.flavor, stmt)
		return res, nil
	}
	lower := strings.ToLower(stmt)
	for _, t := range f.tables {
		rs, ok := f.data[key(t.Namespace, t.Name)]
		if !ok || !strings.Contains(lower, " "+t.Name) {
			continue
		}
		res.Fields, res.Rows = rs.Fields, rs.Rows
		if limit > 0 && len(res.Rows) > limit {
			res.Rows, res.Truncated = res.Rows[:limit], true
		}
		return res, nil
	}
	res.Fields = []sqldb.Field{{Name: "?column?", Type: "INT4"}}
	res.Rows = [][]any{{int64(1)}}
	return res, nil
}

// Close implements sqldb.SQL.
func (f *Fake) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}

// New returns a fake with sample data: Postgres-style schemas public and
// analytics, or MySQL-style databases app and app_analytics.
func New(flavor sqldb.Flavor) *Fake {
	ns, ns2 := "public", "analytics"
	system := []string{"information_schema", "pg_catalog"}
	if flavor != sqldb.Postgres {
		ns, ns2 = "app", "app_analytics"
		system = []string{"information_schema", "mysql", "performance_schema", "sys"}
	}
	f := &Fake{
		flavor:     flavor,
		defaultNS:  ns,
		namespaces: []string{ns2, ns},
		system:     system,
		details:    map[string]*sqldb.TableDetail{},
		ddls:       map[string]sqldb.DDL{},
		data:       map[string]*sqldb.ResultSet{},
		keys:       map[string][]string{},
		calls:      map[string]int{},
	}
	slices.Sort(f.namespaces)
	f.tables = []sqldb.Table{
		{Namespace: ns, Name: "orders", Kind: sqldb.KindTable, Rows: 1_200_000, Size: 880_803_840},
		{Namespace: ns, Name: "order_items", Kind: sqldb.KindTable, Rows: 4_800_000, Size: 2_254_857_830},
		{Namespace: ns, Name: "users", Kind: sqldb.KindTable, Rows: 120, Size: 65_536},
		{Namespace: ns, Name: "events_log", Kind: sqldb.KindTable, Rows: 230, Size: 49_152},
		{Namespace: ns, Name: "v_order_totals", Kind: sqldb.KindView, Rows: -1, Size: -1},
		{Namespace: ns2, Name: "daily_stats", Kind: sqldb.KindTable, Rows: 60, Size: 16_384},
		{Namespace: system[0], Name: "tables", Kind: sqldb.KindView, Rows: -1, Size: -1},
	}
	f.addOrders(ns)
	f.addUsers(ns)
	f.addEvents(ns)
	return f
}

func (f *Fake) table(ns, name string) sqldb.Table {
	for _, t := range f.tables {
		if t.Namespace == ns && t.Name == name {
			return t
		}
	}
	return sqldb.Table{Namespace: ns, Name: name}
}

func (f *Fake) addOrders(ns string) {
	pg := f.flavor == sqldb.Postgres
	k := key(ns, "orders")
	types := map[bool][]string{
		true:  {"bigint", "bigint", "text", "numeric(10,2)", "timestamp with time zone", "json"},
		false: {"bigint", "bigint", "varchar(20)", "decimal(10,2)", "datetime", "json"},
	}[pg]
	f.details[k] = &sqldb.TableDetail{
		Table: f.table(ns, "orders"),
		Columns: []sqldb.Column{
			{Name: "id", Type: types[0], Key: []string{sqldb.KeyPrimary}, Extra: "identity always"},
			{Name: "user_id", Type: types[1], Key: []string{sqldb.KeyForeign, sqldb.KeyIndex}},
			{Name: "status", Type: types[2], Default: "'pending'::text", Key: []string{sqldb.KeyIndex}},
			{Name: "total", Type: types[3], Nullable: true},
			{Name: "created_at", Type: types[4], Default: "now()", Key: []string{sqldb.KeyIndex}},
			{Name: "meta", Type: types[5], Nullable: true},
		},
		Indexes: []sqldb.Index{
			{Name: "orders_pkey", Columns: []string{"id"}, Primary: true, Unique: true, Method: "btree"},
			{Name: "orders_status_created_idx", Columns: []string{"status", "created_at"}, Method: "btree"},
			{Name: "orders_user_id_idx", Columns: []string{"user_id"}, Method: "btree"},
		},
		ForeignKeys: []sqldb.ForeignKey{{
			Name: "orders_user_id_fkey", Namespace: ns, Table: "orders", Columns: []string{"user_id"},
			RefNamespace: ns, RefTable: "users", RefColumns: []string{"id"},
		}},
		ReferencedBy: []sqldb.ForeignKey{{
			Name: "order_items_order_id_fkey", Namespace: ns, Table: "order_items", Columns: []string{"order_id"},
			RefNamespace: ns, RefTable: "orders", RefColumns: []string{"id"},
		}},
	}
	if pg {
		f.ddls[k] = sqldb.DDL{Reconstructed: true, SQL: `-- Reconstructed by lode from the system catalog (columns,
-- pg_get_constraintdef, pg_get_indexdef); this is not pg_dump output.
CREATE TABLE ` + ns + `.orders (
    id bigint GENERATED ALWAYS AS IDENTITY NOT NULL,
    user_id bigint NOT NULL,
    status text DEFAULT 'pending'::text NOT NULL,
    total numeric(10,2),
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    meta json,
    CONSTRAINT orders_pkey PRIMARY KEY (id),
    CONSTRAINT orders_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id)
);

CREATE INDEX orders_status_created_idx ON ` + ns + `.orders USING btree (status, created_at);
CREATE INDEX orders_user_id_idx ON ` + ns + `.orders USING btree (user_id);
`}
	} else {
		f.ddls[k] = sqldb.DDL{SQL: "CREATE TABLE `orders` (\n  `id` bigint NOT NULL AUTO_INCREMENT,\n  PRIMARY KEY (`id`)\n) ENGINE=InnoDB;\n"}
	}

	timeType := map[bool]string{true: "TIMESTAMPTZ", false: "DATETIME"}[pg]
	rs := &sqldb.ResultSet{Fields: []sqldb.Field{
		{Name: "id", Type: "INT8"}, {Name: "user_id", Type: "INT8"}, {Name: "status", Type: "TEXT"},
		{Name: "total", Type: "NUMERIC"}, {Name: "created_at", Type: timeType}, {Name: "meta", Type: "JSON"},
	}}
	statuses := []string{"pending", "paid", "shipped", "cancelled"}
	base := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	for i := int64(1); i <= 250; i++ {
		var total any = fmt.Sprintf("%.2f", float64(i)*3.21)
		if i%11 == 0 {
			total = nil
		}
		var created any = base.Add(time.Duration(i*17) * time.Minute)
		if !pg {
			created = created.(time.Time).Format(time.DateTime)
		}
		meta := fmt.Sprintf(`{"source":%q,"items":%d}`, map[bool]string{true: "web", false: "app"}[i%2 == 0], 1+i%3)
		rs.Rows = append(rs.Rows, []any{i, 1 + i%120, statuses[i%4], total, created, meta})
	}
	f.data[k] = rs
	f.keys[k] = []string{"id"}
}

func (f *Fake) addUsers(ns string) {
	k := key(ns, "users")
	binType := map[bool]string{true: "BYTEA", false: "BLOB"}[f.flavor == sqldb.Postgres]
	rs := &sqldb.ResultSet{Fields: []sqldb.Field{
		{Name: "id", Type: "INT8"}, {Name: "email", Type: "TEXT"}, {Name: "name", Type: "TEXT"},
		{Name: "profile", Type: "JSONB"}, {Name: "avatar", Type: binType},
	}}
	for i := int64(1); i <= 120; i++ {
		var name any = fmt.Sprintf("User %d", i)
		if i%7 == 0 {
			name = nil
		}
		var avatar any
		switch i % 4 {
		case 0:
			avatar = []byte{0xde, 0xad, 0xbe, 0xef, byte(i)}
		case 1:
			avatar = []byte(fmt.Sprintf("avatar-%d", i))
		}
		profile := fmt.Sprintf(`{"plan": "free", "age": %d, "langs": ["en", "de"]}`, 20+i%40)
		rs.Rows = append(rs.Rows, []any{i, fmt.Sprintf("user%d@example.com", i), name, profile, avatar})
	}
	f.data[k] = rs
	f.keys[k] = []string{"id"}
	f.details[k] = &sqldb.TableDetail{
		Table: f.table(ns, "users"),
		Columns: []sqldb.Column{
			{Name: "id", Type: "bigint", Key: []string{sqldb.KeyPrimary}},
			{Name: "email", Type: "text", Key: []string{sqldb.KeyUnique}},
			{Name: "name", Type: "text", Nullable: true},
			{Name: "profile", Type: "jsonb", Nullable: true},
			{Name: "avatar", Type: strings.ToLower(binType), Nullable: true},
		},
	}
}

func (f *Fake) addEvents(ns string) {
	k := key(ns, "events_log")
	rs := &sqldb.ResultSet{Fields: []sqldb.Field{{Name: "level", Type: "TEXT"}, {Name: "message", Type: "TEXT"}}}
	for i := 1; i <= 230; i++ {
		msg := fmt.Sprintf("event %d", i)
		if i%25 == 0 {
			msg = "escape \x1b[31mred\x1b[0m"
		}
		rs.Rows = append(rs.Rows, []any{[]string{"debug", "info", "warn", "error"}[i%4], msg})
	}
	f.data[k] = rs // no primary key: OFFSET paging
}
