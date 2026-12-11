package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aurelius15/lode/internal/backend/sqldb"
)

// SQL limits (SPEC §7.4).
const (
	// queryTimeout bounds sql_query and sql_explain. The TUI's Query tab
	// has no timeout (the user cancels with ctrl+c); an agent's call
	// needs one.
	queryTimeout = 30 * time.Second
	// defaultQueryRows is sql_query's row limit when none is given; the
	// most is defaults.query_row_limit.
	defaultQueryRows = 100
	// maxPlanRows bounds the rows sql_explain reads: Postgres prints a
	// row per plan line, and more lines than this never fit the result
	// limit (each costs at least 3 bytes of JSON).
	maxPlanRows = maxResultBytes / 3
)

type listSchemasIn struct {
	connArg
	IncludeSystem bool `json:"include_system,omitempty" jsonschema:"also list system schemas (pg_catalog, information_schema, mysql, ...)"`
}

type listSchemasOut struct {
	// Engine is postgres, mysql or mariadb.
	Engine    string   `json:"engine" jsonschema:"postgres, mysql or mariadb"`
	Default   string   `json:"default,omitempty" jsonschema:"the schema (Postgres) or database (MySQL, MariaDB) tools use when none is given"`
	Schemas   []string `json:"schemas"`
	Truncated bool     `json:"truncated,omitempty"`
}

type listTablesIn struct {
	connArg
	Schema string `json:"schema,omitempty" jsonschema:"schema (Postgres) or database (MySQL, MariaDB); default: the connection's default; * for every non-system one"`
	Filter string `json:"filter,omitempty" jsonschema:"only tables whose name contains this text, ignoring case"`
}

type tableOut struct {
	Schema       string `json:"schema"`
	Name         string `json:"name"`
	Kind         string `json:"kind" jsonschema:"table, view, materialized view, ..."`
	RowsEstimate *int64 `json:"rows_estimate,omitempty" jsonschema:"the planner's row estimate; absent when unknown"`
	SizeBytes    *int64 `json:"size_bytes,omitempty" jsonschema:"total size with indexes; absent when unknown"`
}

type listTablesOut struct {
	Schema    string     `json:"schema"`
	Tables    []tableOut `json:"tables"`
	Truncated bool       `json:"truncated,omitempty"`
}

type describeTableIn struct {
	connArg
	Schema string `json:"schema,omitempty" jsonschema:"schema (Postgres) or database (MySQL, MariaDB); default: the connection's default"`
	Table  string `json:"table" jsonschema:"table or view name"`
}

type columnOut struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"`
	Nullable bool     `json:"nullable"`
	Default  string   `json:"default,omitempty"`
	Extra    string   `json:"extra,omitempty" jsonschema:"identity, auto-increment or generated-column details"`
	Key      []string `json:"key,omitempty" jsonschema:"PK, UNI, FK or IDX"`
}

type indexOut struct {
	Name    string   `json:"name"`
	Columns []string `json:"columns"`
	Primary bool     `json:"primary,omitempty"`
	Unique  bool     `json:"unique,omitempty"`
	Method  string   `json:"method,omitempty"`
}

type foreignKeyOut struct {
	Name       string   `json:"name"`
	Schema     string   `json:"schema"`
	Table      string   `json:"table"`
	Columns    []string `json:"columns"`
	RefSchema  string   `json:"ref_schema"`
	RefTable   string   `json:"ref_table"`
	RefColumns []string `json:"ref_columns"`
}

type describeTableOut struct {
	tableOut
	Columns      []columnOut     `json:"columns"`
	Indexes      []indexOut      `json:"indexes,omitempty"`
	ForeignKeys  []foreignKeyOut `json:"foreign_keys,omitempty" jsonschema:"this table's foreign keys"`
	ReferencedBy []foreignKeyOut `json:"referenced_by,omitempty" jsonschema:"other tables' foreign keys pointing at this table"`
	DDL          string          `json:"ddl,omitempty" jsonschema:"the table's definition"`
	DDLTruncated bool            `json:"ddl_truncated,omitempty" jsonschema:"the definition was cut to fit"`
	DDLError     string          `json:"ddl_error,omitempty"`
}

