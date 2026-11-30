package sqldb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

// pgVersionQuery returns the server version. Checked against Postgres 13–17.
const pgVersionQuery = `SHOW server_version`

// pgReadOnlyOption makes every transaction of the session read-only. It is
// sent as a startup parameter through `options`. Checked against 13–17.
const pgReadOnlyOption = "-c default_transaction_read_only=on"

func openPostgres(c *config.Connection, password secret.Value, timeout time.Duration) (*sql.DB, error) {
	cfg, err := postgresConfig(c, password, timeout)
	if err != nil {
		return nil, err
	}
	return stdlib.OpenDB(*cfg), nil
}

func postgresConfig(c *config.Connection, password secret.Value, timeout time.Duration) (*pgx.ConnConfig, error) {
	u, err := url.Parse(c.URL)
	if err != nil {
		return nil, errors.New("postgres: url does not parse")
	}
	urlPassword := c.URLPassword()
	u.Scheme = "postgres"
	if u.User != nil {
		// Keep the password out of the string handed to pgx.
		u.User = url.User(u.User.Username())
	}
	cfg, err := pgx.ParseConfig(u.String())
	if err != nil {
		return nil, err
	}
	switch {
	case !password.IsEmpty():
		cfg.Password = password.Reveal()
	case urlPassword != "":
		cfg.Password = urlPassword
	}
	cfg.ConnectTimeout = timeout
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = map[string]string{}
	}
	if _, ok := cfg.RuntimeParams["application_name"]; !ok {
		cfg.RuntimeParams["application_name"] = "lode"
	}
	if c.IsReadOnly() {
		opts := strings.TrimSpace(cfg.RuntimeParams["options"] + " " + pgReadOnlyOption)
		cfg.RuntimeParams["options"] = opts
	}
	return cfg, nil
}

// pgDefaultSchema is the schema the Tables tab opens with (SPEC §6.4).
const pgDefaultSchema = "public"

// pgSystemSchemas are hidden unless the user asks for system schemas.
// Temporary schemas (pg_temp_N, pg_toast_temp_N) are never listed.
var pgSystemSchemas = []string{"information_schema", "pg_catalog", "pg_toast"}

func isPostgresSystemSchema(s string) bool { return slices.Contains(pgSystemSchemas, s) }

// pgRelation resolves the relation named by $1 (schema) and $2 (name)
// without building SQL from the names; NULL when it does not exist.
// Checked against Postgres 13–17.
const pgRelation = `to_regclass(format('%I.%I', $1::text, $2::text))`

// pgNamespacesQuery lists the schemas the user may use, except temporary
// ones. Checked against Postgres 13–17.
const pgNamespacesQuery = `
SELECT n.nspname
FROM pg_namespace n
WHERE has_schema_privilege(n.oid, 'USAGE')
  AND n.nspname NOT LIKE 'pg\_temp\_%'
  AND n.nspname NOT LIKE 'pg\_toast\_temp\_%'
ORDER BY n.nspname`

// pgTablesQuery lists tables, partitioned tables, views, materialised views
// and foreign tables of the schemas in $1 (text[]) with the planner's row
// estimate (-1, or 0 before Postgres 14, when never analysed) and total
// size. Checked against Postgres 13–17.
const pgTablesQuery = `
SELECT n.nspname, c.relname, c.relkind::text, c.reltuples::bigint,
       CASE WHEN c.relkind IN ('r', 'm') THEN pg_total_relation_size(c.oid) END
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = ANY($1) AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
ORDER BY n.nspname, c.relname`

// pgRelationQuery returns kind, row estimate and total size of one
// relation. Checked against Postgres 13–17.
const pgRelationQuery = `
SELECT c.relkind::text, c.reltuples::bigint,
       CASE WHEN c.relkind IN ('r', 'm') THEN pg_total_relation_size(c.oid) END
FROM pg_class c
WHERE c.oid = ` + pgRelation

// pgColumnsQuery lists a relation's columns: name, quoted name, type, NOT
// NULL, default (or generation) expression, identity (empty, 'a' or 'd')
// and generated (empty or 's'). Checked against Postgres 13–17.
const pgColumnsQuery = `
SELECT a.attname, quote_ident(a.attname), format_type(a.atttypid, a.atttypmod), a.attnotnull,
       COALESCE(pg_get_expr(d.adbin, d.adrelid), ''), a.attidentity::text, a.attgenerated::text
FROM pg_attribute a
LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
WHERE a.attrelid = ` + pgRelation + ` AND a.attnum > 0 AND NOT a.attisdropped
ORDER BY a.attnum`

