package sqldb

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"time"
)

// DefaultPageSize is the Data view's page size (SPEC §6.4).
const DefaultPageSize = 100

// Field is one result column.
type Field struct {
	Name string
	// Type is the driver's database type name in upper case ("INT8",
	// "JSONB", "VARCHAR", "BLOB", …).
	Type string
}

// ResultSet is a set of rows, shared by the Data view and (M3) the Query
// tab.
//
// Values are nil (NULL), int64, uint64, float64, bool, string, time.Time or
// []byte. []byte is used only for binary column types (bytea, BLOB,
// BINARY, …); text the drivers hand over as bytes is converted to string.
type ResultSet struct {
	Fields  []Field
	Rows    [][]any
	Elapsed time.Duration
}

// Order sorts the Data view's pages by one column. The zero value is the
// default order: the primary key, or the server's natural order without
// one.
type Order struct {
	Column string
	Desc   bool
}

// IsZero reports whether o is the default order.
func (o Order) IsZero() bool { return o.Column == "" }

// PageCursor says where a page starts. The zero value is the first page in
// the default order; a cursor with only Order set is the first page in
// that order.
type PageCursor struct {
	// Order is the order the pages were asked for. Every cursor a page
	// returns carries it on.
	Order Order
	// KeyColumns are the columns pages are ordered by, all in Order's
	// direction: the primary key in the default order (keyset paging), or
	// Order's column followed by the primary-key columns as tie-breakers.
	// Empty for tables without a primary key in the default order, which
	// page with OFFSET in the server's natural order.
	KeyColumns []string
	// OffsetOnly is set when the key columns order the pages but cannot be
	// used for keyset paging: Order's column is not the first key column,
	// or the server compares the text of the key's values differently from
	// how it sorts them (MySQL / MariaDB DECIMAL, FLOAT, ENUM, SET, BIT, …
	// keys). Pages are ORDER BY key LIMIT … OFFSET.
	OffsetOnly bool
	// After holds the key values of the previous page's last row.
	After []any
	// Offset is the number of rows before the page. OFFSET paging uses it
	// in the query; keyset paging only to number rows.
	Offset int
	// Done is set on the cursor returned with the last page: there is no
	// next page.
	Done bool
}

// Keyset reports whether pages are read with keyset paging.
func (c PageCursor) Keyset() bool { return len(c.KeyColumns) > 0 && !c.OffsetOnly }

func (c PageCursor) first() bool { return c.After == nil && c.Offset == 0 }

// Page implements Browser. It reads size+1 rows to learn whether another
// page follows. It runs as a read: cancelling ctx stops it on the server
// (see read).
func (d *DB) Page(ctx context.Context, ns, table string, after PageCursor, size int) (rs *ResultSet, next PageCursor, err error) {
	err = d.read(ctx, func(ctx context.Context) error {
		rs, next, err = d.page(ctx, ns, table, after, size)
		return err
	})
	if err != nil {
		return nil, PageCursor{}, err
	}
	return rs, next, nil
}

func (d *DB) page(ctx context.Context, ns, table string, after PageCursor, size int) (*ResultSet, PageCursor, error) {
	if size <= 0 {
		size = DefaultPageSize
	}
	keys, offsetOnly := after.KeyColumns, after.OffsetOnly
	if after.first() {
		pk, pkOffsetOnly, err := d.primaryKey(ctx, ns, table)
		if err != nil {
			return nil, PageCursor{}, err
		}
		keys, offsetOnly = OrderKeys(pk, pkOffsetOnly, after.Order)
	}
	after.KeyColumns, after.OffsetOnly = keys, offsetOnly
	q, args := pageQuery(d.flavor, ns, table, after, size+1)
	rs, err := d.query(ctx, q, args...)
	if err != nil {
		return nil, PageCursor{}, err
	}
	next := PageCursor{Order: after.Order, KeyColumns: keys, OffsetOnly: offsetOnly, Offset: after.Offset + min(len(rs.Rows), size)}
	if len(rs.Rows) <= size {
		next.Done = true
		return rs, next, nil
	}
	rs.Rows = rs.Rows[:size]
	if next.Keyset() {
		vals, ok := keyValues(rs.Fields, rs.Rows[size-1], keys)
		if !ok {
			// The key columns are not in the result (should not happen with
			// SELECT *): fall back to OFFSET paging.
			next.KeyColumns = nil
		}
		next.After = vals
	}
	return rs, next, nil
}

