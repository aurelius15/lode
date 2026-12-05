package complete

import (
	"slices"
	"strings"

	"github.com/aurelius15/lode/internal/backend/sqldb"
)

// Keyword and function lists for SQL completion. They cover the words
// people type in day-to-day statements, not the whole grammar.

// sqlStarts begin a statement on every engine.
var sqlStarts = []string{
	"SELECT", "INSERT INTO", "UPDATE", "DELETE FROM", "WITH", "EXPLAIN", "SHOW",
	"CREATE", "ALTER", "DROP", "TRUNCATE", "BEGIN", "COMMIT", "ROLLBACK", "SET",
	"VALUES", "GRANT", "REVOKE", "ANALYZE", "CALL",
}

var pgStarts = []string{"TABLE", "VACUUM", "COPY", "REFRESH MATERIALIZED VIEW", "COMMENT ON", "RESET"}

var mysqlStarts = []string{"DESCRIBE", "USE", "REPLACE INTO", "OPTIMIZE TABLE", "KILL"}

// sqlKeywords follow other words, on every engine.
var sqlKeywords = []string{
	"ADD", "ALL", "AND", "ANY", "AS", "ASC", "BETWEEN", "BY", "CASCADE", "CASE",
	"CHECK", "COLUMN", "CONSTRAINT", "CROSS JOIN", "CURRENT_DATE", "CURRENT_TIMESTAMP",
	"DEFAULT", "DELETE", "DESC", "DISTINCT", "ELSE", "END", "EXCEPT", "EXISTS", "FALSE",
	"FOR UPDATE", "FOREIGN KEY", "FROM", "FULL JOIN", "GROUP BY", "HAVING", "IF EXISTS",
	"IF NOT EXISTS", "IN", "INDEX", "INNER JOIN", "INSERT", "INTERSECT", "INTERVAL", "INTO",
	"IS", "IS NOT NULL", "IS NULL", "JOIN", "KEY", "LEFT JOIN", "LIKE", "LIMIT", "NOT",
	"NULL", "OFFSET", "ON", "OR", "ORDER BY", "OUTER", "OVER", "PARTITION BY",
	"PRIMARY KEY", "RECURSIVE", "REFERENCES", "RIGHT JOIN", "SCHEMA", "SELECT", "SET",
	"TABLE", "THEN", "TRUE", "UNION", "UNION ALL", "UNIQUE", "UPDATE", "USING", "VALUES",
	"VIEW", "WHEN", "WHERE", "WINDOW", "WITH",
}

var pgKeywords = []string{
	"ILIKE", "LATERAL", "MATERIALIZED", "NULLS FIRST", "NULLS LAST", "ON CONFLICT",
	"DO NOTHING", "DO UPDATE SET", "ONLY", "RETURNING", "FILTER", "SIMILAR TO",
	"FETCH FIRST", "ROWS ONLY", "TABLESAMPLE",
}

var mysqlKeywords = []string{
	"DATABASE", "DATABASES", "DUPLICATE", "ENGINE", "FORCE INDEX", "IGNORE",
	"ON DUPLICATE KEY UPDATE", "PROCESSLIST", "REGEXP", "STATUS", "TABLES",
	"VARIABLES", "STRAIGHT_JOIN", "USE INDEX",
}

var mariadbKeywords = []string{"RETURNING", "SEQUENCE"}

// sqlFunctions exist on every engine; they are inserted with "(".
var sqlFunctions = []string{
	"ABS", "AVG", "CAST", "CEIL", "COALESCE", "CONCAT", "COUNT", "DENSE_RANK",
	"EXTRACT", "FIRST_VALUE", "FLOOR", "GREATEST", "LAG", "LAST_VALUE", "LEAD",
	"LEAST", "LEFT", "LENGTH", "LOWER", "MAX", "MD5", "MIN", "NOW", "NULLIF", "RANK",
	"REGEXP_REPLACE", "REPLACE", "RIGHT", "ROUND", "ROW_NUMBER", "SUBSTRING", "SUM",
	"TRIM", "UPPER",
}

var pgFunctions = []string{
	"AGE", "ARRAY_AGG", "ARRAY_LENGTH", "BOOL_AND", "BOOL_OR", "CURRENT_SETTING",
	"DATE_PART", "DATE_TRUNC", "GEN_RANDOM_UUID", "GENERATE_SERIES", "JSON_AGG",
	"JSON_BUILD_OBJECT", "JSONB_AGG", "JSONB_BUILD_OBJECT", "JSONB_PRETTY",
	"PG_CANCEL_BACKEND", "PG_RELATION_SIZE", "PG_SIZE_PRETTY", "PG_TERMINATE_BACKEND",
	"PG_TOTAL_RELATION_SIZE", "POSITION", "SPLIT_PART", "STRING_AGG", "TO_CHAR",
	"TO_DATE", "TO_TIMESTAMP", "UNNEST",
}

