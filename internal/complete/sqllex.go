package complete

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/aurelius15/lode/internal/backend/sqldb"
)

// tokKind is the kind of a SQL token.
type tokKind int

const (
	tNone    tokKind = iota // no token (the zero value)
	tWord                   // bare word: keyword or name
	tQuoted                 // quoted identifier ("…" on Postgres, `…` on MySQL)
	tString                 // string literal, dollar-quoted body
	tNumber                 // number, or a Postgres $1 parameter
	tPunct                  // . , ( ) ;
	tOp                     // any other symbol
	tComment                // -- … , # … (MySQL), /* … */
)

// token is one lexed piece of a statement; start and end are byte
// offsets (end exclusive).
type token struct {
	kind       tokKind
	start, end int
	// text is the word as written, a quoted identifier's name (quotes
	// removed, doubled quotes undone) or the punctuation / symbol.
	text string
	// open is set for a literal, quoted identifier or block comment that
	// runs to the end of the text.
	open bool
	// line is set for a line comment (it ends before the newline).
	line bool
}

// upper is a bare word upper-cased ("" for other tokens).
func (t token) upper() string {
	if t.kind != tWord {
		return ""
	}
	return strings.ToUpper(t.text)
}

// is reports whether t is punctuation p.
func (t token) is(p string) bool { return t.kind == tPunct && t.text == p }

// name reports whether t can be a name (a bare word or quoted identifier).
func (t token) name() bool { return t.kind == tWord || t.kind == tQuoted }

// lex splits s into tokens. Its rules follow the engines' lexers closely
// enough for completion: comments, string literals (backslash escapes on
// MySQL, E'…' and dollar quotes on Postgres) and quoted identifiers are
// single tokens.
func lex(f sqldb.Flavor, s string) []token {
	pg := f == sqldb.Postgres
	var out []token
	for i := 0; i < len(s); {
		c := s[i]
		start := i
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f':
			i++
			continue
		case c == '-' && strings.HasPrefix(s[i:], "--") && (pg || i+2 >= len(s) || s[i+2] <= ' '),
			c == '#' && !pg:
			end := strings.IndexByte(s[i:], '\n')
			if end < 0 {
				end = len(s) - i
			}
			i += end
			out = append(out, token{kind: tComment, start: start, end: i, line: true})
			continue
		case c == '/' && strings.HasPrefix(s[i:], "/*"):
			end, open := blockComment(s, i, pg)
			i = end
			out = append(out, token{kind: tComment, start: start, end: i, open: open})
			continue
		case c == '\'':
			backslash := !pg || start > 0 && (s[start-1] == 'E' || s[start-1] == 'e')
			end, open := quoted(s, i, '\'', backslash)
			i = end
			out = append(out, token{kind: tString, start: start, end: i, open: open})
			continue
		case c == '"' && !pg:
			end, open := quoted(s, i, '"', true)
			i = end
			out = append(out, token{kind: tString, start: start, end: i, open: open})
			continue
		case c == '"' && pg, c == '`' && !pg:
			end, open := quoted(s, i, c, false)
			i = end
			body := s[start+1 : end]
			if !open {
				body = body[:len(body)-1]
			}
			name := strings.ReplaceAll(body, string([]byte{c, c}), string(c))
			out = append(out, token{kind: tQuoted, start: start, end: i, text: name, open: open})
			continue
		case c == '$' && pg && i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '9':
			i++
			for i < len(s) && s[i] >= '0' && s[i] <= '9' {
				i++
			}
			out = append(out, token{kind: tNumber, start: start, end: i, text: s[start:i]})
			continue
		case c == '$' && pg:
			if end, open, ok := dollar(s, i); ok {
				i = end
				out = append(out, token{kind: tString, start: start, end: i, open: open})
				continue
			}
		case c >= '0' && c <= '9':
			for i < len(s) && (wordByte(s[i]) || s[i] == '.') {
				i++
			}
			out = append(out, token{kind: tNumber, start: start, end: i, text: s[start:i]})
			continue
		case wordStart(s, i):
			for i < len(s) && wordByte(s[i]) {
				i++
			}
			out = append(out, token{kind: tWord, start: start, end: i, text: s[start:i]})
			continue
		case c == '.' || c == ',' || c == '(' || c == ')' || c == ';':
			i++
			out = append(out, token{kind: tPunct, start: start, end: i, text: s[start:i]})
			continue
		}
		_, n := utf8.DecodeRuneInString(s[i:])
		i += n
		out = append(out, token{kind: tOp, start: start, end: i, text: s[start:i]})
	}
	return out
}

func wordByte(b byte) bool {
	return b == '_' || b == '$' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= utf8.RuneSelf
}

func wordStart(s string, i int) bool {
	r, _ := utf8.DecodeRuneInString(s[i:])
	return r == '_' || unicode.IsLetter(r)
}

// blockComment returns the end of the comment starting at s[i] and
// whether it is unterminated; Postgres comments nest.
func blockComment(s string, i int, nest bool) (int, bool) {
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
				return i, false
			}
		default:
			i++
		}
	}
	return len(s), true
}

// quoted returns the end of the literal or identifier quoted with q at
// s[i] and whether it is unterminated.
func quoted(s string, i int, q byte, backslash bool) (int, bool) {
	for i++; i < len(s); i++ {
		switch {
		case backslash && s[i] == '\\':
			i++
		case s[i] == q:
			if i+1 < len(s) && s[i+1] == q {
				i++
				continue
			}
			return i + 1, false
		}
	}
	return len(s), true
}

// dollar returns the end of a Postgres dollar-quoted string at s[i] ($$ or
// $tag$), whether it is unterminated, and false when s[i] starts none.
func dollar(s string, i int) (int, bool, bool) {
	j := i + 1
	for j < len(s) && s[j] != '$' {
		if !wordByte(s[j]) || s[j] == '$' {
			return 0, false, false
		}
		j++
	}
	if j >= len(s) {
		return 0, false, false
	}
	tag := s[i : j+1]
	if k := strings.Index(s[j+1:], tag); k >= 0 {
		return j + 1 + k + len(tag), false, true
	}
	return len(s), true, true
}
