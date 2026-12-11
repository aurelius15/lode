package sqldb

import (
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Statement helpers for the Query tab. They look only at the words of a
// statement: comments, string literals and Postgres dollar-quoted bodies
// are skipped, so a keyword inside a string never counts, and a quoted
// identifier is never a keyword but may name a function ("nextval"(…)).
// They are guardrails for the UI (SPEC §7.2), not a SQL parser; the
// server's read-only session (SPEC §7.1) is the real protection.

// word is a word of a statement, upper-cased: a bare word or a quoted
// identifier.
type word struct {
	text string
	// quoted is set for a quoted identifier ("x", `x`; on MySQL also a
	// double-quoted string, an identifier under ANSI_QUOTES): it may name
	// a function but is never a keyword. Postgres matches quoted names
	// case-sensitively; lode matches them in any case, which can only
	// flag more.
	quoted bool
	// opaque is set for a Postgres U&"…" identifier, whose Unicode escapes
	// lode does not decode: called, it may be any function.
	opaque bool
	// call is set when the next token is "(" (a function call such as
	// REPLACE(…), not the REPLACE statement); white space and comments
	// may sit between the name and the parenthesis.
	call bool
	// args is set for a call whose parentheses hold something
	// (LAST_INSERT_ID(5), not LAST_INSERT_ID()).
	args bool
}

// is reports whether w is the keyword kw (upper case); quoted identifiers
// are never keywords.
func (w word) is(kw string) bool { return !w.quoted && w.text == kw }

// TrimStatement removes surrounding white space and trailing semicolons,
// so "select 1;" runs as one statement on every engine.
func TrimStatement(s string) string {
	return strings.TrimRight(strings.TrimSpace(s), "; \t\r\n")
}

// Blank reports whether a statement has nothing to run (only white space,
// semicolons and comments).
func Blank(f Flavor, stmt string) bool {
	return !scan(f, stmt).code
}

// readStatements start statements that only read. SHOW and HELP never
// write, whatever follows; the others are checked for data-modifying
// keywords (on MySQL DESCRIBE / DESC are synonyms of EXPLAIN, and DESC
// ANALYZE runs the statement).
var readStatements = []string{"SELECT", "WITH", "VALUES", "TABLE", "EXPLAIN", "SHOW", "DESCRIBE", "DESC", "HELP"}

// writeWords make a read statement a write: data-modifying CTEs (WITH …
// DELETE), SELECT … INTO (creates a table or writes a file), EXPLAIN
// ANALYZE of a write, SELECT … FOR UPDATE (locks rows).
var writeWords = []string{
	"INSERT", "UPDATE", "DELETE", "MERGE", "UPSERT", "INTO", "TRUNCATE",
	"CREATE", "DROP", "ALTER", "GRANT", "REVOKE", "COPY", "CALL", "LOCK",
}

// pgWriteFunctions are Postgres built-ins with side effects beyond their
// result: sequences, settings, advisory locks (pgWritePrefixes), other
// sessions, server state (reload, WAL switch, log rotation, backups,
// promotion, replication slots and origins), notifications, statistics
// resets, large objects and server files, transaction ids that get
// assigned, and functions that run SQL given as text (query_to_xml,
// ts_stat, ts_rewrite), which this check cannot see into. Checked against
// Postgres 13–17 (and the contrib modules adminpack, pg_stat_statements;
// dblink is in pgWritePrefixes).
var pgWriteFunctions = []string{
	"NEXTVAL", "SETVAL", "SET_CONFIG",
	"PG_CANCEL_BACKEND", "PG_TERMINATE_BACKEND",
	"PG_RELOAD_CONF", "PG_ROTATE_LOGFILE", "PG_SWITCH_WAL", "PG_SWITCH_XLOG",
	"PG_CREATE_RESTORE_POINT", "PG_PROMOTE", "PG_WAL_REPLAY_PAUSE", "PG_WAL_REPLAY_RESUME",
	"PG_BACKUP_START", "PG_BACKUP_STOP", "PG_START_BACKUP", "PG_STOP_BACKUP",
	"PG_CREATE_PHYSICAL_REPLICATION_SLOT", "PG_CREATE_LOGICAL_REPLICATION_SLOT", "PG_DROP_REPLICATION_SLOT",
	"PG_COPY_PHYSICAL_REPLICATION_SLOT", "PG_COPY_LOGICAL_REPLICATION_SLOT", "PG_REPLICATION_SLOT_ADVANCE",
	"PG_LOGICAL_SLOT_GET_CHANGES", "PG_LOGICAL_SLOT_GET_BINARY_CHANGES", "PG_LOGICAL_EMIT_MESSAGE",
	"PG_REPLICATION_ORIGIN_CREATE", "PG_REPLICATION_ORIGIN_DROP", "PG_REPLICATION_ORIGIN_ADVANCE",
	"PG_REPLICATION_ORIGIN_SESSION_SETUP", "PG_REPLICATION_ORIGIN_SESSION_RESET",
	"PG_REPLICATION_ORIGIN_XACT_SETUP", "PG_REPLICATION_ORIGIN_XACT_RESET",
	"PG_NOTIFY", "PG_IMPORT_SYSTEM_COLLATIONS", "PG_STAT_STATEMENTS_RESET",
	"LO_CREAT", "LO_CREATE", "LO_IMPORT", "LO_EXPORT", "LO_UNLINK", "LO_PUT", "LO_FROM_BYTEA",
	"LO_TRUNCATE", "LO_TRUNCATE64", "LOWRITE",
	"PG_FILE_WRITE", "PG_FILE_RENAME", "PG_FILE_UNLINK", "PG_FILE_SYNC",
	"TXID_CURRENT", "PG_CURRENT_XACT_ID",
	"QUERY_TO_XML", "QUERY_TO_XMLSCHEMA", "QUERY_TO_XML_AND_XMLSCHEMA", "TS_STAT", "TS_REWRITE",
}

// pgWritePrefixes name families of such built-ins: every advisory lock
// and unlock function, the statistics resets, and the dblink module's
// functions, which run SQL on a connection of their own that is not
// read-only (dblink, dblink_exec, dblink_send_query, …). Checked against
// Postgres 13–17.
var pgWritePrefixes = []string{"PG_ADVISORY_", "PG_TRY_ADVISORY_", "PG_STAT_RESET", "DBLINK"}

// mysqlWriteFunctions are MySQL / MariaDB built-ins with side effects:
// named locks, MariaDB sequences (NEXTVAL / SETVAL; NEXT VALUE FOR is
// checked separately) and LAST_INSERT_ID(expr), which sets the session's
// value (without an argument it only reads it). SLEEP is not on the list:
// it holds a connection but changes nothing. Checked against MySQL 8.0,
// 8.4 and MariaDB 10.6, 11.4.
var mysqlWriteFunctions = []string{"GET_LOCK", "RELEASE_LOCK", "RELEASE_ALL_LOCKS", "NEXTVAL", "SETVAL"}

// writesByCall reports whether a function call w has side effects (see
// pgWriteFunctions, mysqlWriteFunctions); on Postgres a called U&"…"
// identifier may be any of them.
func writesByCall(f Flavor, w word) bool {
	if !w.call {
		return false
	}
	if f == Postgres {
		return w.opaque || slices.Contains(pgWriteFunctions, w.text) ||
			slices.ContainsFunc(pgWritePrefixes, func(p string) bool { return strings.HasPrefix(w.text, p) })
	}
	return slices.Contains(mysqlWriteFunctions, w.text) || w.text == "LAST_INSERT_ID" && w.args
}

// MayWrite reports whether a statement may change data, schema or session
// state: everything except SELECT, WITH, VALUES, TABLE and EXPLAIN without
// data-modifying keywords or calls of built-in functions with side effects
// (nextval, pg_terminate_backend, GET_LOCK, …; see pgWriteFunctions and
// mysqlWriteFunctions), and SHOW / DESCRIBE / HELP. Text holding several
// statements (a semicolon followed by more code) may write whatever the
// first one is: a driver that runs them all (MySQL with multiStatements)
// would run the rest unchecked. Used for the prod confirmation (SPEC
// §7.2). User-defined functions with side effects are not detected: the
// read-only session is the real protection.
func MayWrite(f Flavor, stmt string) bool {
	sc := scan(f, stmt)
	switch {
	case sc.multi:
		return true
	case len(sc.words) == 0:
		return false
	}
	words := sc.words
	first := words[0]
	switch {
	case first.quoted || !slices.Contains(readStatements, first.text):
		return true
	case first.text == "SHOW" || first.text == "HELP":
		return false
	}
	for i, w := range words[1:] {
		switch {
		case !w.call && !w.quoted && slices.Contains(writeWords, w.text):
			return true
		case writesByCall(f, w):
			return true
		case f == MariaDB && w.is("NEXT") && i+3 < len(words) && words[i+2].is("VALUE") && words[i+3].is("FOR"):
			// MariaDB's NEXT VALUE FOR seq advances the sequence.
			return true
		}
	}
	return false
}

// sessionStatements change the state of the connection they run on
// (transactions, settings, current database, locks, prepared statements,
// cursors, notifications).
var sessionStatements = []string{
	"BEGIN", "START", "SET", "RESET", "USE", "LOCK", "XA", "SAVEPOINT",
	"LISTEN", "PREPARE", "DECLARE", "DISCARD", "LOAD", "HANDLER",
}

// sessionFunctions hold session-level state when called: advisory locks,
// named locks and settings.
var sessionFunctions = []string{
	"PG_ADVISORY_LOCK", "PG_ADVISORY_LOCK_SHARED", "PG_TRY_ADVISORY_LOCK", "PG_TRY_ADVISORY_LOCK_SHARED",
	"SET_CONFIG", "GET_LOCK",
}

// ChangesSession reports whether a statement changes the state of its
// connection: session statements (BEGIN, SET, USE, LOCK, …), temporary
// tables, advisory / named locks and set_config, or text holding several
// statements (any of them could). The Query tab runs each statement on a
// pooled connection and closes the connection after such statements, so
// the state cannot leak into later requests (a lock is released with it).
func ChangesSession(f Flavor, stmt string) bool {
	sc := scan(f, stmt)
	switch {
	case sc.multi:
		return true
	case len(sc.words) == 0:
		return false
	}
	if first := sc.words[0]; !first.quoted && slices.Contains(sessionStatements, first.text) {
		return true
	}
	for _, w := range sc.words {
		switch {
		case w.call && (w.opaque || slices.Contains(sessionFunctions, w.text)):
			return true
		case !w.call && (w.is("TEMP") || w.is("TEMPORARY")):
			return true
		}
	}
	return false
}

// explainable start the queries Explain takes: reads that have a plan.
// MariaDB has no TABLE statement, and its ANALYZE must never be followed
// by TABLE (ANALYZE TABLE updates statistics), so there it takes only
// SELECT, WITH and VALUES.
var explainable = []string{"SELECT", "WITH", "VALUES", "TABLE"}

// Errors of Explain.
var (
	// ErrExplainTwice is returned for a statement that shows a plan
	// already (EXPLAIN, DESCRIBE, DESC; on MariaDB also ANALYZE).
	ErrExplainTwice = errors.New("the statement is an EXPLAIN or DESCRIBE already: pass the query itself")
	// ErrNotExplainable is returned for anything else but one query.
	ErrNotExplainable = errors.New("only one SELECT, WITH, VALUES or TABLE statement can be explained")
)

// Explain returns the statement that shows the plan of query, one
// statement starting with SELECT, WITH, VALUES or TABLE (on MariaDB not
// TABLE), in the form the engine prints for people (PlanFormat). With
// analyze set the query runs and the plan holds actual rows and times;
// its rows are discarded. Explain does not judge whether the query may
// write (WITH … DELETE, nextval): callers check MayWrite first.
func Explain(f Flavor, query string, analyze bool) (string, error) {
	query = TrimStatement(query)
	sc := scan(f, query)
	switch {
	case !sc.code:
		return "", ErrEmptyStatement
	case sc.multi || len(sc.words) == 0:
		return "", ErrNotExplainable
	}
	first := sc.words[0]
	switch {
	case first.is("EXPLAIN"), first.is("DESCRIBE"), first.is("DESC"), f == MariaDB && first.is("ANALYZE"):
		return "", ErrExplainTwice
	case first.quoted, !slices.Contains(explainable, first.text), f == MariaDB && first.text == "TABLE":
		return "", ErrNotExplainable
	}
	var prefix string
	switch {
	case f == Postgres && analyze:
		prefix = pgExplainAnalyze
	case f == Postgres:
		prefix = pgExplain
	case f == MariaDB && analyze:
		prefix = mariadbExplainAnalyze
	case f == MariaDB:
		prefix = mariadbExplain
	case analyze:
		prefix = mysqlExplainAnalyze
	default:
		prefix = mysqlExplain
	}
	return prefix + query, nil
}

// PlanFormat names the format of Explain's plans: "text" on Postgres,
// "tree" on MySQL, "json" on MariaDB.
func PlanFormat(f Flavor) string {
	switch f {
	case MySQL:
		return "tree"
	case MariaDB:
		return "json"
	default:
		return "text"
	}
}

// scanned is what scan finds in a statement.
type scanned struct {
	words []word
	// code is set when there is anything outside comments, white space
	// and semicolons.
	code bool
	// multi is set when code follows a semicolon that follows code: the
	// text holds several statements.
	multi bool
}

// scanner is scan's state between tokens.
type scanner struct {
	scanned
	// last is the index in words of the latest token when it is a word,
	// else -1; open is the index of the call whose "(" is the latest
	// token, else -1.
	last, open int
	// sep is set once a semicolon follows code.
	sep bool
}

// add records a token other than white space and comments: the word w,
// or (w nil) another token starting with byte c. A word whose next token
// is "(" is a call, whatever white space and comments sit in between.
func (sc *scanner) add(c byte, w *word) {
	if sc.open >= 0 {
		sc.words[sc.open].args = c != ')'
		sc.open = -1
	}
	if c == '(' && sc.last >= 0 {
		sc.words[sc.last].call = true
		sc.open = sc.last
	}
	prev := sc.last
	sc.last = -1
	if c == ';' {
		sc.sep = sc.sep || sc.code
		return
	}
	sc.code = true
	sc.multi = sc.multi || sc.sep
	if w == nil {
		return
	}
	if w.is("UESCAPE") && prev >= 0 && sc.words[prev].opaque {
		// U&"…" UESCAPE '!' (…): the clause sits between the name and
		// its parenthesis, so the call cannot be seen; assume one.
		sc.words[prev].call = true
	}
	sc.words = append(sc.words, *w)
	sc.last = len(sc.words) - 1
}

// scan returns the words of stmt (bare words and quoted identifiers),
// whether it has any code outside comments and white space, and whether
// it holds several statements.
func scan(f Flavor, s string) scanned {
	sc := scanner{last: -1, open: -1}
	pg := f == Postgres
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v':
			// \v too: MySQL takes it as white space (counting it can only
			// flag more).
			i++
		case c == '-' && strings.HasPrefix(s[i:], "--") && (pg || i+2 >= len(s) || s[i+2] <= ' '),
			c == '#' && !pg:
			// MySQL needs white space (or a control character) after
			// "--" for a comment: 1--1 is arithmetic.
			i = skipLine(s, i)
		case c == '/' && strings.HasPrefix(s[i:], "/*"):
			if n := executableComment(s[i:], pg); n > 0 {
				// MySQL runs the body of /*! … */ (MariaDB also
				// /*M! … */): read it as code; the closing */ is skipped
				// below.
				i += n
				for i < len(s) && s[i] >= '0' && s[i] <= '9' {
					i++
				}
				continue
			}
			i = skipBlockComment(s, i, pg)
		case c == '*' && !pg && strings.HasPrefix(s[i:], "*/"):
			i += 2
		case c == '\'':
			backslash := !pg || i > 0 && (s[i-1] == 'E' || s[i-1] == 'e') && (i < 2 || !isWordByte(s[i-2]))
			i = skipQuoted(s, i, '\'', backslash)
			sc.add(c, nil)
		case c == '"', c == '`' && !pg:
			// A quoted identifier (on MySQL "…" is a string unless
			// ANSI_QUOTES is on; read as a name, it can only flag more).
			end := skipQuoted(s, i, c, c == '"' && !pg)
			w := word{text: strings.ToUpper(unquote(s[i:end], c)), quoted: true}
			// Postgres U&"…" may spell the name with escapes.
			w.opaque = pg && i >= 2 && s[i-1] == '&' && (s[i-2] == 'U' || s[i-2] == 'u') && (i < 3 || !isWordByte(s[i-3]))
			i = end
			sc.add(c, &w)
		case c == '$' && pg:
			if end, ok := skipDollar(s, i); ok {
				i = end
			} else {
				i++
			}
			sc.add(c, nil)
		case isWordStart(s, i):
			j := i
			for j < len(s) && isWordByte(s[j]) {
				j++
			}
			sc.add(c, &word{text: strings.ToUpper(s[i:j])})
			i = j
		default:
			_, n := utf8.DecodeRuneInString(s[i:])
			i += n
			sc.add(c, nil)
		}
	}
	return sc.scanned
}