type queryIn struct {
	connArg
	Statement string `json:"statement" jsonschema:"one SQL statement; statements that may write are refused"`
	Limit     int    `json:"limit,omitempty" jsonschema:"rows to return (default 100; at most the config's query_row_limit, 1000 by default)"`
}

type explainIn struct {
	connArg
	Statement string `json:"statement" jsonschema:"one SELECT, WITH, VALUES or TABLE statement, without EXPLAIN; statements that may write are refused"`
	Analyze   bool   `json:"analyze,omitempty" jsonschema:"run the statement to the end and add actual rows and times (EXPLAIN ANALYZE); its rows are discarded"`
}

type explainOut struct {
	Engine string `json:"engine" jsonschema:"postgres, mysql or mariadb"`
	Format string `json:"format" jsonschema:"text (Postgres), tree (MySQL) or json (MariaDB)"`
	// Plan is the plan as the server prints it, a line per element.
	Plan      []string `json:"plan" jsonschema:"the plan as the server prints it, one line per element"`
	Truncated bool     `json:"truncated,omitempty" jsonschema:"the plan was cut to fit"`
	ElapsedMs float64  `json:"elapsed_ms"`
}

type fieldOut struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type queryOut struct {
	Columns []fieldOut `json:"columns"`
	// Rows hold one value per column: numbers, booleans, null or text
	// (binary values as 0x… hex, times RFC 3339).
	Rows      [][]any `json:"rows" jsonschema:"one array per row, values in column order"`
	Truncated bool    `json:"truncated,omitempty" jsonschema:"more rows exist than returned, or long values were cut"`
	// RowsAffected is set for statements without a result set.
	RowsAffected *int64  `json:"rows_affected,omitempty"`
	Command      string  `json:"command,omitempty" jsonschema:"the Postgres command tag"`
	ElapsedMs    float64 `json:"elapsed_ms"`
}

