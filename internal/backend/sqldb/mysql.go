package sqldb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

// mysqlVersionQuery returns the server version. Checked against MySQL 8.0,
// 8.4 and MariaDB 10.6, 11.4.
const mysqlVersionQuery = `SELECT VERSION()`

// Session variables that make every transaction read-only. go-sql-driver
// sends unknown DSN parameters as `SET <name>=<value>` after connecting.
const (
	// mysqlReadOnlyVar is checked against MySQL 8.0 and 8.4.
	mysqlReadOnlyVar = "transaction_read_only"
	// mariadbReadOnlyVar is checked against MariaDB 10.6 and 11.4.
	mariadbReadOnlyVar = "tx_read_only"
)

// Prefixes that turn a query into the statement showing its plan
// (Explain). MySQL prints its tree format: FORMAT=TREE needs MySQL
// 8.0.16+, and EXPLAIN ANALYZE FORMAT=TREE (the query runs; its rows are
// discarded) 8.0.21+, which first takes a format after ANALYZE; naming
// the format keeps a server whose explain_format is JSON printing the
// tree. MariaDB has no tree format: EXPLAIN FORMAT=JSON, and ANALYZE
// FORMAT=JSON (its EXPLAIN ANALYZE). Checked against MySQL 8.0.18, 8.0.21
// and 8.4 grammars, and run on MySQL 8.4 and MariaDB 11.4 by the
// integration tests.
const (
	mysqlExplain          = `EXPLAIN FORMAT=TREE `
	mysqlExplainAnalyze   = `EXPLAIN ANALYZE FORMAT=TREE `
	mariadbExplain        = `EXPLAIN FORMAT=JSON `
	mariadbExplainAnalyze = `ANALYZE FORMAT=JSON `
)

const mysqlDefaultPort = "3306"

// The driver logs some connection errors to stderr by default, which would
// corrupt the TUI; errors reach the caller anyway.
func init() { _ = mysql.SetLogger(nopLogger{}) }

type nopLogger struct{}

func (nopLogger) Print(...any) {}

func openMySQL(c *config.Connection, flavor Flavor, password secret.Value, timeout time.Duration) (*sql.DB, error) {
	cfg, err := mysqlConfig(c, flavor, password, timeout)
	if err != nil {
		return nil, err
	}
	conn, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(conn), nil
}

func mysqlConfig(c *config.Connection, flavor Flavor, password secret.Value, timeout time.Duration) (*mysql.Config, error) {
	u, err := url.Parse(c.URL)
	if err != nil {
		return nil, errors.New("mysql: url does not parse")
	}
	base := mysql.NewConfig()
	if u.User != nil {
		base.User = u.User.Username()
	}
	port := u.Port()
	if port == "" {
		port = mysqlDefaultPort
	}
	base.Net = "tcp"
	base.Addr = net.JoinHostPort(u.Hostname(), port)
	base.DBName = strings.TrimPrefix(u.Path, "/")

	cfg := base
	if u.RawQuery != "" {
		// Let the driver interpret URL query parameters (tls, charset, …)
		// exactly as it does for DSNs. The DSN never holds the password.
		dsn := base.FormatDSN()
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		cfg, err = mysql.ParseDSN(dsn + sep + u.RawQuery)
		if err != nil {
			return nil, err
		}
	}
	switch {
	case !password.IsEmpty():
		cfg.Passwd = password.Reveal()
	default:
		cfg.Passwd = c.URLPassword()
	}
	cfg.Timeout = timeout
	if cfg.Params == nil {
		cfg.Params = map[string]string{}
	}
	// A Query run is one statement (SPEC §6.4), whatever the URL says:
	// several in one call would run after the read-only setting is
	// applied again (SPEC §7.1), so "SET SESSION transaction_read_only =
	// 0; DELETE …" could write, and the prod confirmation (MayWrite) would
	// judge only part of the text.
	cfg.MultiStatements = false
	if c.IsReadOnly() {
		name := mysqlReadOnlyVar
		if flavor == MariaDB {
			name = mariadbReadOnlyVar
		}
		cfg.Params[name] = "1"
	}
	return cfg, nil
}

