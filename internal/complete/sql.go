package complete

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/aurelius15/lode/internal/backend/sqldb"
)

// TableRef names a table of the catalog.
type TableRef struct {
	Namespace, Name string
}

// ColumnsFunc returns a table's columns; ok is false while they are not
// loaded.
type ColumnsFunc func(t TableRef) (cols []sqldb.Column, ok bool)

// SQL completes SQL statements against a catalog. The zero catalog (nil)
// completes keywords and functions only.
type SQL struct {
	flavor  sqldb.Flavor
	cat     *sqldb.Catalog
	columns ColumnsFunc

	byNS  map[string][]sqldb.CatalogTable // lower-cased namespace →
	nsOf  map[string]string               // lower-cased namespace → as named
	nsAll []string                        // namespaces, catalog order
	path  map[string]int                  // lower-cased namespace → position in Path

	starts, keywords, functions []string
	tableWords                  []string        // keywords offered where a table name goes
	stop                        map[string]bool // words that end a FROM item
}

// NewSQL returns a completer for flavor f. cat may be nil while the
// catalog loads; columns may be nil when no columns are known.
func NewSQL(f sqldb.Flavor, cat *sqldb.Catalog, columns ColumnsFunc) *SQL {
	s := &SQL{flavor: f, cat: cat, columns: columns,
		byNS: map[string][]sqldb.CatalogTable{}, nsOf: map[string]string{}, path: map[string]int{}}
	s.starts, s.keywords, s.functions = dialectWords(f)
	for _, w := range s.keywords {
		if slices.Contains(tableWords, w) {
			s.tableWords = append(s.tableWords, w)
		}
	}
	s.stop = map[string]bool{}
	for _, list := range [][]string{s.starts, s.keywords} {
		for _, k := range list {
			s.stop[strings.Fields(k)[0]] = true
		}
	}
	for k := range pgReserved {
		s.stop[k] = true
	}
	for k := range mysqlReserved {
		s.stop[k] = true
	}
	if cat == nil {
		return s
	}
	for _, t := range cat.Tables {
		k := strings.ToLower(t.Namespace)
		if _, ok := s.nsOf[k]; !ok {
			s.nsOf[k] = t.Namespace
			s.nsAll = append(s.nsAll, t.Namespace)
		}
		s.byNS[k] = append(s.byNS[k], t)
	}
	for i, ns := range cat.Path {
		k := strings.ToLower(ns)
		if _, ok := s.path[k]; !ok {
			s.path[k] = i
		}
	}
	return s
}

// isSystem reports a system namespace: its tables rank after the user's.
func (s *SQL) isSystem(ns string) bool {
	switch strings.ToLower(ns) {
	case "pg_catalog", "information_schema", "mysql", "performance_schema", "sys":
		return true
	}
	return false
}

// ref is a table named in a statement.
type ref struct {
	table TableRef
	alias string
	ok    bool // found in the catalog
}

// context is what the cursor is placed in.
type context int

const (
	ctxNone      context = iota
	ctxStatement         // the first word of a statement
	ctxTable             // after FROM, JOIN, UPDATE, INTO, …
	ctxQualified         // after "name."
	ctxName              // where a column or expression may go
	ctxAfterName         // after a value, where a keyword is likely
)

