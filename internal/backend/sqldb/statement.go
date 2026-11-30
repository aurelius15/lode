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

// MayWrite reports whether a statement may change data, schema or session
// state: everything except SELECT, WITH, VALUES, TABLE and EXPLAIN without
// data-modifying keywords, and SHOW / DESCRIBE / HELP. Used for the prod
// confirmation (SPEC §7.2). Functions with side effects called from a
// SELECT are not detected.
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
	for _, w := range words[1:] {
		if !w.call && slices.Contains(writeWords, w.text) {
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
			k := j
			for k < len(s) && (s[k] == ' ' || s[k] == '\t' || s[k] == '\n' || s[k] == '\r') {
				k++
			}
			words = append(words, word{text: strings.ToUpper(s[i:j]), call: k < len(s) && s[k] == '('})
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
