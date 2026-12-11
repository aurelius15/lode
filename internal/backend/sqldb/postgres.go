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
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgconn/ctxwatch"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

// pgVersionQuery returns the server version. Checked against Postgres 13–17.
const pgVersionQuery = `SHOW server_version`

// pgReadOnlyOption makes every transaction of the session read-only. It is
// sent as a startup parameter through `options`. Checked against 13–17.
const pgReadOnlyOption = "-c default_transaction_read_only=on"

// pgCancelGrace is how long a cancelled statement may take to stop before
// the connection is closed.
const pgCancelGrace = 3 * time.Second

// Prefixes that turn a query into the statement showing its plan
// (Explain): EXPLAIN in text format, and with ANALYZE the actual rows,
// times and buffers (the query runs; its rows are discarded). Checked
// against Postgres 17 by the integration tests; the options are
// Postgres 9.0's, so 13–16 take them too.
const (
	pgExplain        = `EXPLAIN (FORMAT TEXT) `
	pgExplainAnalyze = `EXPLAIN (ANALYZE, BUFFERS, FORMAT TEXT) `
)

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
	// Cancelling a context sends a cancel request so the server stops the
	// statement (pgx's default only closes the connection, leaving the
	// statement running); the connection is closed if the server does not
	// answer within pgCancelGrace.
	cfg.BuildContextWatcherHandler = func(pc *pgconn.PgConn) ctxwatch.Handler {
		return &pgconn.CancelRequestContextWatcherHandler{Conn: pc, DeadlineDelay: pgCancelGrace}
	}
	cfg.Tracer = pgTracer{}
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
// estimate (-1, or 0 before Postgres 14, when never analysed), relpages,
// the server version number (see pgRows) and total size. Checked against
// Postgres 13–17.
const pgTablesQuery = `
SELECT n.nspname, c.relname, c.relkind::text, c.reltuples::bigint, c.relpages::bigint,
       current_setting('server_version_num')::int,
       CASE WHEN c.relkind IN ('r', 'm') THEN pg_total_relation_size(c.oid) END
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = ANY($1) AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
ORDER BY n.nspname, c.relname`

// pgCatalogQuery lists the tables, partitioned tables, views,
// materialised views and foreign tables of every schema the user may use
// (system schemas included, temporary ones and partitions left out) for
// the Query editor's completion; $1 is the row limit. Checked against
// Postgres 13–17.
const pgCatalogQuery = `
SELECT n.nspname, c.relname, c.relkind::text
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r', 'p', 'v', 'm', 'f')
  AND NOT c.relispartition
  AND has_schema_privilege(n.oid, 'USAGE')
  AND n.nspname NOT LIKE 'pg\_temp\_%'
  AND n.nspname NOT LIKE 'pg\_toast\_temp\_%'
ORDER BY n.nspname, c.relname
LIMIT $1`

// pgSearchPathQuery lists the schemas unqualified names resolve in, in
// order: the existing schemas of search_path plus the implicit pg_catalog
// (and the session's temporary schema, which has no tables lode can
// complete). Checked against Postgres 13–17.
const pgSearchPathQuery = `
SELECT s FROM unnest(current_schemas(true)) WITH ORDINALITY AS t(s, i) ORDER BY i`

// pgRelationQuery returns kind, row estimate, relpages, server version
// number and total size of one relation. Checked against Postgres 13–17.
const pgRelationQuery = `
SELECT c.relkind::text, c.reltuples::bigint, c.relpages::bigint,
       current_setting('server_version_num')::int,
       CASE WHEN c.relkind IN ('r', 'm') THEN pg_total_relation_size(c.oid) END
FROM pg_class c
WHERE c.oid = ` + pgRelation