// mysqlSystemDatabases are hidden unless the user asks for system
// databases. Checked against MySQL 8.0, 8.4 and MariaDB 10.6, 11.4.
var mysqlSystemDatabases = []string{"information_schema", "mysql", "performance_schema", "sys"}

func isMySQLSystemDatabase(s string) bool { return slices.Contains(mysqlSystemDatabases, s) }

// mysqlNamespacesQuery lists the databases visible to the user. Checked
// against MySQL 8.0, 8.4 and MariaDB 10.6, 11.4.
const mysqlNamespacesQuery = `SELECT SCHEMA_NAME FROM information_schema.SCHEMATA ORDER BY SCHEMA_NAME`

// mysqlTablesQuery lists tables and views of the databases given as
// parameters; %s is replaced by one placeholder per database. TABLE_ROWS is
// an estimate for InnoDB (and may lag behind until ANALYZE TABLE). Checked
// against MySQL 8.0, 8.4 and MariaDB 10.6, 11.4.
const mysqlTablesQuery = `
SELECT TABLE_SCHEMA, TABLE_NAME, TABLE_TYPE, TABLE_ROWS, DATA_LENGTH + INDEX_LENGTH
FROM information_schema.TABLES
WHERE TABLE_SCHEMA IN (%s)
ORDER BY TABLE_SCHEMA, TABLE_NAME`

// mysqlCatalogQuery lists the tables and views of every database the
// user can see (system databases included) for the Query editor's
// completion; the parameter is the row limit. Checked against MySQL 8.0,
// 8.4 and MariaDB 10.6, 11.4.
const mysqlCatalogQuery = `
SELECT TABLE_SCHEMA, TABLE_NAME, TABLE_TYPE
FROM information_schema.TABLES
ORDER BY TABLE_SCHEMA, TABLE_NAME
LIMIT ?`

// mysqlRelationQuery returns kind, row estimate and size of one table.
// Checked against MySQL 8.0, 8.4 and MariaDB 10.6, 11.4.
const mysqlRelationQuery = `
SELECT TABLE_TYPE, TABLE_ROWS, DATA_LENGTH + INDEX_LENGTH
FROM information_schema.TABLES
WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?`

// mysqlColumnsQuery lists a table's columns. MariaDB quotes literal
// defaults and reports "NULL" for no default; MySQL returns literals
// unquoted and flags expression defaults with DEFAULT_GENERATED in EXTRA.
// Checked against MySQL 8.0, 8.4 and MariaDB 10.6, 11.4.
const mysqlColumnsQuery = `
SELECT COLUMN_NAME, COLUMN_TYPE, IS_NULLABLE, COLUMN_DEFAULT, EXTRA, GENERATION_EXPRESSION
FROM information_schema.COLUMNS
WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
ORDER BY ORDINAL_POSITION`

// mysqlIndexesQuery lists a table's indexes, one row per column, primary
// key first; functional key parts come back as their expression. Checked
// against MySQL 8.0 (8.0.13+ for EXPRESSION) and 8.4.
const mysqlIndexesQuery = `
SELECT INDEX_NAME, NON_UNIQUE, COALESCE(COLUMN_NAME, EXPRESSION, ''), INDEX_TYPE
FROM information_schema.STATISTICS
WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
ORDER BY INDEX_NAME <> 'PRIMARY', INDEX_NAME, SEQ_IN_INDEX`

// mariadbIndexesQuery is mysqlIndexesQuery for MariaDB, which has no
// EXPRESSION column. Checked against MariaDB 10.6 and 11.4.
const mariadbIndexesQuery = `
SELECT INDEX_NAME, NON_UNIQUE, COALESCE(COLUMN_NAME, ''), INDEX_TYPE
FROM information_schema.STATISTICS
WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
ORDER BY INDEX_NAME <> 'PRIMARY', INDEX_NAME, SEQ_IN_INDEX`