func (s *Server) addSQLTools() {
	addTool(s, "sql_list_schemas",
		"List the schemas (Postgres) or databases (MySQL, MariaDB) of a SQL connection.",
		func(ctx context.Context, in listSchemasIn) (listSchemasOut, error) {
			db, err := s.sqlDB(ctx, in.Connection)
			if err != nil {
				return listSchemasOut{}, err
			}
			ctx, cancel := s.withTimeout(ctx)
			defer cancel()
			ns, err := db.Namespaces(ctx, in.IncludeSystem)
			if err != nil {
				return listSchemasOut{}, timeoutErr(ctx, err, s.timeout)
			}
			out := listSchemasOut{Engine: db.Flavor().String(), Default: db.DefaultNamespace(), Schemas: []string{}}
			var b budget
			for _, n := range ns {
				if len(out.Schemas) == maxListItems || !b.fits(n) {
					out.Truncated = true
					break
				}
				out.Schemas = append(out.Schemas, n)
			}
			return out, nil
		})

	addTool(s, "sql_list_tables",
		"List the tables and views of a schema with their row estimates and sizes.",
		func(ctx context.Context, in listTablesIn) (listTablesOut, error) {
			db, err := s.sqlDB(ctx, in.Connection)
			if err != nil {
				return listTablesOut{}, err
			}
			ns := in.Schema
			if ns == "" {
				ns = db.DefaultNamespace()
			}
			if ns == "" {
				ns = sqldb.AllNamespaces
			}
			ctx, cancel := s.withTimeout(ctx)
			defer cancel()
			ts, err := db.Tables(ctx, ns)
			if err != nil {
				return listTablesOut{}, timeoutErr(ctx, err, s.timeout)
			}
			out := listTablesOut{Schema: ns, Tables: []tableOut{}}
			var b budget
			for _, t := range ts {
				if !matches(t.Name, in.Filter) {
					continue
				}
				to := table(t)
				if len(out.Tables) == maxListItems || !b.fits(to) {
					out.Truncated = true
					break
				}
				out.Tables = append(out.Tables, to)
			}
			return out, nil
		})

	addTool(s, "sql_describe_table",
		"Describe a table or view: columns (type, nullability, default, key roles), indexes, foreign "+
			"keys both ways, size and its DDL.",
		func(ctx context.Context, in describeTableIn) (describeTableOut, error) {
			db, err := s.sqlDB(ctx, in.Connection)
			if err != nil {
				return describeTableOut{}, err
			}
			ns := in.Schema
			if ns == "" {
				ns = db.DefaultNamespace()
			}
			if ns == "" {
				return describeTableOut{}, errors.New("name the database: the connection's URL has none")
			}
			if in.Table == "" {
				return describeTableOut{}, errors.New("table is required")
			}
			ctx, cancel := s.withTimeout(ctx)
			defer cancel()
			d, err := db.Describe(ctx, ns, in.Table)
			if err != nil {
				return describeTableOut{}, timeoutErr(ctx, err, s.timeout)
			}
			out := describeTableOut{tableOut: table(d.Table), Columns: []columnOut{}}
			for _, c := range d.Columns {
				out.Columns = append(out.Columns, columnOut{
					Name: c.Name, Type: c.Type, Nullable: c.Nullable, Default: c.Default, Extra: c.Extra, Key: c.Key,
				})
			}
			for _, ix := range d.Indexes {
				out.Indexes = append(out.Indexes, indexOut{
					Name: ix.Name, Columns: ix.Columns, Primary: ix.Primary, Unique: ix.Unique, Method: ix.Method,
				})
			}
			for _, fk := range d.ForeignKeys {
				out.ForeignKeys = append(out.ForeignKeys, foreignKey(fk))
			}
			for _, fk := range d.ReferencedBy {
				out.ReferencedBy = append(out.ReferencedBy, foreignKey(fk))
			}
			ddl, err := db.DDL(ctx, ns, in.Table)
			if err != nil {
				out.DDLError = timeoutErr(ctx, err, s.timeout).Error()
			} else {
				out.DDL, out.DDLTruncated = capText(ddl.SQL)
			}
			return out, nil
		})

	addTool(s, "sql_query",
		"Run one read-only SQL statement (SELECT, WITH, VALUES, TABLE, EXPLAIN, SHOW, ...) and return "+
			"its rows. Statements that may write are refused before they reach the server, and the "+
			"session is read-only as well. 30 s timeout; 100 rows unless limit says otherwise.",
		func(ctx context.Context, in queryIn) (queryOut, error) {
			db, err := s.sqlDB(ctx, in.Connection)
			if err != nil {
				return queryOut{}, err
			}
			stmt := sqldb.TrimStatement(in.Statement)
			if sqldb.Blank(db.Flavor(), stmt) {
				return queryOut{}, errors.New("statement is empty")
			}
			// The read-only session refuses writes on the server too
			// (SPEC §7.1); refusing here says why before anything runs,
			// and also stops built-ins with side effects (nextval,
			// pg_advisory_lock, …) that a read-only session allows.
			if sqldb.MayWrite(db.Flavor(), stmt) {
				return queryOut{}, errMayWrite
			}
			limit := clamp(in.Limit, defaultQueryRows, s.rowLimit)
			ctx, cancel := context.WithTimeout(ctx, s.queryTimeout)
			defer cancel()
			res, err := db.Query(ctx, stmt, limit)
			if err != nil {
				return queryOut{}, s.statementErr(err)
			}
			return queryResult(res), nil
		})

	addTool(s, "sql_explain",
		"Show the plan of one read-only query (SELECT, WITH, VALUES or TABLE; pass it without EXPLAIN): "+
			"the scans, indexes and joins the server picks, with estimated rows and costs. analyze: true "+
			"runs the query to the end (EXPLAIN ANALYZE) and adds actual rows and times; its rows are "+
			"discarded. Statements that may write are refused, as in sql_query. The plan comes as the "+
			"server prints it: Postgres text, MySQL tree, MariaDB JSON. 30 s timeout.",
		func(ctx context.Context, in explainIn) (explainOut, error) {
			db, err := s.sqlDB(ctx, in.Connection)
			if err != nil {
				return explainOut{}, err
			}
			f := db.Flavor()
			stmt := sqldb.TrimStatement(in.Statement)
			if sqldb.Blank(f, stmt) {
				return explainOut{}, errors.New("statement is empty")
			}
			// Explain refuses what is not one query (writes, several
			// statements, an EXPLAIN); MayWrite then refuses what
			// sql_query refuses, since analyze runs the query.
			q, err := sqldb.Explain(f, stmt, in.Analyze)
			switch {
			case errors.Is(err, sqldb.ErrExplainTwice):
				return explainOut{}, fmt.Errorf("%w; analyze: true adds actual rows and times, and sql_describe_table describes a table", err)
			case err != nil:
				return explainOut{}, err
			case sqldb.MayWrite(f, stmt):
				return explainOut{}, errMayWrite
			}
			ctx, cancel := context.WithTimeout(ctx, s.queryTimeout)
			defer cancel()
			res, err := db.Query(ctx, q, maxPlanRows)
			if err != nil {
				return explainOut{}, s.statementErr(err)
			}
			return explainResult(f, res), nil
		})
}

