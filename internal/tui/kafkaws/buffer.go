package kafkaws

import (
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"

	"github.com/aurelius15/lode/internal/backend/kafka"
	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/tui/components/splitlist"
)

// previewRunes caps the key and value previews kept per message for the
// list; the side panel renders the full values.
const previewRunes = 200

// entry is one buffered message with its list row, built once.
type entry struct {
	rec   kafka.Record
	key   string // list row key: "<partition>/<offset>"
	cells []splitlist.Cell
	match bool // passes the current filter
}

// newEntry builds the list row of r: one-line, terminal-safe previews
// with their widths, so rebuilding the list does no per-cell work.
func newEntry(r kafka.Record, now time.Time) *entry {
	key, _ := decode.Preview(r.Key, previewRunes)
	if r.Key == nil {
		key = ""
	}
	val, _ := decode.Preview(r.Value, previewRunes)
	part := strconv.Itoa(int(r.Partition))
	off := strconv.FormatInt(r.Offset, 10)
	ts := formatTime(r.Timestamp, now)
	return &entry{
		rec: r,
		key: part + "/" + off,
		cells: []splitlist.Cell{
			trusted(part, int64(r.Partition), false),
			trusted(off, r.Offset, false),
			trusted(ts, r.Timestamp.UnixMilli(), false),
			trusted(key, key, r.Key == nil),
			trusted(val, val, r.Value == nil),
		},
	}
}

// trusted is a cell whose text is already safe, with its width.
func trusted(text string, sortKey any, dim bool) splitlist.Cell {
	return splitlist.Cell{Text: text, Sort: sortKey, Dim: dim, Width: max(lipgloss.Width(text), 1)}
}

// ring is the Messages tab's buffer: the newest cap messages in arrival
// order; pushing into a full ring drops the oldest.
type ring struct {
	items   []*entry
	start   int // index of the oldest item
	n       int
	dropped int64 // dropped since the last clear
}

func newRing(capacity int) *ring {
	return &ring{items: make([]*entry, max(capacity, 1))}
}

func (r *ring) cap() int { return len(r.items) }
func (r *ring) len() int { return r.n }

// push appends e and reports whether the oldest message was dropped.
func (r *ring) push(e *entry) bool {
	if r.n < len(r.items) {
		r.items[(r.start+r.n)%len(r.items)] = e
		r.n++
		return false
	}
	r.items[r.start] = e
	r.start = (r.start + 1) % len(r.items)
	r.dropped++
	return true
}

// at returns the i-th oldest message.
func (r *ring) at(i int) *entry { return r.items[(r.start+i)%len(r.items)] }

// clear empties the ring.
func (r *ring) clear() {
	clear(r.items)
	r.start, r.n, r.dropped = 0, 0, 0
}

// matcher is the `/` filter (SPEC §6.6): a case-insensitive substring of
// the key or the value, or with a re: prefix a regular expression (Go
// syntax, case-sensitive unless it starts with (?i)). nil matches
// everything.
type matcher struct {
	sub string // lower-cased
	re  *regexp.Regexp
}

// parseFilter turns the filter text into a matcher.
func parseFilter(s string) (*matcher, error) {
	if rest, ok := strings.CutPrefix(s, "re:"); ok {
		if rest == "" {
			return nil, nil
		}
		re, err := regexp.Compile(rest)
		if err != nil {
			return nil, err
		}
		return &matcher{re: re}, nil
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	return &matcher{sub: strings.ToLower(s)}, nil
}

// matches reports whether the record's key or value passes.
func (m *matcher) matches(r *kafka.Record) bool {
	if m == nil {
		return true
	}
	if m.re != nil {
		return m.re.Match(r.Key) || m.re.Match(r.Value)
	}
	return containsFold(r.Key, m.sub) || containsFold(r.Value, m.sub)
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