// mysqlOrderIndexPartsQuery lists the parts of a table's visible BTREE
// indexes, one row per part in index order, primary key first, then
// unique indexes: index name, the column's name when the part holds the
// whole column (empty for a prefix or an expression), whether it is stored
// descending, and the table's engine. Checked against MySQL 8.0 and 8.4.
const mysqlOrderIndexPartsQuery = `
SELECT s.INDEX_NAME, s.NON_UNIQUE = 0,
       CASE WHEN s.SUB_PART IS NULL THEN COALESCE(s.COLUMN_NAME, '') ELSE '' END,
       COALESCE(s.COLLATION, 'A') = 'D', t.ENGINE
FROM information_schema.STATISTICS s
JOIN information_schema.TABLES t ON t.TABLE_SCHEMA = s.TABLE_SCHEMA AND t.TABLE_NAME = s.TABLE_NAME
WHERE s.TABLE_SCHEMA = ? AND s.TABLE_NAME = ? AND s.INDEX_TYPE = 'BTREE' AND s.IS_VISIBLE = 'YES'
ORDER BY s.INDEX_NAME <> 'PRIMARY', s.NON_UNIQUE, s.INDEX_NAME, s.SEQ_IN_INDEX`

// mariadbOrderIndexPartsQuery is mysqlOrderIndexPartsQuery for MariaDB,
// which marks indexes the optimizer skips as IGNORED instead of invisible
// and has no functional key parts. Checked against MariaDB 10.6 and 11.4.
const mariadbOrderIndexPartsQuery = `
SELECT s.INDEX_NAME, s.NON_UNIQUE = 0,
       CASE WHEN s.SUB_PART IS NULL THEN COALESCE(s.COLUMN_NAME, '') ELSE '' END,
       COALESCE(s.COLLATION, 'A') = 'D', t.ENGINE
FROM information_schema.STATISTICS s
JOIN information_schema.TABLES t ON t.TABLE_SCHEMA = s.TABLE_SCHEMA AND t.TABLE_NAME = s.TABLE_NAME
WHERE s.TABLE_SCHEMA = ? AND s.TABLE_NAME = ? AND s.INDEX_TYPE = 'BTREE' AND s.IGNORED = 'NO'
ORDER BY s.INDEX_NAME <> 'PRIMARY', s.NON_UNIQUE, s.INDEX_NAME, s.SEQ_IN_INDEX`

// mysqlForeignKeysQuery lists foreign keys from ($1, $2) and to ($3, $4) a
// table, one row per column pair. Checked against MySQL 8.0, 8.4 and
// MariaDB 10.6, 11.4.
const mysqlForeignKeysQuery = `
SELECT CONSTRAINT_NAME, TABLE_SCHEMA, TABLE_NAME, COLUMN_NAME,
       REFERENCED_TABLE_SCHEMA, REFERENCED_TABLE_NAME, REFERENCED_COLUMN_NAME
FROM information_schema.KEY_COLUMN_USAGE
WHERE REFERENCED_TABLE_NAME IS NOT NULL
  AND ((TABLE_SCHEMA = ? AND TABLE_NAME = ?) OR (REFERENCED_TABLE_SCHEMA = ? AND REFERENCED_TABLE_NAME = ?))
ORDER BY TABLE_SCHEMA, TABLE_NAME, CONSTRAINT_NAME, ORDINAL_POSITION`

