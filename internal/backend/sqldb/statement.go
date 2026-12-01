package sqldb

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Statement helpers for the Query tab. They look only at the bare words of
// a statement: comments, string literals, quoted identifiers and Postgres
// dollar-quoted bodies are skipped, so a keyword inside a string never
// counts. They are guardrails for the UI (SPEC §7.2), not a SQL parser; the
// server's read-only session (SPEC §7.1) is the real protection.

// word is a bare word of a statement, upper-cased.
type word struct {
	text string
	// call is set when the word is directly followed by "(" (a function
	// call such as REPLACE(…), not the REPLACE statement).
	call bool
	// args is set for a call whose parentheses hold something
	// (LAST_INSERT_ID(5), not LAST_INSERT_ID()).
	args bool
}

// TrimStatement removes surrounding white space and trailing semicolons,
// so "select 1;" runs as one statement on every engine.
func TrimStatement(s string) string {
	return strings.TrimRight(strings.TrimSpace(s), "; \t\r\n")
}

// Blank reports whether a statement has nothing to run (only white space,
// semicolons and comments).
func Blank(f Flavor, stmt string) bool {
	_, code := scan(f, stmt)
	return !code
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
// resets, large objects and server files, remote writes (dblink_exec), and
// transaction ids that get assigned. Checked against Postgres 13–17 (and
// the contrib modules dblink, adminpack, pg_stat_statements).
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
	"DBLINK_EXEC", "TXID_CURRENT", "PG_CURRENT_XACT_ID",
}

// pgWritePrefixes name families of such built-ins: every advisory lock
// and unlock function, and the statistics resets. Checked against
// Postgres 13–17.
var pgWritePrefixes = []string{"PG_ADVISORY_", "PG_TRY_ADVISORY_", "PG_STAT_RESET"}

// mysqlWriteFunctions are MySQL / MariaDB built-ins with side effects:
// named locks, MariaDB sequences (NEXTVAL / SETVAL; NEXT VALUE FOR is
// checked separately) and LAST_INSERT_ID(expr), which sets the session's
// value (without an argument it only reads it). SLEEP is not on the list:
// it holds a connection but changes nothing. Checked against MySQL 8.0,
// 8.4 and MariaDB 10.6, 11.4.
var mysqlWriteFunctions = []string{"GET_LOCK", "RELEASE_LOCK", "RELEASE_ALL_LOCKS", "NEXTVAL", "SETVAL"}

// writesByCall reports whether a function call w has side effects (see
// pgWriteFunctions, mysqlWriteFunctions).
func writesByCall(f Flavor, w word) bool {
	if !w.call {
		return false
	}
	if f == Postgres {
		return slices.Contains(pgWriteFunctions, w.text) ||
			slices.ContainsFunc(pgWritePrefixes, func(p string) bool { return strings.HasPrefix(w.text, p) })
	}
	return slices.Contains(mysqlWriteFunctions, w.text) || w.text == "LAST_INSERT_ID" && w.args
}

// MayWrite reports whether a statement may change data, schema or session
// state: everything except SELECT, WITH, VALUES, TABLE and EXPLAIN without
// data-modifying keywords or calls of built-in functions with side effects
// (nextval, pg_terminate_backend, GET_LOCK, …; see pgWriteFunctions and
// mysqlWriteFunctions), and SHOW / DESCRIBE / HELP. Used for the prod
// confirmation (SPEC §7.2). User-defined functions with side effects are
// not detected: the read-only session is the real protection.
func MayWrite(f Flavor, stmt string) bool {
	words, _ := scan(f, stmt)
	if len(words) == 0 {
		return false
	}
	first := words[0].text
	switch {
	case !slices.Contains(readStatements, first):
		return true
	case first == "SHOW" || first == "HELP":
		return false
	}
	for i, w := range words[1:] {
		switch {
		case !w.call && slices.Contains(writeWords, w.text):
			return true
		case writesByCall(f, w):
			return true
		case f == MariaDB && w.text == "NEXT" && i+3 < len(words) && words[i+2].text == "VALUE" && words[i+3].text == "FOR":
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
// tables, advisory / named locks and set_config. The Query tab runs each
// statement on a pooled connection and closes the connection after such
// statements, so the state cannot leak into later requests (a lock is
// released with it).
func ChangesSession(f Flavor, stmt string) bool {
	words, _ := scan(f, stmt)
	if len(words) == 0 {
		return false
	}
	if slices.Contains(sessionStatements, words[0].text) {
		return true
	}
	for _, w := range words {
		switch {
		case w.call && slices.Contains(sessionFunctions, w.text):
			return true
		case !w.call && (w.text == "TEMP" || w.text == "TEMPORARY"):
			return true
		}
	}
	return false
}

// scan returns the bare words of stmt and whether it has any code outside
// comments and white space.
func scan(f Flavor, s string) ([]word, bool) {
	var (
		words []word
		code  bool
	)
	pg := f == Postgres
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == ';':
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
			code = true
			backslash := !pg || i > 0 && (s[i-1] == 'E' || s[i-1] == 'e') && (i < 2 || !isWordByte(s[i-2]))
			i = skipQuoted(s, i, '\'', backslash)
		case c == '"':
			code = true
			i = skipQuoted(s, i, '"', !pg)
		case c == '`' && !pg:
			code = true
			i = skipQuoted(s, i, '`', false)
		case c == '$' && pg:
			code = true
			if end, ok := skipDollar(s, i); ok {
				i = end
			} else {
				i++
			}
		case isWordStart(s, i):
			code = true
			j := i
			for j < len(s) && isWordByte(s[j]) {
				j++
			}
			k := skipBlanks(s, j)
			w := word{text: strings.ToUpper(s[i:j]), call: k < len(s) && s[k] == '('}
			if w.call {
				a := skipBlanks(s, k+1)
				w.args = a < len(s) && s[a] != ')'
			}
			words = append(words, w)
			i = j
		default:
			code = true
			_, n := utf8.DecodeRuneInString(s[i:])
			i += n
		}
	}
	return words, code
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

// skipBlanks returns the index of the first byte at or after i that is not
// white space.
func skipBlanks(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
		i++
	}
	return i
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