// primaryKey returns the primary-key columns in key order and whether the
// key can only order OFFSET pages (see PageCursor.OffsetOnly).
func (d *DB) primaryKey(ctx context.Context, ns, table string) ([]string, bool, error) {
	if d.flavor == Postgres {
		// Postgres infers each parameter's type from its key column, so
		// comparisons always match the sort order.
		keys, err := d.strings(ctx, pgPrimaryKeyQuery, ns, table)
		return keys, false, err
	}
	pairs, err := d.pairs(ctx, mysqlPrimaryKeyQuery, ns, table)
	if err != nil {
		return nil, false, err
	}
	keys := make([]string, len(pairs))
	offsetOnly := false
	for i, p := range pairs {
		keys[i] = p[0]
		if !mysqlKeysetType(p[1]) {
			offsetOnly = true
		}
	}
	return keys, offsetOnly, nil
}

// OrderKeys returns the columns pages in order o are sorted by, and
// whether they page with OFFSET, for a table whose primary key is pk
// (pkOffsetOnly: see PageCursor.OffsetOnly). The default order and an
// order by the key's first column use the key itself, so they keep keyset
// paging; any other column comes first, followed by the key's columns as
// tie-breakers so that pages do not overlap, and pages with OFFSET.
func OrderKeys(pk []string, pkOffsetOnly bool, o Order) ([]string, bool) {
	if o.IsZero() || len(pk) > 0 && pk[0] == o.Column {
		return pk, pkOffsetOnly
	}
	keys := []string{o.Column}
	for _, k := range pk {
		if k != o.Column {
			keys = append(keys, k)
		}
	}
	return keys, true
}

// pageQuery builds the Data view query: keyset paging ordered by the
// cursor's key when the table has a primary key (ORDER BY key with OFFSET
// when the key is OffsetOnly), else LIMIT / OFFSET in natural order. Every
// key column is sorted in the cursor's Order direction, so an index on
// the first column (which in InnoDB ends with the primary key) serves the
// whole ORDER BY, read backwards for DESC. Identifiers are quoted; key
// values are parameters.
func pageQuery(f Flavor, ns, table string, after PageCursor, limit int) (string, []any) {
	keys := after.KeyColumns
	desc := after.Order.Desc
	var b strings.Builder
	b.WriteString("SELECT * FROM ")
	b.WriteString(quoteIdent(f, ns))
	b.WriteByte('.')
	b.WriteString(quoteIdent(f, table))
	var args []any
	if len(keys) > 0 {
		if !after.OffsetOnly && len(after.After) == len(keys) {
			var pred string
			pred, args = keysetPredicate(f, keys, after.After, desc)
			b.WriteString(" WHERE ")
			b.WriteString(pred)
		}
		b.WriteString(" ORDER BY ")
		for i, k := range keys {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(quoteIdent(f, k))
			if desc {
				b.WriteString(" DESC")
			}
		}
		offset := 0
		if after.OffsetOnly {
			offset = after.Offset
		}
		b.WriteString(limitClause(limit, offset))
		return b.String(), args
	}
	b.WriteString(limitClause(limit, after.Offset))
	return b.String(), nil
}

// keysetPredicate returns "rows after vals in key order" (descending key
// order when desc is set: < instead of >). Postgres compares row values,
// which its planner turns into an index range scan; MySQL and MariaDB get
// the equivalent expanded form, which their range optimizer handles better
// than row comparisons:
//
//	(a > ?) OR (a = ? AND b > ?)
//
// Keyset paging only runs on primary keys, so no value is NULL.
func keysetPredicate(f Flavor, keys []string, vals []any, desc bool) (string, []any) {
	op := " > "
	if desc {
		op = " < "
	}
	if f == Postgres {
		cols := make([]string, len(keys))
		ph := make([]string, len(keys))
		for i, k := range keys {
			cols[i] = quoteIdent(f, k)
			ph[i] = placeholder(f, i+1)
		}
		return "(" + strings.Join(cols, ", ") + ")" + op + "(" + strings.Join(ph, ", ") + ")", vals
	}
	var (
		ors  []string
		args []any
	)
	for i := range keys {
		var ands []string
		for j := range i {
			ands = append(ands, quoteIdent(f, keys[j])+" = ?")
			args = append(args, vals[j])
		}
		ands = append(ands, quoteIdent(f, keys[i])+op+"?")
		args = append(args, vals[i])
		ors = append(ors, "("+strings.Join(ands, " AND ")+")")
	}
	return "(" + strings.Join(ors, " OR ") + ")", args
}

