package redisws

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/aurelius15/lode/internal/backend/redis"
	"github.com/aurelius15/lode/internal/decode"
)

// formatReply renders a reply the way redis-cli does on a terminal:
// strings quoted, `(integer) 3`, `(nil)`, numbered arrays `1) …`, RESP3
// maps `1# "key" => "value"`, sets `1~ "member"`, `(double) 1.5`,
// `(true)`, `(big number) …`, `(error) …`. Every line is safe for the
// terminal.
func formatReply(r redis.Reply) []string {
	switch r.Kind {
	case redis.ReplyNil:
		return []string{"(nil)"}
	case redis.ReplyStatus:
		return []string{safe(r.Str)}
	case redis.ReplyError:
		return []string{"(error) " + safe(r.Str)}
	case redis.ReplyInt:
		return []string{"(integer) " + strconv.FormatInt(r.Int, 10)}
	case redis.ReplyDouble:
		return []string{"(double) " + formatDouble(r.Float)}
	case redis.ReplyBool:
		if r.Bool {
			return []string{"(true)"}
		}
		return []string{"(false)"}
	case redis.ReplyBigNum:
		return []string{"(big number) " + safe(r.Str)}
	case redis.ReplyString:
		return []string{quote(r.Str)}
	case redis.ReplyArray, redis.ReplySet, redis.ReplyMap:
		return formatAggregate(r)
	}
	return []string{safe(r.Str)}
}

func formatAggregate(r redis.Reply) []string {
	n := len(r.Elems)
	mark := ")"
	empty := "(empty array)"
	switch r.Kind {
	case redis.ReplySet:
		mark, empty = "~", "(empty set)"
	case redis.ReplyMap:
		mark, empty = "#", "(empty hash)"
		n /= 2
	}
	if n == 0 {
		return []string{empty}
	}
	width := len(strconv.Itoa(n))
	var out []string
	for i := range n {
		prefix := fmt.Sprintf("%*d%s ", width, i+1, mark)
		var sub []string
		if r.Kind == redis.ReplyMap {
			k := formatReply(r.Elems[2*i])
			v := formatReply(r.Elems[2*i+1])
			head := k[0] + " => "
			sub = append(sub, head+v[0])
			pad := strings.Repeat(" ", utf8.RuneCountInString(head))
			for _, l := range append(k[1:], v[1:]...) {
				sub = append(sub, pad+l)
			}
		} else {
			sub = formatReply(r.Elems[i])
		}
		out = append(out, prefix+sub[0])
		pad := strings.Repeat(" ", len(prefix))
		for _, l := range sub[1:] {
			out = append(out, pad+l)
		}
	}
	return out
}

func formatDouble(f float64) string {
	switch {
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	case math.IsNaN(f):
		return "nan"
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// quote renders a bulk string like redis-cli's sdscatrepr: in double
// quotes with \n \r \t \a \b \\ \" escapes and \xHH for other control
// bytes and invalid UTF-8; printable Unicode is kept (redis-cli escapes
// it byte by byte).
func quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size <= 1:
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case r == '\\':
			b.WriteString(`\\`)
		case r == '"':
			b.WriteString(`\"`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\a':
			b.WriteString(`\a`)
		case r == '\b':
			b.WriteString(`\b`)
		case !unicode.IsPrint(r) && r != ' ':
			for _, c := range []byte(s[i : i+size]) {
				fmt.Fprintf(&b, `\x%02x`, c)
			}
		default:
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	b.WriteByte('"')
	return b.String()
}

// safe makes status and error text printable (they cannot hold line
// breaks, but a hostile server could send control bytes).
func safe(s string) string { return decode.SingleLine(s) }
