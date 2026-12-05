// Package complete computes completion candidates for the SQL Query
// editor and the Redis Console: SQL keywords, functions, tables, columns
// and aliases from the text around the cursor, and Redis commands,
// subcommands and key arguments. It does no I/O: callers load the
// catalog, columns and keys and pass them in.
//
// It is a UI helper, not a parser: it reads the words around the cursor
// and the statement's FROM / JOIN / UPDATE / INTO clauses, which is
// enough to suggest the right names in ordinary statements.
package complete

import (
	"cmp"
	"slices"
	"strings"
	"unicode"
)

// Kind is what a candidate names.
type Kind int

// Candidate kinds.
const (
	KindKeyword Kind = iota
	KindFunction
	KindTable
	KindNamespace
	KindColumn
	KindAlias
	KindCommand
	KindSubcommand
	KindKey
)

// Item is one completion candidate.
type Item struct {
	// Text replaces the word at the cursor when the item is accepted.
	Text string
	// Label is shown in the list.
	Label string
	// Detail is shown dimmed next to the label ("table", "bigint", …).
	Detail string
	Kind   Kind
}

// Result is what Complete returns.
type Result struct {
	// Items are sorted best first.
	Items []Item
	// Before and After are how many runes before and after the cursor an
	// accepted item replaces (the word being typed).
	Before, After int
	// Prefix is the part of the word before the cursor (without an
	// opening quote).
	Prefix string
	// Auto says the list may open by itself: a word is being typed, or a
	// qualifier's dot was.
	Auto bool
	// Partial says more items may exist (columns or keys still loading,
	// a capped catalog).
	Partial bool
}

// Exact reports whether the only item is what was typed already, so an
// automatic list would show nothing new.
func (r Result) Exact() bool {
	return len(r.Items) == 1 && strings.EqualFold(r.Items[0].Text, r.Prefix)
}

// MaxItems caps a result.
const MaxItems = 200

// candidate is an item with its sort keys.
type candidate struct {
	Item
	rank  int // category rank for the context; lower first
	match int // 0 prefix, 1 substring
}

// matchName reports how name matches prefix: 0 for a prefix match
// (case-insensitive), 1 for a substring match when substr is allowed, -1
// for none.
func matchName(name, prefix string, substr bool) int {
	if prefix == "" {
		return 0
	}
	n, p := strings.ToLower(name), strings.ToLower(prefix)
	switch {
	case strings.HasPrefix(n, p):
		return 0
	case substr && len([]rune(p)) >= 2 && strings.Contains(n, p):
		return 1
	}
	return -1
}

// finish sorts candidates (rank, prefix before substring matches, then
// label), drops repeated texts and caps the list.
func finish(cs []candidate) []Item {
	slices.SortStableFunc(cs, func(a, b candidate) int {
		return cmp.Or(
			cmp.Compare(a.rank, b.rank),
			cmp.Compare(a.match, b.match),
			cmp.Compare(strings.ToLower(a.Label), strings.ToLower(b.Label)),
			cmp.Compare(a.Label, b.Label),
		)
	})
	seen := map[string]bool{}
	out := make([]Item, 0, min(len(cs), MaxItems))
	for _, c := range cs {
		if seen[c.Text] {
			continue
		}
		seen[c.Text] = true
		if c.Label == "" {
			c.Label = c.Text
		}
		out = append(out, c.Item)
		if len(out) == MaxItems {
			break
		}
	}
	return out
}

// lowerCase decides the case of keywords and command names: lower when
// the typed prefix has lower-case letters and no upper-case ones; for an
// empty prefix, as like (a word of the statement, "" for upper).
func lowerCase(prefix, like string) bool {
	s := prefix
	if s == "" {
		s = like
	}
	lower := false
	for _, r := range s {
		switch {
		case unicode.IsUpper(r):
			return false
		case unicode.IsLower(r):
			lower = true
		}
	}
	return lower
}

// withCase returns word upper-cased, or lower-cased when lower is set.
func withCase(word string, lower bool) string {
	if lower {
		return strings.ToLower(word)
	}
	return strings.ToUpper(word)
}