// Complete returns the candidates for the word at cursor (a rune offset
// into text) and the tables whose columns are needed but not loaded.
func (s *SQL) Complete(text string, cursor int) (Result, []TableRef) {
	cur := byteOffset(text, cursor)
	toks := lex(s.flavor, text)

	var r Result
	ws, we := cur, cur // the word around the cursor, bytes
	quote := byte(0)
	for _, t := range toks {
		inside := t.start < cur && (cur < t.end || cur == t.end && (t.open || t.line))
		if !inside {
			continue
		}
		switch t.kind {
		case tComment, tString:
			return Result{}, nil
		case tQuoted:
			ws, we, quote = t.start, t.end, text[t.start]
		}
	}
	if quote == 0 {
		for ws > 0 && wordByte(text[ws-1]) {
			ws--
		}
		for we < len(text) && wordByte(text[we]) {
			we++
		}
		if ws < cur && !wordStart(text, ws) {
			return Result{}, nil // a number or $1
		}
		r.Prefix = text[ws:cur]
	} else {
		r.Prefix = strings.ReplaceAll(text[ws+1:cur], string([]byte{quote, quote}), string(quote))
	}
	r.Before = utf8.RuneCountInString(text[ws:cur])
	r.After = utf8.RuneCountInString(text[cur:we])
	r.Auto = cur > ws

	// The statement around the cursor, without comments and without the
	// word being typed.
	var stmt []token
	anchor := -1 // index in stmt of the first token after the cursor's word
	for _, t := range toks {
		if t.kind == tComment {
			continue
		}
		if t.is(";") {
			if t.end <= ws {
				stmt = stmt[:0]
				continue
			}
			break
		}
		if t.start >= ws && t.end <= we && t.start < we {
			continue // the word itself
		}
		if anchor < 0 && t.start >= we {
			anchor = len(stmt)
		}
		stmt = append(stmt, t)
	}
	if anchor < 0 {
		anchor = len(stmt)
	}
	before := stmt[:anchor]

	// A qualifier: name. or ns.name. right before the word.
	var qual []token
	if n := len(before); n >= 2 && before[n-1].is(".") && before[n-1].end == ws && before[n-2].name() && before[n-2].end == before[n-1].start {
		qual = []token{before[n-2]}
		if n >= 4 && before[n-3].is(".") && before[n-3].end == before[n-2].start && before[n-4].name() && before[n-4].end == before[n-3].start {
			qual = []token{before[n-4], before[n-2]}
		}
		before = before[:n-2*len(qual)]
		r.Auto = true
	}

	refs := s.refs(stmt, ws, we)
	ctx := s.context(before, qual)
	if ctx == ctxNone {
		return Result{}, nil
	}
	lower := lowerCase(r.Prefix, firstWord(stmt))
	parenNext := we < len(text) && text[we] == '('

	var (
		cs   []candidate
		need []TableRef
	)
	add := func(it Item, rank int, substr bool, names ...string) {
		m := -1
		for _, n := range names {
			if x := matchName(n, r.Prefix, substr); x >= 0 && (m < 0 || x < m) {
				m = x
			}
		}
		if m >= 0 {
			cs = append(cs, candidate{Item: it, rank: rank, match: m})
		}
	}
	ident := func(name string) string {
		if quote != 0 {
			q := string(quote)
			return q + strings.ReplaceAll(name, q, q+q) + q
		}
		return QuoteIdent(s.flavor, name)
	}
	words := func(list []string, kind Kind, rank int) {
		if quote != 0 {
			return
		}
		detail := "keyword"
		if kind == KindFunction {
			detail = "function"
		}
		for _, w := range list {
			text := withCase(w, lower)
			it := Item{Text: text, Label: text, Detail: detail, Kind: kind}
			if kind == KindFunction && !parenNext {
				it.Text += "("
			}
			add(it, rank, false, w)
		}
	}
	columns := func(t TableRef, rank int, several bool) {
		if s.columns == nil {
			return
		}
		cols, ok := s.columns(t)
		if !ok {
			need = append(need, t)
			r.Partial = true
			return
		}
		for _, c := range cols {
			detail := c.Type
			if several {
				detail = t.Name + " · " + c.Type
			}
			add(Item{Text: ident(c.Name), Label: c.Name, Detail: detail, Kind: KindColumn}, rank, true, c.Name)
		}
	}
	tables := func(ns string, rank int, qualify bool) {
		for _, t := range s.byNS[strings.ToLower(ns)] {
			it := Item{Text: ident(t.Name), Label: t.Name, Detail: t.Kind, Kind: KindTable}
			if qualify {
				it.Text = QuoteIdent(s.flavor, t.Namespace) + "." + ident(t.Name)
				it.Label = t.Namespace + "." + t.Name
			}
			add(it, rank, true, t.Name, it.Label)
		}
	}
	if s.cat == nil || s.cat.Truncated {
		r.Partial = true
	}

	switch ctx {
	case ctxStatement:
		words(s.starts, KindKeyword, 0)
	case ctxTable:
		for _, ns := range s.pathOrder() {
			rank := 0
			if s.isSystem(ns) {
				rank = 1
			}
			tables(ns, rank, false)
		}
		nsDetail := "schema"
		if s.flavor != sqldb.Postgres {
			nsDetail = "database"
		}
		for _, ns := range s.nsAll {
			add(Item{Text: ident(ns), Label: ns, Detail: nsDetail, Kind: KindNamespace}, 2, true, ns)
			if _, inPath := s.path[strings.ToLower(ns)]; !inPath && !s.isSystem(ns) && r.Prefix != "" {
				tables(ns, 3, true)
			}
		}
		words(s.tableWords, KindKeyword, 4)
	case ctxQualified:
		if len(qual) == 2 {
			if t, ok := s.resolve(qual[0], qual[1]); ok {
				columns(t, 0, false)
			}
			break
		}
		q := qual[0]
		found := false
		for _, rf := range refs {
			if rf.ok && (rf.alias != "" && nameIs(q, rf.alias) || rf.alias == "" && nameIs(q, rf.table.Name)) {
				columns(rf.table, 0, false)
				found = true
				break
			}
		}
		if !found {
			if t, ok := s.resolve(token{}, q); ok {
				columns(t, 0, false)
			}
		}
		if ns, ok := s.namespace(q); ok {
			tables(ns, 1, false)
		}
	case ctxName, ctxAfterName:
		colRank, aliasRank, fnRank, kwRank := 0, 1, 2, 3
		if ctx == ctxAfterName {
			kwRank, colRank, aliasRank, fnRank = 0, 1, 2, 3
		}
		var ok []ref
		for _, rf := range refs {
			if rf.ok {
				ok = append(ok, rf)
			}
		}
		seen := map[TableRef]bool{}
		for _, rf := range ok {
			if !seen[rf.table] {
				seen[rf.table] = true
				columns(rf.table, colRank, len(ok) > 1)
			}
			if rf.alias != "" {
				add(Item{Text: ident(rf.alias), Label: rf.alias, Detail: "alias of " + rf.table.Name, Kind: KindAlias}, aliasRank, false, rf.alias)
			} else {
				add(Item{Text: ident(rf.table.Name), Label: rf.table.Name, Detail: "table", Kind: KindAlias}, aliasRank, false, rf.table.Name)
			}
		}
		words(s.functions, KindFunction, fnRank)
		words(s.keywords, KindKeyword, kwRank)
	}
	r.Items = finish(cs)
	return r, need
}