// errMayWrite refuses a statement MayWrite flags (sql_query, sql_explain).
var errMayWrite = errors.New("refused: the statement may write, and lode mcp is read-only " +
	"(plain reads only: SELECT, WITH, VALUES, TABLE, EXPLAIN, SHOW, ... without data-modifying words or functions with side effects)")

// statementErr explains a statement that ran out of time.
func (s *Server) statementErr(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("the statement ran longer than %s and was cancelled", s.queryTimeout)
	}
	return err
}

func table(t sqldb.Table) tableOut {
	return tableOut{Schema: t.Namespace, Name: t.Name, Kind: t.Kind, RowsEstimate: known(t.Rows), SizeBytes: known(t.Size)}
}

func foreignKey(fk sqldb.ForeignKey) foreignKeyOut {
	return foreignKeyOut{
		Name: fk.Name, Schema: fk.Namespace, Table: fk.Table, Columns: fk.Columns,
		RefSchema: fk.RefNamespace, RefTable: fk.RefTable, RefColumns: fk.RefColumns,
	}
}

// queryResult converts a statement's result, within the result limits.
func queryResult(res *sqldb.QueryResult) queryOut {
	out := queryOut{
		Columns:   []fieldOut{},
		Rows:      [][]any{},
		Truncated: res.Truncated,
		Command:   res.Command,
		ElapsedMs: millis(res.Elapsed),
	}
	if !res.HasRows() && res.RowsAffected >= 0 {
		out.RowsAffected = &res.RowsAffected
	}
	for _, f := range res.Fields {
		out.Columns = append(out.Columns, fieldOut{Name: f.Name, Type: f.Type})
	}
	// A row of many long values must fit too: each value gets a share
	// of the result limit, between 256 bytes and maxValueBytes.
	cellMax := maxValueBytes
	if n := len(res.Fields); n > 0 {
		cellMax = min(maxValueBytes, max(256, maxResultBytes/(2*n)))
	}
	var b budget
	for _, row := range res.Rows {
		r := make([]any, len(res.Fields))
		for i, f := range res.Fields {
			var v any
			if i < len(row) {
				v = row[i]
			}
			var cut bool
			r[i], cut = cell(v, f.Type, cellMax)
			out.Truncated = out.Truncated || cut
		}
		if !b.fits(r) {
			out.Truncated = true
			break
		}
		out.Rows = append(out.Rows, r)
	}
	return out
}

// explainResult turns the rows of an EXPLAIN into the plan's lines, within
// the result limits: Postgres prints a row per line, MySQL and MariaDB one
// value holding every line.
func explainResult(f sqldb.Flavor, res *sqldb.QueryResult) explainOut {
	out := explainOut{
		Engine: f.String(), Format: sqldb.PlanFormat(f), Plan: []string{},
		Truncated: res.Truncated, ElapsedMs: millis(res.Elapsed),
	}
	var b budget
	for _, row := range res.Rows {
		for _, v := range row {
			var text string
			switch x := v.(type) {
			case nil:
				continue
			case string:
				text = x
			case []byte:
				text = string(x)
			default:
				text = fmt.Sprint(x)
			}
			for line := range strings.SplitSeq(strings.TrimRight(text, "\r\n"), "\n") {
				line, cut := capText(strings.TrimSuffix(line, "\r"))
				if !b.fits(line) {
					out.Truncated = true
					return out
				}
				out.Plan = append(out.Plan, line)
				out.Truncated = out.Truncated || cut
			}
		}
	}
	return out
}