// pgIndexesQuery lists a relation's indexes, one row per key column
// (INCLUDE columns excluded), primary key first. Expression columns come
// back as their expression. Checked against Postgres 13–17.
const pgIndexesQuery = `
SELECT ic.relname, ix.indisprimary, ix.indisunique, am.amname,
       COALESCE(a.attname, pg_get_indexdef(ix.indexrelid, k.ord::int, true))
FROM pg_index ix
JOIN pg_class ic ON ic.oid = ix.indexrelid
JOIN pg_am am ON am.oid = ic.relam
CROSS JOIN LATERAL unnest(ix.indkey::int2[]) WITH ORDINALITY AS k(attnum, ord)
LEFT JOIN pg_attribute a ON a.attrelid = ix.indrelid AND a.attnum = k.attnum AND k.attnum > 0
WHERE ix.indrelid = ` + pgRelation + ` AND k.ord <= ix.indnkeyatts
ORDER BY ix.indisprimary DESC, ic.relname, k.ord`

// pgForeignKeysQuery lists foreign keys from and to a relation, one row per
// column pair. Constraints cloned onto partitions are skipped. Checked
// against Postgres 13–17.
const pgForeignKeysQuery = `
SELECT con.conname, sn.nspname, sc.relname, sa.attname, tn.nspname, tc.relname, ta.attname
FROM pg_constraint con
JOIN pg_class sc ON sc.oid = con.conrelid
JOIN pg_namespace sn ON sn.oid = sc.relnamespace
JOIN pg_class tc ON tc.oid = con.confrelid
JOIN pg_namespace tn ON tn.oid = tc.relnamespace
CROSS JOIN LATERAL unnest(con.conkey, con.confkey) WITH ORDINALITY AS k(src, dst, ord)
JOIN pg_attribute sa ON sa.attrelid = con.conrelid AND sa.attnum = k.src
JOIN pg_attribute ta ON ta.attrelid = con.confrelid AND ta.attnum = k.dst
WHERE con.contype = 'f' AND con.conparentid = 0
  AND (con.conrelid = ` + pgRelation + ` OR con.confrelid = ` + pgRelation + `)
ORDER BY sn.nspname, sc.relname, con.conname, k.ord`

// pgPrimaryKeyQuery returns the primary-key columns in key order; INCLUDE
// columns are not part of the key and would defeat the index. Checked
// against Postgres 13–17.
const pgPrimaryKeyQuery = `
SELECT a.attname
FROM pg_index ix
CROSS JOIN LATERAL unnest(ix.indkey::int2[]) WITH ORDINALITY AS k(attnum, ord)
JOIN pg_attribute a ON a.attrelid = ix.indrelid AND a.attnum = k.attnum
WHERE ix.indrelid = ` + pgRelation + ` AND ix.indisprimary AND k.ord <= ix.indnkeyatts
ORDER BY k.ord`

// pgDDLRelationQuery returns what the reconstructed DDL needs about the
// relation itself: kind, quoted qualified name, partition key and view
// definition. Checked against Postgres 13–17.
const pgDDLRelationQuery = `
SELECT c.relkind::text, quote_ident(n.nspname) || '.' || quote_ident(c.relname),
       COALESCE(pg_get_partkeydef(c.oid), ''),
       CASE WHEN c.relkind IN ('v', 'm') THEN pg_get_viewdef(c.oid, true) ELSE '' END
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.oid = ` + pgRelation

// pgConstraintsQuery returns the table constraints for the reconstructed
// DDL (primary key, unique, foreign key, check, exclusion). Checked against
// Postgres 13–17.
const pgConstraintsQuery = `
SELECT quote_ident(con.conname), pg_get_constraintdef(con.oid, true)
FROM pg_constraint con
WHERE con.conrelid = ` + pgRelation + ` AND con.contype IN ('p', 'u', 'f', 'c', 'x')
ORDER BY CASE con.contype WHEN 'p' THEN 0 WHEN 'u' THEN 1 WHEN 'f' THEN 2 WHEN 'c' THEN 3 ELSE 4 END, con.conname`

// pgIndexDefsQuery returns CREATE INDEX statements for the indexes that do
// not back a constraint (those are part of the constraint definitions).
// Checked against Postgres 13–17.
const pgIndexDefsQuery = `
SELECT pg_get_indexdef(ix.indexrelid)
FROM pg_index ix
JOIN pg_class ic ON ic.oid = ix.indexrelid
WHERE ix.indrelid = ` + pgRelation + `
  AND NOT EXISTS (
    SELECT 1 FROM pg_constraint con
    WHERE con.conindid = ix.indexrelid AND con.conrelid = ix.indrelid AND con.contype IN ('p', 'u', 'x'))
ORDER BY ic.relname`