func limitClause(limit, offset int) string {
	s := " LIMIT " + strconv.Itoa(limit)
	if offset > 0 {
		s += " OFFSET " + strconv.Itoa(offset)
	}
	return s
}

// keyValues returns the values of the key columns in row.
func keyValues(fields []Field, row []any, keys []string) ([]any, bool) {
	out := make([]any, len(keys))
	for i, k := range keys {
		idx := fieldIndex(fields, k)
		if idx < 0 {
			return nil, false
		}
		out[i] = row[idx]
	}
	return out, true
}

func fieldIndex(fields []Field, name string) int {
	for i, f := range fields {
		if f.Name == name {
			return i
		}
	}
	// MySQL column names are case-insensitive.
	for i, f := range fields {
		if strings.EqualFold(f.Name, name) {
			return i
		}
	}
	return -1
}

// query runs q and reads every row, normalising values (see ResultSet).
func (d *DB) query(ctx context.Context, q string, args ...any) (*ResultSet, error) {
	start := time.Now()
	rows, err := d.on(ctx).QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	rs, err := readRows(d.flavor, rows)
	if err != nil {
		return nil, err
	}
	rs.Elapsed = time.Since(start)
	return rs, nil
}

func readRows(f Flavor, rows *sql.Rows) (*ResultSet, error) {
	rs, _, err := readRowsLimit(f, rows, 0)
	return rs, err
}

// readRowsLimit reads at most limit rows (limit <= 0: all) and reports
// whether more rows followed. It does not close rows.
func readRowsLimit(f Flavor, rows *sql.Rows, limit int) (*ResultSet, bool, error) {
	cts, err := rows.ColumnTypes()
	if err != nil {
		return nil, false, err
	}
	rs := &ResultSet{Fields: make([]Field, len(cts))}
	binary := make([]bool, len(cts))
	for i, ct := range cts {
		rs.Fields[i] = Field{Name: ct.Name(), Type: strings.ToUpper(ct.DatabaseTypeName())}
		binary[i] = isBinaryType(f, rs.Fields[i].Type)
	}
	for rows.Next() {
		if limit > 0 && len(rs.Rows) == limit {
			return rs, true, nil
		}
		vals := make([]any, len(cts))
		ptrs := make([]any, len(cts))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, false, err
		}
		for i, v := range vals {
			if b, ok := v.([]byte); ok && !binary[i] {
				vals[i] = string(b)
			}
		}
		rs.Rows = append(rs.Rows, vals)
	}
	return rs, false, rows.Err()
}

// isBinaryType reports whether a driver type name holds raw bytes rather
// than text.
func isBinaryType(f Flavor, typ string) bool {
	if f == Postgres {
		return typ == "BYTEA"
	}
	switch typ {
	case "BINARY", "VARBINARY", "BIT", "GEOMETRY", "VECTOR":
		return true
	}
	return strings.HasSuffix(typ, "BLOB")
}

// quoteIdent quotes an identifier for the engine, doubling embedded quote
// characters, so any name is safe to splice into SQL text.
func quoteIdent(f Flavor, s string) string {
	if f == Postgres {
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return "`" + strings.ReplaceAll(s, "`", "``") + "`"
}

// placeholder returns the n-th (1-based) parameter placeholder.
func placeholder(f Flavor, n int) string {
	if f == Postgres {
		return "$" + strconv.Itoa(n)
	}
	return "?"
}

// placeholders returns n comma-separated placeholders starting at the
// first parameter.
func placeholders(f Flavor, n int) string {
	ph := make([]string, n)
	for i := range ph {
		ph[i] = placeholder(f, i+1)
	}
	return strings.Join(ph, ", ")
}