// context classifies the cursor position from the tokens before the word.
func (s *SQL) context(before, qual []token) context {
	if len(qual) > 0 {
		return ctxQualified
	}
	if len(before) == 0 {
		return ctxStatement
	}
	prev := before[len(before)-1]
	switch prev.upper() {
	case "FROM", "JOIN", "UPDATE", "INTO", "TABLE", "TRUNCATE", "ONLY", "LATERAL", "STRAIGHT_JOIN":
		return ctxTable
	case "DESCRIBE", "DESC", "EXPLAIN":
		if len(before) == 1 && s.flavor != sqldb.Postgres {
			return ctxTable
		}
	}
	switch {
	case prev.is(","):
		if clause(before[:len(before)-1]) == "FROM" {
			return ctxTable
		}
		return ctxName
	case prev.is("("), prev.is("."):
		return ctxName
	case prev.kind == tQuoted, prev.kind == tNumber, prev.kind == tString, prev.is(")"):
		return ctxAfterName
	case prev.kind == tWord:
		if s.stop[prev.upper()] {
			return ctxName
		}
		return ctxAfterName
	}
	return ctxName // an operator
}

// clause returns the keyword that opened the clause the end of toks is
// in, at the same parenthesis depth ("" when none is found).
func clause(toks []token) string {
	depth := 0
	for i := len(toks) - 1; i >= 0; i-- {
		t := toks[i]
		switch {
		case t.is(")"):
			depth++
		case t.is("("):
			if depth == 0 {
				return ""
			}
			depth--
		case depth == 0:
			switch u := t.upper(); u {
			case "SELECT", "FROM", "WHERE", "GROUP", "ORDER", "SET", "VALUES", "ON", "HAVING",
				"JOIN", "BY", "INTO", "UPDATE", "RETURNING", "LIMIT", "WITH", "USING":
				return u
			}
		}
	}
	return ""
}

