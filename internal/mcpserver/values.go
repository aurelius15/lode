package mcpserver

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aurelius15/lode/internal/decode"
)

// Result limits (SPEC §7.4): an agent reads results into its context, so
// a tool returns a bounded sample and says when there is more. Claude Code
// keeps a text result over 50,000 characters out of the conversation (it
// saves it to a file), so a result stays well under that.
const (
	// maxValueBytes caps one value: a SQL cell, a Redis value or item, a
	// Kafka key, value or header.
	maxValueBytes = 4 << 10
	// maxResultBytes caps the rows, keys, items, messages or list entries
	// of one result (their JSON size).
	maxResultBytes = 32 << 10
	// maxListItems caps listings (tables, topics, groups).
	maxListItems = 1000
)

// budget tracks a result's size against maxResultBytes.
type budget struct {
	used  int
	count int
}

// fits adds v's JSON size and reports whether it still fits. The first
// value always fits, so a result is never empty because of one big row.
func (b *budget) fits(v any) bool {
	n := jsonSize(v)
	if b.count > 0 && b.used+n > maxResultBytes {
		return false
	}
	b.used += n
	b.count++
	return true
}

func jsonSize(v any) int {
	data, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return len(data)
}

// capText cuts s to maxValueBytes on a rune boundary; the bool reports
// whether it was cut.
func capText(s string) (string, bool) { return capTextAt(s, maxValueBytes) }

// capTextAt cuts s to n bytes on a rune boundary.
func capTextAt(s string, n int) (string, bool) {
	if len(s) <= n {
		return s, false
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…", true
}

// bytesText returns b as text when it is text, otherwise as 0x… hex
// (decode.Bytes), capped.
func bytesText(b []byte) (string, bool) {
	s, _ := decode.Bytes(b)
	return capText(s)
}

// encoded returns b as a JSON string: UTF-8 text as is, other bytes
// base64 with the encoding named (as the Kafka export does); capped. nil
// stays nil (a null key or value).
func encoded(b []byte) (s *string, encoding string, truncated bool) {
	if b == nil {
		return nil, "", false
	}
	str := string(b)
	if !utf8.Valid(b) {
		str, encoding = base64.StdEncoding.EncodeToString(b), "base64"
	}
	str, truncated = capText(str)
	return &str, encoding, truncated
}

// cell converts a SQL value (sqldb.ResultSet: nil, int64, uint64, float64,
// bool, string, time.Time or []byte) to JSON: numbers and booleans stay
// numbers and booleans, binary values that are not text become 0x… hex,
// times RFC 3339 (dates without a time), the rest text; capped.
func cell(v any, typ string, n int) (any, bool) {
	switch x := v.(type) {
	case nil, bool, int32:
		return x, false
	case int64:
		return exact(x), false
	case int:
		return exact(int64(x)), false
	case uint64:
		if x > maxExact {
			return strconv.FormatUint(x, 10), false
		}
		return x, false
	case float64:
		return finite(x)
	case float32:
		return finite(float64(x))
	case string:
		return capTextAt(x, n)
	case []byte:
		s, _ := decode.Bytes(x)
		return capTextAt(s, n)
	case time.Time:
		if strings.EqualFold(typ, "DATE") {
			return x.Format(time.DateOnly), false
		}
		return x.Format(time.RFC3339Nano), false
	default:
		return capTextAt(fmt.Sprint(x), n)
	}
}

// maxExact is the largest integer a float64 holds exactly (2^53).
const maxExact = 1 << 53

// exact keeps integers a float64 holds exactly as numbers and turns larger
// ones (snowflake ids) into text, so a client that decodes JSON numbers as
// floats cannot change their digits.
func exact(n int64) any {
	if n > maxExact || n < -maxExact {
		return strconv.FormatInt(n, 10)
	}
	return n
}

// finite keeps finite numbers; NaN and ±Inf, which JSON cannot hold,
// become text.
func finite(f float64) (any, bool) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return fmt.Sprint(f), false
	}
	return f, false
}

// known returns n, or nil when it is negative (the backends' "unknown").
func known(n int64) *int64 {
	if n < 0 {
		return nil
	}
	return &n
}

// matches reports whether name contains filter, ignoring case; an empty
// filter matches everything.
func matches(name, filter string) bool {
	return filter == "" || strings.Contains(strings.ToLower(name), strings.ToLower(filter))
}

// errText returns err's text, or "" for nil.
func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// clamp returns n, def when n is 0 or less, at most hi.
func clamp(n, def, hi int) int {
	if n <= 0 {
		n = def
	}
	return min(n, hi)
}

// millis returns d in milliseconds.
func millis(d time.Duration) float64 {
	return float64(d.Microseconds()) / 1000
}