// pgForeignTableQuery returns the server and the OPTIONS list of a foreign
// table for the reconstructed DDL. Checked against Postgres 13–17.
const pgForeignTableQuery = `
SELECT quote_ident(s.srvname),
       COALESCE((SELECT string_agg(quote_ident(split_part(o, '=', 1)) || ' ' || quote_literal(substr(o, strpos(o, '=') + 1)), ', ')
                 FROM unnest(ft.ftoptions) AS o), '')
FROM pg_foreign_table ft
JOIN pg_foreign_server s ON s.oid = ft.ftserver
WHERE ft.ftrelid = ` + pgRelation

// pgReconstructedHeader labels the Postgres DDL (SPEC §6.4).
const pgReconstructedHeader = "-- Reconstructed by lode from the system catalog (columns,\n" +
	"-- pg_get_constraintdef, pg_get_indexdef); this is not pg_dump output.\n"

func pgKind(relkind string) string {
	switch relkind {
	case "p":
		return KindPartitioned
	case "v":
		return KindView
	case "m":
		return KindMatView
	case "f":
		return KindForeign
	default:
		return KindTable
	}
}

// pgRows maps reltuples to a row estimate: -1 (unknown) for relations
// without own rows or never analysed.
func pgRows(kind string, reltuples int64) int64 {
	switch kind {
	case KindView, KindForeign, KindPartitioned:
		return -1
	}
	return reltuples
}

func (d *DB) pgTables(ctx context.Context, schemas []string) ([]Table, error) {
	rows, err := d.db.QueryContext(ctx, pgTablesQuery, schemas)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Table
	for rows.Next() {
		var (
			t       Table
			relkind string
			size    sql.NullInt64
		)
		if err := rows.Scan(&t.Namespace, &t.Name, &relkind, &t.Rows, &size); err != nil {
			return nil, err
		}
		t.Kind = pgKind(relkind)
		t.Rows = pgRows(t.Kind, t.Rows)
		t.Size = nullInt(size)
		out = append(out, t)
	}
	return out, rows.Err()
}

// pgColumn is a column as read for Describe and DDL.
type pgColumn struct {
	name, quoted, typ, def, identity, generated string
	notNull                                     bool
}