var mysqlFunctions = []string{
	"CHAR_LENGTH", "CONCAT_WS", "CURDATE", "DATE", "DATE_ADD", "DATE_FORMAT",
	"DATE_SUB", "DATEDIFF", "DAY", "FIND_IN_SET", "FROM_UNIXTIME", "GROUP_CONCAT",
	"HOUR", "IF", "IFNULL", "INSTR", "JSON_ARRAYAGG", "JSON_EXTRACT", "JSON_OBJECT",
	"JSON_OBJECTAGG", "JSON_UNQUOTE", "LOCATE", "MONTH", "STR_TO_DATE",
	"TIMESTAMPDIFF", "UNIX_TIMESTAMP", "UUID", "YEAR",
}

// pgReserved are Postgres key words that cannot be column or table names
// unquoted (reserved, and reserved but usable as function or type names).
// Checked against the Postgres 17 key word appendix.
var pgReserved = words(`ALL ANALYSE ANALYZE AND ANY ARRAY AS ASC ASYMMETRIC AUTHORIZATION
BINARY BOTH CASE CAST CHECK COLLATE COLLATION COLUMN CONCURRENTLY CONSTRAINT CREATE
CROSS CURRENT_CATALOG CURRENT_DATE CURRENT_ROLE CURRENT_SCHEMA CURRENT_TIME
CURRENT_TIMESTAMP CURRENT_USER DEFAULT DEFERRABLE DESC DISTINCT DO ELSE END EXCEPT
FALSE FETCH FOR FOREIGN FREEZE FROM FULL GRANT GROUP HAVING ILIKE IN INITIALLY INNER
INTERSECT INTO IS ISNULL JOIN LATERAL LEADING LEFT LIKE LIMIT LOCALTIME
LOCALTIMESTAMP NATURAL NOT NOTNULL NULL OFFSET ON ONLY OR ORDER OUTER OVERLAPS
PLACING PRIMARY REFERENCES RETURNING RIGHT SELECT SESSION_USER SIMILAR SOME
SYMMETRIC SYSTEM_USER TABLE TABLESAMPLE THEN TO TRAILING TRUE UNION UNIQUE USER
USING VARIADIC VERBOSE WHEN WHERE WINDOW WITH`)