// pgColumnsQuery lists a relation's columns: name, quoted name, type, NOT
// NULL, default (or generation) expression, identity (empty, 'a' or 'd'),
// generated (empty or 's'), whether the column is defined locally (not
// only inherited) and its collation when it differs from the type's
// default. Checked against Postgres 13–17.
const pgColumnsQuery = `
SELECT a.attname, quote_ident(a.attname), format_type(a.atttypid, a.atttypmod), a.attnotnull,
       COALESCE(pg_get_expr(d.adbin, d.adrelid), ''), a.attidentity::text, a.attgenerated::text,
       a.attislocal,
       CASE WHEN a.attcollation <> 0 AND a.attcollation <> t.typcollation
            THEN quote_ident(cn.nspname) || '.' || quote_ident(co.collname) ELSE '' END
FROM pg_attribute a
JOIN pg_type t ON t.oid = a.atttypid
LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
LEFT JOIN pg_collation co ON co.oid = a.attcollation
LEFT JOIN pg_namespace cn ON cn.oid = co.collnamespace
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

// pgOrderIndexPartsQuery lists the key columns of the relation's ($1, $2)
// indexes that can return rows in order — valid, non-partial indexes of an
// access method that returns ordered rows (btree) — one row per key column
// in index order, primary key first, then unique indexes: index name,
// primary, unique, the column's name when the part sorts like a plain
// ORDER BY of it (the type's default operator class, the column's
// collation, NULLS LAST ascending or NULLS FIRST descending; empty otherwise
// and for expressions) and whether it is stored descending. Partitioned
// tables report their partitioned indexes. Checked against Postgres 13–17.
const pgOrderIndexPartsQuery = `
SELECT ic.relname, ix.indisprimary, ix.indisunique,
       CASE WHEN oc.opcdefault AND ix.indcollation[k.ord::int - 1] = a.attcollation
                 AND ix.indoption[k.ord::int - 1] IN (0, 3)
            THEN a.attname::text ELSE '' END,
       ix.indoption[k.ord::int - 1] = 3
FROM pg_index ix
JOIN pg_class ic ON ic.oid = ix.indexrelid
CROSS JOIN LATERAL unnest(ix.indkey::int2[]) WITH ORDINALITY AS k(attnum, ord)
JOIN pg_opclass oc ON oc.oid = ix.indclass[k.ord::int - 1]
LEFT JOIN pg_attribute a ON a.attrelid = ix.indrelid AND a.attnum = k.attnum AND k.attnum > 0
WHERE ix.indrelid = ` + pgRelation + `
  AND ix.indisvalid AND ix.indpred IS NULL
  AND pg_indexam_has_property(ic.relam, 'can_order')
  AND k.ord <= ix.indnkeyatts
ORDER BY ix.indisprimary DESC, ix.indisunique DESC, ic.relname, k.ord`

// pgOrderRunQuery returns what bounds the runs of rows sharing one value
// of column $3 of the relation ($1, $2): NOT NULL, the planner's row
// estimate, and from its statistics (NULL when never analysed) the
// distinct values (negative: a fraction of the rows), the NULL fraction and
// the frequency of the most common value. Partitioned tables use their
// inherited statistics. Checked against Postgres 13–17.
const pgOrderRunQuery = `
SELECT a.attnotnull, c.reltuples::float8, s.n_distinct::float8, s.null_frac::float8,
       s.most_common_freqs[1]::float8
FROM pg_class c
JOIN pg_attribute a ON a.attrelid = c.oid AND a.attname = $3::text AND NOT a.attisdropped
LEFT JOIN LATERAL (
    SELECT st.n_distinct, st.null_frac, st.most_common_freqs
    FROM pg_stats st
    WHERE st.schemaname = $1::text AND st.tablename = $2::text AND st.attname = $3::text
    ORDER BY st.inherited DESC
    LIMIT 1) s ON true