func (d *DB) pgColumns(ctx context.Context, ns, table string) ([]pgColumn, error) {
	rows, err := d.db.QueryContext(ctx, pgColumnsQuery, ns, table)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []pgColumn
	for rows.Next() {
		var c pgColumn
		if err := rows.Scan(&c.name, &c.quoted, &c.typ, &c.notNull, &c.def, &c.identity, &c.generated); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (d *DB) pgDescribe(ctx context.Context, ns, table string) (*TableDetail, error) {
	det := &TableDetail{Table: Table{Namespace: ns, Name: table}}
	var (
		relkind string
		size    sql.NullInt64
	)
	err := d.db.QueryRowContext(ctx, pgRelationQuery, ns, table).Scan(&relkind, &det.Rows, &size)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	det.Kind = pgKind(relkind)
	det.Rows = pgRows(det.Kind, det.Rows)
	det.Size = nullInt(size)

	cols, err := d.pgColumns(ctx, ns, table)
	if err != nil {
		return nil, err
	}
	for _, c := range cols {
		col := Column{Name: c.name, Type: c.typ, Nullable: !c.notNull, Default: c.def}
		switch {
		case c.generated == "s":
			col.Default = ""
			col.Extra = "generated as (" + c.def + ") stored"
		case c.identity == "a":
			col.Extra = "identity always"
		case c.identity == "d":
			col.Extra = "identity by default"
		}
		det.Columns = append(det.Columns, col)
	}

	if det.Indexes, err = d.pgIndexes(ctx, ns, table); err != nil {
		return nil, err
	}
	fks, err := d.pgForeignKeys(ctx, ns, table)
	if err != nil {
		return nil, err
	}
	det.ForeignKeys, det.ReferencedBy = groupForeignKeys(fks, ns, table)
	return det, nil
}

func (d *DB) pgIndexes(ctx context.Context, ns, table string) ([]Index, error) {
	rows, err := d.db.QueryContext(ctx, pgIndexesQuery, ns, table)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ixs []indexRow
	for rows.Next() {
		var r indexRow
		if err := rows.Scan(&r.name, &r.primary, &r.unique, &r.method, &r.col); err != nil {
			return nil, err
		}
		ixs = append(ixs, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return groupIndexes(ixs), nil
}

func (d *DB) pgForeignKeys(ctx context.Context, ns, table string) ([]fkRow, error) {
	rows, err := d.db.QueryContext(ctx, pgForeignKeysQuery, ns, table)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []fkRow
	for rows.Next() {
		var r fkRow
		if err := rows.Scan(&r.name, &r.ns, &r.table, &r.col, &r.refNS, &r.refTable, &r.refCol); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// pgDDL rebuilds a CREATE statement from the catalog: Postgres has no
// SHOW CREATE TABLE.
func (d *DB) pgDDL(ctx context.Context, ns, table string) (DDL, error) {
	var relkind, name, partKey, viewDef string
	err := d.db.QueryRowContext(ctx, pgDDLRelationQuery, ns, table).Scan(&relkind, &name, &partKey, &viewDef)
	if errors.Is(err, sql.ErrNoRows) {
		return DDL{}, ErrNotFound
	}
	if err != nil {
		return DDL{}, err
	}
	var b strings.Builder
	b.WriteString(pgReconstructedHeader)
	switch relkind {
	case "v":
		fmt.Fprintf(&b, "CREATE VIEW %s AS\n%s\n", name, strings.TrimRight(viewDef, "\n"))
		return DDL{SQL: b.String(), Reconstructed: true}, nil
	case "m":
		fmt.Fprintf(&b, "CREATE MATERIALIZED VIEW %s AS\n%s\n", name, strings.TrimRight(viewDef, "\n"))
	default:
		cols, err := d.pgColumns(ctx, ns, table)
		if err != nil {
			return DDL{}, err
		}
		cons, err := d.pairs(ctx, pgConstraintsQuery, ns, table)
		if err != nil {
			return DDL{}, err
		}
		suffix := ""
		switch {
		case partKey != "":
			suffix = " PARTITION BY " + partKey
		case relkind == "f":
			fs, err := d.pairs(ctx, pgForeignTableQuery, ns, table)
			if err != nil {
				return DDL{}, err
			}
			if len(fs) == 1 {
				suffix = " SERVER " + fs[0][0]
				if fs[0][1] != "" {
					suffix += " OPTIONS (" + fs[0][1] + ")"
				}
			}
		}
		b.WriteString(pgCreateTable(relkind, name, suffix, cols, cons))
	}
	idx, err := d.strings(ctx, pgIndexDefsQuery, ns, table)
	if err != nil {
		return DDL{}, err
	}
	if len(idx) > 0 {
		b.WriteString("\n")
		for _, s := range idx {
			b.WriteString(s + ";\n")
		}
	}
	return DDL{SQL: b.String(), Reconstructed: true}, nil
}

// pgCreateTable renders CREATE [FOREIGN] TABLE from catalog rows. cons are
// (quoted name, definition) pairs; suffix follows the column list
// (PARTITION BY …, SERVER … OPTIONS (…)).
func pgCreateTable(relkind, name, suffix string, cols []pgColumn, cons [][2]string) string {
	create := "CREATE TABLE"
	if relkind == "f" {
		create = "CREATE FOREIGN TABLE"
	}
	defs := make([]string, 0, len(cols)+len(cons))
	for _, c := range cols {
		defs = append(defs, pgColumnDef(c))
	}
	for _, c := range cons {
		defs = append(defs, "CONSTRAINT "+c[0]+" "+c[1])
	}
	return create + " " + name + " (\n    " + strings.Join(defs, ",\n    ") + "\n)" + suffix + ";\n"
}

func pgColumnDef(c pgColumn) string {
	s := c.quoted + " " + c.typ
	switch {
	case c.generated == "s":
		s += " GENERATED ALWAYS AS (" + c.def + ") STORED"
	case c.identity == "a":
		s += " GENERATED ALWAYS AS IDENTITY"
	case c.identity == "d":
		s += " GENERATED BY DEFAULT AS IDENTITY"
	case c.def != "":
		s += " DEFAULT " + c.def
	}
	if c.notNull {
		s += " NOT NULL"
	}
	return s
}

// pairs runs a query returning two text columns.
func (d *DB) pairs(ctx context.Context, q string, args ...any) ([][2]string, error) {
	rows, err := d.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out [][2]string
	for rows.Next() {
		var p [2]string
		if err := rows.Scan(&p[0], &p[1]); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func nullInt(n sql.NullInt64) int64 {
	if !n.Valid {
		return -1
	}
	return n.Int64
}