// refs lists the tables the statement names after FROM, JOIN, UPDATE,
// INTO and TABLE, with their aliases; names at the cursor's word are not
// included (they are being typed).
func (s *SQL) refs(stmt []token, ws, we int) []ref {
	var out []ref
	at := func(t token) bool { return t.start <= we && t.end >= ws }
	for i := 0; i < len(stmt); i++ {
		kw := stmt[i].upper()
		switch kw {
		case "FROM", "JOIN", "UPDATE", "INTO", "TABLE", "STRAIGHT_JOIN":
		default:
			continue
		}
		j := i + 1
		for j < len(stmt) {
			for j < len(stmt) && (stmt[j].upper() == "ONLY" || stmt[j].upper() == "LATERAL" || stmt[j].upper() == "IGNORE") {
				j++
			}
			if j >= len(stmt) || !stmt[j].name() || s.stop[stmt[j].upper()] {
				break
			}
			parts := []token{stmt[j]}
			j++
			for len(parts) < 3 && j+1 < len(stmt) && stmt[j].is(".") && stmt[j+1].name() {
				parts = append(parts, stmt[j+1])
				j += 2
			}
			if j < len(stmt) && stmt[j].is("(") && (kw == "FROM" || kw == "JOIN") {
				break // a function call: generate_series(…)
			}
			var rf ref
			skip := slices.ContainsFunc(parts, at)
			ns, name := token{}, parts[len(parts)-1]
			if len(parts) >= 2 {
				ns = parts[len(parts)-2]
			}
			if t, ok := s.resolve(ns, name); ok && !skip {
				rf.table, rf.ok = t, true
			}
			if j < len(stmt) && stmt[j].upper() == "AS" {
				j++
			}
			if j < len(stmt) && stmt[j].name() && !s.stop[stmt[j].upper()] {
				if !at(stmt[j]) {
					rf.alias = stmt[j].text
				}
				j++
			}
			if rf.ok {
				out = append(out, rf)
			}
			if kw != "FROM" || j >= len(stmt) || !stmt[j].is(",") {
				break
			}
			j++
		}
	}
	return out
}

// nameIs reports whether a name token names name: exactly when quoted,
// ignoring case when bare.
func nameIs(t token, name string) bool {
	if t.kind == tQuoted {
		return t.text == name
	}
	return strings.EqualFold(t.text, name)
}

// resolve finds the table named by name (and ns, when it is a name) in
// the catalog: in that namespace, or in the first namespace of the path
// that has it. Exact names win over names that differ only in case.
func (s *SQL) resolve(ns, name token) (TableRef, bool) {
	var spaces []string
	if ns.name() {
		n, ok := s.namespace(ns)
		if !ok {
			return TableRef{}, false
		}
		spaces = []string{n}
	} else {
		spaces = s.pathOrder()
	}
	// Bare Postgres names fold to lower case; MySQL compares table names
	// without case on macOS and Windows, so any case is tried there.
	fold := name.kind == tWord || s.flavor != sqldb.Postgres
	for _, sp := range spaces {
		ts := s.byNS[strings.ToLower(sp)]
		for pass := range 2 {
			for _, t := range ts {
				if pass == 0 && t.Name == name.text || pass == 1 && fold && strings.EqualFold(t.Name, name.text) {
					return TableRef{Namespace: t.Namespace, Name: t.Name}, true
				}
			}
		}
	}
	return TableRef{}, false
}

// namespace finds the namespace a name token names.
func (s *SQL) namespace(t token) (string, bool) {
	if t.kind == tQuoted {
		if ns, ok := s.nsOf[strings.ToLower(t.text)]; ok && ns == t.text {
			return ns, true
		}
		return "", false
	}
	ns, ok := s.nsOf[strings.ToLower(t.text)]
	return ns, ok
}

// pathOrder returns the catalog's path namespaces that have tables.
func (s *SQL) pathOrder() []string {
	if s.cat == nil {
		return nil
	}
	var out []string
	for _, ns := range s.cat.Path {
		if n, ok := s.nsOf[strings.ToLower(ns)]; ok && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// firstWord is the statement's first bare word (sets the case of
// keywords completed without a prefix).
func firstWord(stmt []token) string {
	for _, t := range stmt {
		if t.kind == tWord {
			return t.text
		}
	}
	return ""
}

// byteOffset converts a rune offset into a byte offset of s.
func byteOffset(s string, runes int) int {
	if runes <= 0 {
		return 0
	}
	i := 0
	for n := 0; n < runes && i < len(s); n++ {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	return i
}