// mysqlPrimaryKeyQuery returns the primary-key columns in key order with
// their DATA_TYPE. Checked against MySQL 8.0, 8.4 and MariaDB 10.6, 11.4.
const mysqlPrimaryKeyQuery = `
SELECT s.COLUMN_NAME, LOWER(c.DATA_TYPE)
FROM information_schema.STATISTICS s
JOIN information_schema.COLUMNS c
  ON c.TABLE_SCHEMA = s.TABLE_SCHEMA AND c.TABLE_NAME = s.TABLE_NAME AND c.COLUMN_NAME = s.COLUMN_NAME
WHERE s.TABLE_SCHEMA = ? AND s.TABLE_NAME = ? AND s.INDEX_NAME = 'PRIMARY'
ORDER BY s.SEQ_IN_INDEX`

// mysqlKeysetTypes are the column types whose values, read as text and sent
// back as string parameters, compare the way ORDER BY sorts them: integers,
// strings (compared in the column's collation), binary strings and
// temporal types. Everything else — DECIMAL and FLOAT (compared as
// doubles), ENUM and SET (sorted by index, compared as strings), BIT, JSON,
// spatial and MariaDB's UUID / INET types — pages with ORDER BY key and
// OFFSET instead. Checked against MySQL 8.0, 8.4 and MariaDB 10.6, 11.4.
var mysqlKeysetTypes = []string{
	"tinyint", "smallint", "mediumint", "int", "integer", "bigint",
	"char", "varchar", "tinytext", "text", "mediumtext", "longtext",
	"binary", "varbinary", "tinyblob", "blob", "mediumblob", "longblob",
	"date", "datetime", "timestamp", "time", "year",
}

func mysqlKeysetType(dataType string) bool {
	return slices.Contains(mysqlKeysetTypes, strings.ToLower(dataType))
}

// mysqlShowCreateQuery is SHOW CREATE TABLE for a quoted database and
// table name (it also works for views and MariaDB sequences). Checked
// against MySQL 8.0, 8.4 and MariaDB 10.6, 11.4.
const mysqlShowCreateQuery = `SHOW CREATE TABLE %s.%s`

// mysqlErrNoSuchTable is ER_NO_SUCH_TABLE.
const mysqlErrNoSuchTable = 1146

func mysqlKind(tableType string) string {
	switch tableType {
	case "VIEW", "SYSTEM VIEW":
		return KindView
	case "SEQUENCE":
		return KindSequence
	default: // BASE TABLE, SYSTEM VERSIONED (MariaDB)
		return KindTable
	}
}