// unquote returns the name inside a quoted identifier tok (quote q
// included; a doubled quote stands for one).
func unquote(tok string, q byte) string {
	body := strings.TrimSuffix(tok[1:], string(q))
	return strings.ReplaceAll(body, string([]byte{q, q}), string(q))
}

// executableComment returns the length of a MySQL / MariaDB executable
// comment opener at the start of s (/*!, /*+, /*M!), or 0.
func executableComment(s string, pg bool) int {
	switch {
	case pg:
		return 0
	case strings.HasPrefix(s, "/*!"), strings.HasPrefix(s, "/*+"):
		return 3
	case strings.HasPrefix(s, "/*M!"):
		return 4
	}
	return 0
}

func isWordByte(b byte) bool {
	return b == '_' || b == '$' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= utf8.RuneSelf
}

func isWordStart(s string, i int) bool {
	r, _ := utf8.DecodeRuneInString(s[i:])
	return r == '_' || unicode.IsLetter(r)
}

func skipLine(s string, i int) int {
	if j := strings.IndexByte(s[i:], '\n'); j >= 0 {
		return i + j + 1
	}
	return len(s)
}

// skipBlockComment skips /* … */; Postgres comments nest.
func skipBlockComment(s string, i int, nest bool) int {
	depth := 0
	for i < len(s) {
		switch {
		case strings.HasPrefix(s[i:], "/*"):
			if depth == 0 || nest {
				depth++
			}
			i += 2
		case strings.HasPrefix(s[i:], "*/"):
			depth--
			i += 2
			if depth == 0 {
				return i
			}
		default:
			i++
		}
	}
	return len(s)
}

// skipQuoted skips a quoted literal or identifier starting at s[i] == q;
// a doubled quote is an escaped quote, and so is \q when backslash is set.
func skipQuoted(s string, i int, q byte, backslash bool) int {
	for i++; i < len(s); i++ {
		switch {
		case backslash && s[i] == '\\':
			i++
		case s[i] == q:
			if i+1 < len(s) && s[i+1] == q {
				i++
				continue
			}
			return i + 1
		}
	}
	return len(s)
}

// skipDollar skips a Postgres dollar-quoted string ($$…$$, $tag$…$tag$)
// starting at s[i] == '$'. It reports false for anything else ($1).
func skipDollar(s string, i int) (int, bool) {
	j := i + 1
	for j < len(s) && s[j] != '$' {
		if !isWordByte(s[j]) || s[j] == '$' || j == i+1 && s[j] >= '0' && s[j] <= '9' {
			return 0, false
		}
		j++
	}
	if j >= len(s) {
		return 0, false
	}
	tag := s[i : j+1]
	if end := strings.Index(s[j+1:], tag); end >= 0 {
		return j + 1 + end + len(tag), true
	}
	return len(s), true
}
