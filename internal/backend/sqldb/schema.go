package sqldb

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
)

// AllNamespaces asks Tables for every non-system namespace.
const AllNamespaces = "*"

// ErrNotFound is returned when a table does not exist (any more).
var ErrNotFound = errors.New("table not found")

// Table kinds, as shown in the Tables list.
const (
	KindTable       = "table"
	KindPartitioned = "partitioned"
	KindView        = "view"
	KindMatView     = "matview"
	KindForeign     = "foreign"
	KindSequence    = "sequence"
)

// Table is one entry of the Tables list.
type Table struct {
	Namespace string
	Name      string
	Kind      string
	// Rows is the planner's row estimate; -1 when unknown (views, never
	// analysed tables).
	Rows int64
	// Size is the total size in bytes (data, indexes, TOAST); -1 when
	// unknown (views).
	Size int64
}

// Key roles of a column, derived from indexes and foreign keys.
const (
	KeyPrimary = "PK"
	KeyUnique  = "uq"
	KeyForeign = "fk"
	KeyIndex   = "ix"
)

// Column describes one table column.
type Column struct {
	Name     string
	Type     string
	Nullable bool
	// Default is the default expression as the server prints it; empty
	// when the column has none.
	Default string
	// Extra holds identity / auto-increment / generated-column details.
	Extra string
	// Key lists the column's key roles (KeyPrimary, KeyUnique, KeyForeign,
	// KeyIndex) in that order.
	Key []string
}

// Index describes one index.
type Index struct {
	Name string
	// Columns are column names, or expressions for expression indexes.
	Columns []string
	Primary bool
	Unique  bool
	// Method is the access method in lower case (btree, hash, gin, …).
	Method string
}

// ForeignKey is one foreign-key constraint, from the referencing table
// (Namespace.Table) to the referenced one (RefNamespace.RefTable).
type ForeignKey struct {
	Name         string
	Namespace    string
	Table        string
	Columns      []string
	RefNamespace string
	RefTable     string
	RefColumns   []string
}

// TableDetail is everything the Tables side panel shows.
type TableDetail struct {
	Table
	Columns []Column
	Indexes []Index
	// ForeignKeys are the table's own constraints (outgoing).
	ForeignKeys []ForeignKey
	// ReferencedBy are other tables' constraints pointing at this table.
	ReferencedBy []ForeignKey
}

// DDL is a table definition.
type DDL struct {
	SQL string
	// Reconstructed is set when the server has no SHOW CREATE TABLE and the
	// definition was rebuilt from the catalog (Postgres).
	Reconstructed bool
}

// DefaultNamespace implements Browser.
func (d *DB) DefaultNamespace() string {
	if d.flavor == Postgres {
		return pgDefaultSchema
	}
	return d.defaultNS
}

// The Browser methods run as reads (see read): cancelling their context
// stops them on the server, KILL QUERY included on MySQL / MariaDB.

// Namespaces implements Browser.
func (d *DB) Namespaces(ctx context.Context, includeSystem bool) (out []string, err error) {
	err = d.read(ctx, func(ctx context.Context) error {
		out, err = d.namespaces(ctx, includeSystem)
		return err
	})
	return out, err
}

func (d *DB) namespaces(ctx context.Context, includeSystem bool) ([]string, error) {
	q, system := mysqlNamespacesQuery, isMySQLSystemDatabase
	if d.flavor == Postgres {
		q, system = pgNamespacesQuery, isPostgresSystemSchema
	}
	all, err := d.strings(ctx, q)
	if err != nil {
		return nil, err
	}
	if includeSystem {
		return all, nil
	}
	return slices.DeleteFunc(all, system), nil
}

// Tables implements Browser.
func (d *DB) Tables(ctx context.Context, ns string) (out []Table, err error) {
	err = d.read(ctx, func(ctx context.Context) error {
		out, err = d.tables(ctx, ns)
		return err
	})
	return out, err
}

func (d *DB) tables(ctx context.Context, ns string) ([]Table, error) {
	namespaces := []string{ns}
	if ns == AllNamespaces {
		var err error
		if namespaces, err = d.namespaces(ctx, false); err != nil {
			return nil, err
		}
		if len(namespaces) == 0 {
			return nil, nil
		}
	}
	if d.flavor == Postgres {
		return d.pgTables(ctx, namespaces)
	}
	return d.mysqlTables(ctx, namespaces)
}