func (d *DB) mysqlTables(ctx context.Context, dbs []string) ([]Table, error) {
	args := make([]any, len(dbs))
	for i, s := range dbs {
		args[i] = s
	}
	rows, err := d.on(ctx).QueryContext(ctx, fmt.Sprintf(mysqlTablesQuery, placeholders(d.flavor, len(dbs))), args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Table
	for rows.Next() {
		var (
			t          Table
			typ        string
			nrows, siz sql.NullInt64
		)
		if err := rows.Scan(&t.Namespace, &t.Name, &typ, &nrows, &siz); err != nil {
			return nil, err
		}
		t.Kind = mysqlKind(typ)
		t.Rows, t.Size = nullInt(nrows), nullInt(siz)
		if t.Kind != KindTable {
			t.Rows = -1
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (d *DB) mysqlDescribe(ctx context.Context, ns, table string) (*TableDetail, error) {
	det := &TableDetail{Table: Table{Namespace: ns, Name: table}}
	var (
		typ        string
		nrows, siz sql.NullInt64
	)
	err := d.on(ctx).QueryRowContext(ctx, mysqlRelationQuery, ns, table).Scan(&typ, &nrows, &siz)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	det.Kind = mysqlKind(typ)
	det.Rows, det.Size = nullInt(nrows), nullInt(siz)
	if det.Kind != KindTable {
		det.Rows = -1
	}

	if det.Columns, err = d.mysqlColumns(ctx, ns, table); err != nil {
		return nil, err
	}
	if det.Indexes, err = d.mysqlIndexes(ctx, ns, table); err != nil {
		return nil, err
	}
	fks, err := d.mysqlForeignKeys(ctx, ns, table)
	if err != nil {
		return nil, err
	}
	det.ForeignKeys, det.ReferencedBy = groupForeignKeys(fks, ns, table)
	return det, nil
}

func (d *DB) mysqlColumns(ctx context.Context, ns, table string) ([]Column, error) {
	rows, err := d.on(ctx).QueryContext(ctx, mysqlColumnsQuery, ns, table)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Column
	for rows.Next() {
		var (
			c            Column
			nullable     string
			def, genExpr sql.NullString
			extra        string
		)
		if err := rows.Scan(&c.Name, &c.Type, &nullable, &def, &extra, &genExpr); err != nil {
			return nil, err
		}
		c.Nullable = nullable == "YES"
		c.Default = mysqlDefault(d.flavor, def, extra)
		c.Extra = mysqlExtra(extra, genExpr.String)
		out = append(out, c)
	}
	return out, rows.Err()
}

// mysqlDefault renders COLUMN_DEFAULT the same way for both flavours:
// literals quoted, expressions as is, no default as "".
func mysqlDefault(f Flavor, def sql.NullString, extra string) string {
	if !def.Valid {
		return ""
	}
	if f == MariaDB {
		// MariaDB 10.2.7+ already quotes literals and reports a missing
		// default as the word NULL.
		if def.String == "NULL" {
			return ""
		}
		return def.String
	}
	if strings.Contains(strings.ToUpper(extra), "DEFAULT_GENERATED") {
		return def.String
	}
	return "'" + strings.ReplaceAll(def.String, "'", "''") + "'"
}

// mysqlExtra turns EXTRA into the side panel's extra info.
func mysqlExtra(extra, genExpr string) string {
	e := strings.ToLower(strings.TrimSpace(extra))
	e = strings.TrimSpace(strings.ReplaceAll(e, "default_generated", ""))
	switch {
	case strings.Contains(e, "virtual generated"):
		return "generated as (" + genExpr + ") virtual"
	case strings.Contains(e, "stored generated"):
		return "generated as (" + genExpr + ") stored"
	}
	return e
}

func (d *DB) mysqlIndexes(ctx context.Context, ns, table string) ([]Index, error) {
	q := mysqlIndexesQuery
	if d.flavor == MariaDB {
		q = mariadbIndexesQuery
	}
	rows, err := d.on(ctx).QueryContext(ctx, q, ns, table)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ixs []indexRow
	for rows.Next() {
		var (
			r         indexRow
			nonUnique int64
		)
		if err := rows.Scan(&r.name, &nonUnique, &r.col, &r.method); err != nil {
			return nil, err
		}
		r.primary = r.name == "PRIMARY"
		r.unique = nonUnique == 0
		r.method = strings.ToLower(r.method)
		ixs = append(ixs, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return groupIndexes(ixs), nil
}

func (d *DB) mysqlForeignKeys(ctx context.Context, ns, table string) ([]fkRow, error) {
	rows, err := d.on(ctx).QueryContext(ctx, mysqlForeignKeysQuery, ns, table, ns, table)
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

func (d *DB) mysqlDDL(ctx context.Context, ns, table string) (DDL, error) {
	q := fmt.Sprintf(mysqlShowCreateQuery, quoteIdent(d.flavor, ns), quoteIdent(d.flavor, table))
	rs, err := d.query(ctx, q)
	if err != nil {
		var me *mysql.MySQLError
		if errors.As(err, &me) && me.Number == mysqlErrNoSuchTable {
			return DDL{}, ErrNotFound
		}
		return DDL{}, err
	}
	// Tables return (Table, Create Table); views return (View, Create
	// View, character_set_client, collation_connection).
	if len(rs.Rows) == 0 || len(rs.Rows[0]) < 2 {
		return DDL{}, ErrNotFound
	}
	s, _ := rs.Rows[0][1].(string)
	return DDL{SQL: strings.TrimRight(s, "\n") + ";\n"}, nil
}