WHERE c.oid = ` + pgRelation

// pgSmallRun is the largest run of equal values that an index on the
// column alone still serves an order by it (then the key) well: Postgres
// reads such an index and sorts each run by the key (Incremental Sort),
// which costs about the rows of the runs a page touches.
const pgSmallRun = 1000

// pgSmallRuns reports whether no run of rows sharing one value of column
// (NULL included) exceeds pgSmallRun rows: the column is NOT NULL and
// unique, or the planner's statistics say so. Unknown statistics count as
// large runs.
func (d *DB) pgSmallRuns(ctx context.Context, ns, table, column string, unique bool) (bool, error) {
	var (
		notNull                     bool
		rows                        float64
		distinct, nullFrac, topFreq sql.NullFloat64
	)
	err := d.on(ctx).QueryRowContext(ctx, pgOrderRunQuery, ns, table, column).
		Scan(&notNull, &rows, &distinct, &nullFrac, &topFreq)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if unique && notNull {
		return true, nil
	}
	run, ok := pgLargestRun(rows, distinct, nullFrac, topFreq)
	return ok && run <= pgSmallRun, nil
}

// pgLargestRun estimates the largest run of rows sharing one value from
// the statistics of pgOrderRunQuery; ok is false when they are missing.
func pgLargestRun(rows float64, distinct, nullFrac, topFreq sql.NullFloat64) (float64, bool) {
	if !distinct.Valid || distinct.Float64 == 0 {
		return 0, false
	}
	rows = max(rows, 0)
	var run float64
	if nd := distinct.Float64; nd < 0 {
		run = -1 / nd // rows per value
	} else {
		if rows == 0 {
			return 0, false // reltuples unknown
		}
		run = rows / nd
	}
	if topFreq.Valid {
		run = max(run, topFreq.Float64*rows)
	}
	if nullFrac.Valid {
		run = max(run, nullFrac.Float64*rows)
	}
	return run, true
}

// pgDDLRelationQuery returns what the reconstructed DDL needs about the
// relation itself: kind, quoted qualified name, partition key, view
// definition, persistence ('u' = unlogged), whether it is a partition, its
// partition bound, and its parents (quoted, comma-separated, in INHERITS
// order). Checked against Postgres 13–17.
const pgDDLRelationQuery = `
SELECT c.relkind::text, quote_ident(n.nspname) || '.' || quote_ident(c.relname),
       COALESCE(pg_get_partkeydef(c.oid), ''),
       CASE WHEN c.relkind IN ('v', 'm') THEN pg_get_viewdef(c.oid, true) ELSE '' END,
       c.relpersistence::text, c.relispartition,
       COALESCE(pg_get_expr(c.relpartbound, c.oid), ''),
       COALESCE((SELECT string_agg(quote_ident(pn.nspname) || '.' || quote_ident(p.relname), ', ' ORDER BY i.inhseqno)
                 FROM pg_inherits i
                 JOIN pg_class p ON p.oid = i.inhparent
                 JOIN pg_namespace pn ON pn.oid = p.relnamespace
                 WHERE i.inhrelid = c.oid), '')
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.oid = ` + pgRelation

// pgConstraintsQuery returns the table's own constraints for the
// reconstructed DDL (primary key, unique, foreign key, check, exclusion);
// constraints inherited from a parent or cloned onto a partition come with
// INHERITS / PARTITION OF. Checked against Postgres 13–17.
const pgConstraintsQuery = `
SELECT quote_ident(con.conname), pg_get_constraintdef(con.oid, true)
FROM pg_constraint con
WHERE con.conrelid = ` + pgRelation + ` AND con.contype IN ('p', 'u', 'f', 'c', 'x')
  AND con.conislocal AND con.conparentid = 0
ORDER BY CASE con.contype WHEN 'p' THEN 0 WHEN 'u' THEN 1 WHEN 'f' THEN 2 WHEN 'c' THEN 3 ELSE 4 END, con.conname`

// pgIndexDefsQuery returns CREATE INDEX statements for the indexes that do
// not back a constraint (those are part of the constraint definitions) and
// are not partitions of a parent's index (PARTITION OF creates those).
// Checked against Postgres 13–17.
const pgIndexDefsQuery = `
SELECT pg_get_indexdef(ix.indexrelid)
FROM pg_index ix
JOIN pg_class ic ON ic.oid = ix.indexrelid
WHERE ix.indrelid = ` + pgRelation + `
  AND NOT EXISTS (
    SELECT 1 FROM pg_constraint con
    WHERE con.conindid = ix.indexrelid AND con.conrelid = ix.indrelid AND con.contype IN ('p', 'u', 'x'))
  AND NOT EXISTS (SELECT 1 FROM pg_inherits i WHERE i.inhrelid = ix.indexrelid)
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

// pgPartitionColumnsQuery compares a partition's columns with its
// parent's for the reconstructed DDL: quoted name, whether the partition
// has NOT NULL that the parent lacks, and the partition's and the parent's
// default expressions (PARTITION OF copies the parent's defaults, so equal
// text means inherited). Generated columns follow their parent. Checked
// against Postgres 13–17.
const pgPartitionColumnsQuery = `
SELECT quote_ident(a.attname), a.attnotnull AND NOT pa.attnotnull,
       COALESCE(pg_get_expr(d.adbin, d.adrelid), ''), COALESCE(pg_get_expr(pd.adbin, pd.adrelid), '')
FROM pg_attribute a
JOIN pg_inherits i ON i.inhrelid = a.attrelid
JOIN pg_attribute pa ON pa.attrelid = i.inhparent AND pa.attname = a.attname AND NOT pa.attisdropped
LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
LEFT JOIN pg_attrdef pd ON pd.adrelid = pa.attrelid AND pd.adnum = pa.attnum
WHERE a.attrelid = ` + pgRelation + ` AND a.attnum > 0 AND NOT a.attisdropped AND a.attgenerated = ''
ORDER BY a.attnum`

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
// without own rows or never analysed. Postgres 14+ reports -1 for a never
// analysed table; Postgres 13 reports 0 with relpages 0, which is
// indistinguishable from an analysed empty table, so both show as unknown
// there.
func pgRows(kind string, reltuples, relpages int64, serverVersion int) int64 {
	switch kind {
	case KindView, KindForeign, KindPartitioned:
		return -1
	}
	if reltuples < 0 || serverVersion < 140000 && reltuples == 0 && relpages == 0 {
		return -1
	}
	return reltuples
}