// mysqlReserved are MySQL and MariaDB reserved words, which need
// backticks as names. Quoting a word that is not reserved does no harm.
// Checked against the MySQL 8.4 and MariaDB 11.4 reserved word lists.
var mysqlReserved = words(`ACCESSIBLE ADD ALL ALTER ANALYZE AND AS ASC ASENSITIVE BEFORE
BETWEEN BIGINT BINARY BLOB BOTH BY CALL CASCADE CASE CHANGE CHAR CHARACTER CHECK
COLLATE COLUMN CONDITION CONSTRAINT CONTINUE CONVERT CREATE CROSS CUBE CUME_DIST
CURRENT_DATE CURRENT_ROLE CURRENT_TIME CURRENT_TIMESTAMP CURRENT_USER CURSOR DATABASE
DATABASES DAY_HOUR DAY_MICROSECOND DAY_MINUTE DAY_SECOND DEC DECIMAL DECLARE DEFAULT
DELAYED DELETE DELETE_DOMAIN_ID DENSE_RANK DESC DESCRIBE DETERMINISTIC DISTINCT
DISTINCTROW DIV DO_DOMAIN_IDS DOUBLE DROP DUAL EACH ELSE ELSEIF EMPTY ENCLOSED
ESCAPED EXCEPT EXISTS EXIT EXPLAIN FALSE FETCH FIRST_VALUE FLOAT FLOAT4 FLOAT8 FOR
FORCE FOREIGN FROM FULLTEXT FUNCTION GENERAL GENERATED GET GRANT GROUP GROUPING
GROUPS HAVING HIGH_PRIORITY HOUR_MICROSECOND HOUR_MINUTE HOUR_SECOND IF IGNORE
IGNORE_DOMAIN_IDS IGNORE_SERVER_IDS IN INDEX INFILE INNER INOUT INSENSITIVE INSERT
INT INT1 INT2 INT3 INT4 INT8 INTEGER INTERSECT INTERVAL INTO IO_AFTER_GTIDS
IO_BEFORE_GTIDS IS ITERATE JOIN JSON_TABLE KEY KEYS KILL LAG LAST_VALUE LATERAL
LEAD LEADING LEAVE LEFT LIKE LIMIT LINEAR LINES LOAD LOCALTIME LOCALTIMESTAMP LOCK
LONG LONGBLOB LONGTEXT LOOP LOW_PRIORITY MASTER_BIND MASTER_HEARTBEAT_PERIOD
MASTER_SSL_VERIFY_SERVER_CERT MATCH MAXVALUE MEDIUMBLOB MEDIUMINT MEDIUMTEXT
MIDDLEINT MINUTE_MICROSECOND MINUTE_SECOND MOD MODIFIES NATURAL NOT
NO_WRITE_TO_BINLOG NTH_VALUE NTILE NULL NUMERIC OF OFFSET ON OPTIMIZE OPTION
OPTIONALLY OR ORDER OUT OUTER OUTFILE OVER PAGE_CHECKSUM PARSE_VCOL_EXPR PARTITION
PERCENT_RANK POSITION PRECISION PRIMARY PROCEDURE PURGE RANGE RANK READ READS
READ_WRITE REAL RECURSIVE REF_SYSTEM_ID REFERENCES REGEXP RELEASE RENAME REPEAT
REPLACE REQUIRE RESIGNAL RESTRICT RETURN RETURNING REVOKE RIGHT RLIKE ROW ROW_NUMBER
ROWS SCHEMA SCHEMAS SECOND_MICROSECOND SELECT SENSITIVE SEPARATOR SET SHOW SIGNAL
SLOW SMALLINT SPATIAL SPECIFIC SQL SQL_BIG_RESULT SQL_CALC_FOUND_ROWS
SQL_SMALL_RESULT SQLEXCEPTION SQLSTATE SQLWARNING SSL STARTING STATS_AUTO_RECALC
STATS_PERSISTENT STATS_SAMPLE_PAGES STORED STRAIGHT_JOIN SYSTEM TABLE TERMINATED
THEN TINYBLOB TINYINT TINYTEXT TO TRAILING TRIGGER TRUE UNDO UNION UNIQUE UNLOCK
UNSIGNED UPDATE USAGE USE USING UTC_DATE UTC_TIME UTC_TIMESTAMP VALUES VARBINARY
VARCHAR VARCHARACTER VARYING VIRTUAL WHEN WHERE WHILE WINDOW WITH WRITE XOR
YEAR_MONTH ZEROFILL`)

func words(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

// dialectWords are a flavor's statement starts, other keywords and
// functions.
// tableWords are the keywords that may stand where a table name goes
// (FROM ONLY t, JOIN LATERAL (…)); the dialect's keyword list decides
// which of them apply.
var tableWords = []string{"LATERAL", "ONLY"}

func dialectWords(f sqldb.Flavor) (starts, keywords, functions []string) {
	starts = slices.Clone(sqlStarts)
	keywords = slices.Clone(sqlKeywords)
	functions = slices.Clone(sqlFunctions)
	switch f {
	case sqldb.Postgres:
		starts = append(starts, pgStarts...)
		keywords = append(keywords, pgKeywords...)
		functions = append(functions, pgFunctions...)
	default:
		starts = append(starts, mysqlStarts...)
		keywords = append(keywords, mysqlKeywords...)
		functions = append(functions, mysqlFunctions...)
		if f == sqldb.MariaDB {
			keywords = append(keywords, mariadbKeywords...)
		}
	}
	return starts, keywords, functions
}

// QuoteIdent returns name as it must be written in a statement: bare when
// the engine reads it back unchanged, quoted ("…" on Postgres, `…` on
// MySQL / MariaDB) otherwise. Postgres folds bare names to lower case,
// so names with upper-case letters are quoted.
func QuoteIdent(f sqldb.Flavor, name string) string {
	if bareIdent(f, name) {
		return name
	}
	q := `"`
	if f != sqldb.Postgres {
		q = "`"
	}
	return q + strings.ReplaceAll(name, q, q+q) + q
}

func bareIdent(f sqldb.Flavor, name string) bool {
	if name == "" {
		return false
	}
	pg := f == sqldb.Postgres
	for i, r := range name {
		switch {
		case r == '_', r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
			if pg {
				return false
			}
		case r >= '0' && r <= '9', r == '$':
			// A leading digit can read as a number (MySQL allows some
			// such names, quoting is always safe).
			if i == 0 {
				return false
			}
		default:
			return false
		}
	}
	up := strings.ToUpper(name)
	if pg {
		return !pgReserved[up]
	}
	return !mysqlReserved[up]
}
