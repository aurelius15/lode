package kafka

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// Filter picks records by their content: the Messages tab's `/` filter
// and kafka_read_messages' filter (SPEC §6.6, §7.4). It matches a
// case-insensitive substring, or with a re: prefix a regular expression
// (Go syntax, case-sensitive unless it starts with (?i)), of the key, the
// value or a header, each header read as key=value (the produce form's
// syntax), so "trace-id=9f2c" finds one header and "trace-id" every
// record carrying it. A nil Filter matches every record.
type Filter struct {
	sub string // lower-cased
	re  *regexp.Regexp
}

// ParseFilter turns filter text into a Filter. Empty text, or re: alone,
// is nil: no filter.
func ParseFilter(s string) (*Filter, error) {
	if rest, ok := strings.CutPrefix(s, "re:"); ok {
		if rest == "" {
			return nil, nil
		}
		re, err := regexp.Compile(rest)
		if err != nil {
			return nil, err
		}
		return &Filter{re: re}, nil
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	return &Filter{sub: strings.ToLower(s)}, nil
}

// Match reports whether r passes: its key, its value or one of its
// headers as key=value.
func (f *Filter) Match(r *Record) bool {
	if f == nil {
		return true
	}
	if f.match(r.Key) || f.match(r.Value) {
		return true
	}
	var kv []byte
	for _, h := range r.Headers {
		kv = append(append(append(kv[:0], h.Key...), '='), h.Value...)
		if f.match(kv) {
			return true
		}
	}
	return false
}

func (f *Filter) match(b []byte) bool {
	if f.re != nil {
		return f.re.Match(b)
	}
	return containsFold(b, f.sub)
}

// containsFold reports whether b contains sub (already lower-cased),
// ignoring case; ASCII queries are matched without allocating.
func containsFold(b []byte, sub string) bool {
	if len(sub) == 0 {
		return true
	}
	if len(sub) > len(b) {
		return false
	}
	for i := 0; i < len(sub); i++ {
		if sub[i] >= utf8.RuneSelf {
			return strings.Contains(strings.ToLower(string(b)), sub)
		}
	}
	first := sub[0]
	for i := 0; i+len(sub) <= len(b); i++ {
		if lower(b[i]) != first {
			continue
		}
		j := 1
		for j < len(sub) && lower(b[i+j]) == sub[j] {
			j++
		}
		if j == len(sub) {
			return true
		}
	}
	return false
}

func lower(c byte) byte {
	if 'A' <= c && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}