func (d *DB) pgTables(ctx context.Context, schemas []string) ([]Table, error) {
	rows, err := d.on(ctx).QueryContext(ctx, pgTablesQuery, schemas)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Table
	for rows.Next() {
		var (
			t        Table
			relkind  string
			relpages int64
			version  int
			size     sql.NullInt64
		)
		if err := rows.Scan(&t.Namespace, &t.Name, &relkind, &t.Rows, &relpages, &version, &size); err != nil {
			return nil, err
		}
		t.Kind = pgKind(relkind)
		t.Rows = pgRows(t.Kind, t.Rows, relpages, version)
		t.Size = nullInt(size)
		out = append(out, t)
	}
	return out, rows.Err()
}

// pgColumn is a column as read for Describe and DDL.
type pgColumn struct {
	name, quoted, typ, def, identity, generated string
	notNull                                     bool
	// local is false for columns only inherited from a parent.
	local bool
	// collation is the quoted collation when it is not the type's default.
	collation string
}

func (d *DB) pgColumns(ctx context.Context, ns, table string) ([]pgColumn, error) {
	rows, err := d.on(ctx).QueryContext(ctx, pgColumnsQuery, ns, table)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []pgColumn
	for rows.Next() {
		var c pgColumn
		if err := rows.Scan(&c.name, &c.quoted, &c.typ, &c.notNull, &c.def, &c.identity, &c.generated, &c.local, &c.collation); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (d *DB) pgDescribe(ctx context.Context, ns, table string) (*TableDetail, error) {
	det := &TableDetail{Table: Table{Namespace: ns, Name: table}}
	var (
		relkind  string
		relpages int64
		version  int
		size     sql.NullInt64
	)
	err := d.on(ctx).QueryRowContext(ctx, pgRelationQuery, ns, table).Scan(&relkind, &det.Rows, &relpages, &version, &size)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	det.Kind = pgKind(relkind)
	det.Rows = pgRows(det.Kind, det.Rows, relpages, version)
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
	rows, err := d.on(ctx).QueryContext(ctx, pgIndexesQuery, ns, table)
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
	rows, err := d.on(ctx).QueryContext(ctx, pgForeignKeysQuery, ns, table)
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
	var (
		def     pgTableDef
		viewDef string
	)
	err := d.on(ctx).QueryRowContext(ctx, pgDDLRelationQuery, ns, table).Scan(&def.relkind, &def.name, &def.partKey, &viewDef,
		&def.persistence, &def.partition, &def.bound, &def.parents)
	if errors.Is(err, sql.ErrNoRows) {
		return DDL{}, ErrNotFound
	}
	if err != nil {
		return DDL{}, err
	}
	var b strings.Builder
	b.WriteString(pgReconstructedHeader)
	switch def.relkind {
	case "v":
		fmt.Fprintf(&b, "CREATE VIEW %s AS\n%s\n", def.name, strings.TrimRight(viewDef, "\n"))
		return DDL{SQL: b.String(), Reconstructed: true}, nil
	case "m":
		fmt.Fprintf(&b, "CREATE MATERIALIZED VIEW %s AS\n%s\n", def.name, strings.TrimRight(viewDef, "\n"))
	default:
		if def.cols, err = d.pgColumns(ctx, ns, table); err != nil {
			return DDL{}, err
		}
		if def.cons, err = d.pairs(ctx, pgConstraintsQuery, ns, table); err != nil {
			return DDL{}, err
		}
		if def.partition {
			if def.partCols, err = d.pgPartitionColumns(ctx, ns, table); err != nil {
				return DDL{}, err
			}
		}
		if def.relkind == "f" {
			fs, err := d.pairs(ctx, pgForeignTableQuery, ns, table)
			if err != nil {
				return DDL{}, err
			}
			if len(fs) == 1 {
				def.server = "SERVER " + fs[0][0]
				if fs[0][1] != "" {
					def.server += " OPTIONS (" + fs[0][1] + ")"
				}
			}
		}
		b.WriteString(pgCreateTable(def))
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

// pgTableDef is what the reconstructed CREATE TABLE is built from.
type pgTableDef struct {
	relkind string
	name    string // quoted, schema-qualified
	// persistence is pg_class.relpersistence: 'u' for UNLOGGED.
	persistence string
	// partition is set for partitions; bound is their FOR VALUES … / DEFAULT.
	partition bool
	bound     string
	// parents are the quoted parents (PARTITION OF / INHERITS), comma
	// separated.
	parents string
	partKey string // PARTITION BY key
	server  string // SERVER … OPTIONS (…) of foreign tables
	cols    []pgColumn
	// partCols compare a partition's columns with its parent's.
	partCols []pgPartColumn
	// cons are (quoted name, definition) pairs.
	cons [][2]string
}

// pgPartColumn is a partition's column compared with the same column of
// its parent.
type pgPartColumn struct {
	quoted string
	// notNull is set when the partition has NOT NULL and the parent not.
	notNull bool
	// def and parentDef are the default expressions ("" for none).
	def, parentDef string
}

// options returns what the partition sets on the column itself, for
// `col WITH OPTIONS …`: a default that differs from the parent's (DEFAULT
// NULL when the partition dropped the parent's) and NOT NULL the parent
// lacks; "" when the column is as inherited.
func (c pgPartColumn) options() string {
	var opts []string
	if c.def != c.parentDef {
		def := c.def
		if def == "" {
			def = "NULL"
		}
		opts = append(opts, "DEFAULT "+def)
	}
	if c.notNull {
		opts = append(opts, "NOT NULL")
	}
	return strings.Join(opts, " ")
}

func (d *DB) pgPartitionColumns(ctx context.Context, ns, table string) ([]pgPartColumn, error) {
	rows, err := d.on(ctx).QueryContext(ctx, pgPartitionColumnsQuery, ns, table)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []pgPartColumn
	for rows.Next() {
		var c pgPartColumn
		if err := rows.Scan(&c.quoted, &c.notNull, &c.def, &c.parentDef); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// pgCreateTable renders CREATE [UNLOGGED | FOREIGN] TABLE from catalog
// rows. Partitions are CREATE TABLE … PARTITION OF parent with only what
// they set themselves — column options that differ from the parent's
// (`col WITH OPTIONS DEFAULT … NOT NULL`) and their own constraints;
// children of INHERITS list only their local columns, as pg_dump does.
func pgCreateTable(t pgTableDef) string {
	create := "CREATE TABLE"
	switch {
	case t.relkind == "f":
		create = "CREATE FOREIGN TABLE"
	case t.persistence == "u":
		create = "CREATE UNLOGGED TABLE"
	}
	defs := make([]string, 0, len(t.cols)+len(t.cons))
	for _, c := range t.cols {
		if t.partition || t.parents != "" && !c.local {
			continue
		}
		defs = append(defs, pgColumnDef(c))
	}
	if t.partition {
		for _, c := range t.partCols {
			if o := c.options(); o != "" {
				defs = append(defs, c.quoted+" WITH OPTIONS "+o)
			}
		}
	}
	for _, c := range t.cons {
		defs = append(defs, "CONSTRAINT "+c[0]+" "+c[1])
	}
	body := " ()"
	if len(defs) > 0 {
		body = " (\n    " + strings.Join(defs, ",\n    ") + "\n)"
	}
	var b strings.Builder
	b.WriteString(create + " " + t.name)
	if t.partition && t.parents != "" {
		b.WriteString(" PARTITION OF " + t.parents)
		if len(defs) > 0 {
			b.WriteString(body)
		}
		b.WriteString(" " + t.bound)
	} else {
		b.WriteString(body)
		if t.parents != "" {
			b.WriteString(" INHERITS (" + t.parents + ")")
		}
	}
	if t.partKey != "" {
		b.WriteString(" PARTITION BY " + t.partKey)
	}
	if t.server != "" {
		b.WriteString(" " + t.server)
	}
	b.WriteString(";\n")
	return b.String()
}

func pgColumnDef(c pgColumn) string {
	s := c.quoted + " " + c.typ
	if c.collation != "" {
		s += " COLLATE " + c.collation
	}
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
	rows, err := d.on(ctx).QueryContext(ctx, q, args...)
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