// Describe implements Browser.
func (d *DB) Describe(ctx context.Context, ns, table string) (det *TableDetail, err error) {
	err = d.read(ctx, func(ctx context.Context) error {
		if d.flavor == Postgres {
			det, err = d.pgDescribe(ctx, ns, table)
		} else {
			det, err = d.mysqlDescribe(ctx, ns, table)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	assignKeys(det)
	return det, nil
}

// DDL implements Browser.
func (d *DB) DDL(ctx context.Context, ns, table string) (ddl DDL, err error) {
	err = d.read(ctx, func(ctx context.Context) error {
		if d.flavor == Postgres {
			ddl, err = d.pgDDL(ctx, ns, table)
		} else {
			ddl, err = d.mysqlDDL(ctx, ns, table)
		}
		return err
	})
	return ddl, err
}

// OrderIndex implements Browser. The Data view sorts by the column and
// then by the primary key (see OrderKeys), so an index serves the order
// when it holds those columns in that order: its parts, followed on InnoDB
// by the primary-key columns every secondary index ends with. On
// Postgres an index that only starts with the column serves it too when
// the runs of equal values are small (pgSmallRuns): the planner sorts
// each run by the key on the way.
func (d *DB) OrderIndex(ctx context.Context, ns, table, column string) (name string, err error) {
	err = d.read(ctx, func(ctx context.Context) error {
		pk, _, err := d.primaryKey(ctx, ns, table)
		if err != nil {
			return err
		}
		keys, _ := OrderKeys(pk, false, Order{Column: column})
		parts, appendPK, err := d.orderIndexParts(ctx, ns, table)
		if err != nil {
			return err
		}
		if name = servingIndex(parts, keys, appendPK); name != "" || d.flavor != Postgres {
			return nil
		}
		lead, unique := leadingIndex(parts, column)
		if lead == "" {
			return nil
		}
		small, err := d.pgSmallRuns(ctx, ns, table, column, unique)
		if small {
			name = lead
		}
		return err
	})
	return name, err
}

// indexPart is one key column of an index as OrderIndex reads it.
type indexPart struct {
	index           string
	primary, unique bool
	// column is the column's name, or "" when the part cannot return rows
	// in a plain ORDER BY of a column (an expression, a prefix, another
	// operator class, collation or NULLS placement).
	column string
	desc   bool
}

// orderIndexParts reads the parts of the indexes that can return rows in
// order, and whether the engine appends the primary key to secondary
// indexes (InnoDB).
func (d *DB) orderIndexParts(ctx context.Context, ns, table string) ([]indexPart, bool, error) {
	q := mysqlOrderIndexPartsQuery
	switch d.flavor {
	case Postgres:
		q = pgOrderIndexPartsQuery
	case MariaDB:
		q = mariadbOrderIndexPartsQuery
	}
	rows, err := d.on(ctx).QueryContext(ctx, q, ns, table)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = rows.Close() }()
	var (
		parts    []indexPart
		appendPK bool
	)
	for rows.Next() {
		var p indexPart
		if d.flavor == Postgres {
			err = rows.Scan(&p.index, &p.primary, &p.unique, &p.column, &p.desc)
		} else {
			var engine sql.NullString
			err = rows.Scan(&p.index, &p.unique, &p.column, &p.desc, &engine)
			p.primary = p.index == "PRIMARY"
			appendPK = strings.EqualFold(engine.String, "InnoDB")
		}
		if err != nil {
			return nil, false, err
		}
		parts = append(parts, p)
	}
	return parts, appendPK, rows.Err()
}

// splitParts groups parts (ordered by index) per index.
func splitParts(parts []indexPart) [][]indexPart {
	var out [][]indexPart
	for i, p := range parts {
		if i == 0 || p.index != parts[i-1].index {
			out = append(out, nil)
		}
		out[len(out)-1] = append(out[len(out)-1], p)
	}
	return out
}

// servingIndex returns the first index that holds rows in keys order,
// read forwards or backwards: its parts — followed, when appendPK is set,
// by the primary-key parts it lacks, as InnoDB stores every secondary
// index — start with keys, all stored in one direction.
func servingIndex(parts []indexPart, keys []string, appendPK bool) string {
	if len(keys) == 0 {
		return ""
	}
	groups := splitParts(parts)
	var pk []indexPart
	for _, g := range groups {
		if g[0].primary {
			pk = g
		}
	}
	for _, g := range groups {
		cols := g
		if appendPK && !g[0].primary {
			cols = slices.Clone(g)
			for _, p := range pk {
				if !slices.ContainsFunc(g, func(q indexPart) bool { return q.column == p.column }) {
					cols = append(cols, p)
				}
			}
		}
		if len(cols) < len(keys) {
			continue
		}
		ok := true
		for i, k := range keys {
			if cols[i].column != k || cols[i].desc != cols[0].desc {
				ok = false
				break
			}
		}
		if ok {
			return g[0].index
		}
	}
	return ""
}

// leadingIndex returns the first index whose first part is column, and
// whether it is unique.
func leadingIndex(parts []indexPart, column string) (string, bool) {
	for _, g := range splitParts(parts) {
		if g[0].column == column {
			return g[0].index, g[0].unique
		}
	}
	return "", false
}

// strings runs a query returning one text column.
func (d *DB) strings(ctx context.Context, q string, args ...any) ([]string, error) {
	rows, err := d.on(ctx).QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// assignKeys derives each column's key roles from the indexes and the
// outgoing foreign keys.
func assignKeys(det *TableDetail) {
	roles := map[string]map[string]bool{}
	mark := func(col, role string) {
		if roles[col] == nil {
			roles[col] = map[string]bool{}
		}
		roles[col][role] = true
	}
	for _, ix := range det.Indexes {
		role := KeyIndex
		switch {
		case ix.Primary:
			role = KeyPrimary
		case ix.Unique:
			role = KeyUnique
		}
		for _, c := range ix.Columns {
			mark(c, role)
		}
	}
	for _, fk := range det.ForeignKeys {
		for _, c := range fk.Columns {
			mark(c, KeyForeign)
		}
	}
	for i := range det.Columns {
		r := roles[det.Columns[i].Name]
		var key []string
		for _, role := range []string{KeyPrimary, KeyUnique, KeyForeign, KeyIndex} {
			if r[role] {
				key = append(key, role)
			}
		}
		det.Columns[i].Key = key
	}
}

// groupForeignKeys splits per-column foreign-key rows (ordered by
// constraint and position) into constraints going out of ns.table and
// constraints pointing at it. A self-reference appears in both.
func groupForeignKeys(rows []fkRow, ns, table string) (out, in []ForeignKey) {
	var cur *ForeignKey
	var all []ForeignKey
	for _, r := range rows {
		if cur == nil || cur.Name != r.name || cur.Namespace != r.ns || cur.Table != r.table {
			all = append(all, ForeignKey{
				Name: r.name, Namespace: r.ns, Table: r.table,
				RefNamespace: r.refNS, RefTable: r.refTable,
			})
			cur = &all[len(all)-1]
		}
		cur.Columns = append(cur.Columns, r.col)
		cur.RefColumns = append(cur.RefColumns, r.refCol)
	}
	for _, fk := range all {
		if fk.Namespace == ns && fk.Table == table {
			out = append(out, fk)
		}
		if fk.RefNamespace == ns && fk.RefTable == table {
			in = append(in, fk)
		}
	}
	return out, in
}

// fkRow is one column pair of a foreign key as read from the catalog.
type fkRow struct {
	name, ns, table, col, refNS, refTable, refCol string
}

// groupIndexes merges per-column index rows (ordered by index and
// position) into indexes.
func groupIndexes(rows []indexRow) []Index {
	var out []Index
	for _, r := range rows {
		if len(out) == 0 || out[len(out)-1].Name != r.name {
			out = append(out, Index{Name: r.name, Primary: r.primary, Unique: r.unique, Method: r.method})
		}
		ix := &out[len(out)-1]
		ix.Columns = append(ix.Columns, r.col)
	}
	return out
}

// indexRow is one column of an index as read from the catalog.
type indexRow struct {
	name            string
	primary, unique bool
	method, col     string
}
