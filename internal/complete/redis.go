package complete

import (
	"strings"
	"unicode/utf8"

	"github.com/aurelius15/lode/internal/backend/redis"
)

// Redis completes Console lines: the command name, the subcommand of a
// container command (CONFIG GET) and key arguments.
type Redis struct {
	byName map[string]*redis.CommandSpec
	cmds   []redis.CommandSpec
}

// NewRedis returns a completer for the commands COMMAND described (nil
// while they load: nothing is completed).
func NewRedis(cmds []redis.CommandSpec) *Redis {
	r := &Redis{cmds: cmds, byName: map[string]*redis.CommandSpec{}}
	for i := range cmds {
		r.byName[cmds[i].Name] = &cmds[i]
	}
	return r
}

// redisWord is a word of a Console line; start and end are byte offsets.
type redisWord struct {
	start, end int
	text       string // unquoted
	quote      byte   // the opening quote of a quoted word
	open       bool   // the quote is not closed
}

// splitRedis splits a line like redis.SplitArgs, keeping where each word
// is; a quote left open runs to the end.
func splitRedis(line string) []redisWord {
	var out []redisWord
	i, n := 0, len(line)
	for {
		for i < n && isBlank(line[i]) {
			i++
		}
		if i >= n {
			return out
		}
		w := redisWord{start: i}
		var cur []byte
		var q byte
		for i < n {
			c := line[i]
			if q == 0 {
				if isBlank(c) {
					break
				}
				if c == '"' || c == '\'' {
					q = c
					if w.quote == 0 && i == w.start {
						w.quote = c
					}
				} else {
					cur = append(cur, c)
				}
				i++
				continue
			}
			switch {
			case c == '\\' && i+1 < n && (q == '"' || line[i+1] == '\''):
				i++
				cur = append(cur, unescape(line[i]))
			case c == q:
				q = 0
			default:
				cur = append(cur, c)
			}
			i++
		}
		w.end, w.text, w.open = i, string(cur), q != 0
		out = append(out, w)
	}
}

func isBlank(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

func unescape(c byte) byte {
	switch c {
	case 'n':
		return '\n'
	case 'r':
		return '\r'
	case 't':
		return '\t'
	}
	return c
}

// Complete returns the candidates for the word at cursor (a rune offset
// into line). keys are the keys found for the word's prefix so far; key
// reports that the word is a key argument, so the caller should look keys
// up for Result.Prefix.
func (r *Redis) Complete(line string, cursor int, keys []string) (res Result, key bool) {
	cur := byteOffset(line, cursor)
	words := splitRedis(line)
	idx, w := len(words), redisWord{start: cur, end: cur}
	for i, x := range words {
		if x.start <= cur && cur <= x.end {
			idx, w = i, x
			break
		}
		if x.start > cur {
			idx = i
			break
		}
	}
	if w.end > w.start {
		switch {
		case w.quote != 0 && !w.open:
			return Result{}, false // a finished quoted word
		case w.quote == 0 && strings.ContainsAny(line[w.start:w.end], `"'`):
			return Result{}, false
		}
	}
	res.Before = utf8.RuneCountInString(line[w.start:cur])
	res.After = utf8.RuneCountInString(line[cur:w.end])
	res.Prefix = line[w.start:cur]
	if w.quote != 0 {
		res.Prefix = splitPrefix(line[w.start:cur])
	}
	res.Auto = cur > w.start

	var args []string
	for _, x := range words[:idx] {
		args = append(args, x.text)
	}
	like := "" // with no prefix, subcommands follow the command's case
	if idx > 0 {
		like = words[0].text
	}
	lower := lowerCase(res.Prefix, like)
	var cs []candidate
	switch idx {
	case 0:
		if w.quote != 0 {
			return Result{}, false
		}
		for _, c := range r.cmds {
			if m := matchName(c.Name, res.Prefix, false); m >= 0 {
				cs = append(cs, candidate{Item: Item{Text: withCase(c.Name, lower), Kind: KindCommand}, match: m})
			}
		}
	default:
		spec := r.byName[strings.ToUpper(args[0])]
		if spec == nil {
			return Result{}, false
		}
		if idx == 1 && len(spec.Subcommands) > 0 {
			if w.quote != 0 {
				return Result{}, false
			}
			for _, c := range spec.Subcommands {
				if m := matchName(c.Name, res.Prefix, false); m >= 0 {
					cs = append(cs, candidate{Item: Item{Text: withCase(c.Name, lower), Kind: KindSubcommand}, match: m})
				}
			}
			break
		}
		if len(args) > 1 {
			for i := range spec.Subcommands {
				if sub := &spec.Subcommands[i]; strings.EqualFold(sub.Name, args[1]) && sub.FirstKey > 0 {
					spec = sub
				}
			}
		}
		if !isKeyArg(spec, idx) {
			return Result{}, false
		}
		key = true
		for _, k := range keys {
			if strings.HasPrefix(k, res.Prefix) {
				text := k
				if w.quote != 0 || needsQuote(k) {
					text = QuoteRedis(k)
				}
				cs = append(cs, candidate{Item: Item{Text: text, Label: k, Kind: KindKey}})
			}
		}
	}
	res.Items = finish(cs)
	return res, key
}

// splitPrefix unquotes the start of a quoted word (its quote left open).
func splitPrefix(s string) string {
	ws := splitRedis(s)
	if len(ws) == 0 {
		return ""
	}
	return ws[0].text
}

// isKeyArg reports whether argument i (the command is 0) is a key by the
// command's key positions; with a variable number of keys (LastKey < 0)
// every step from FirstKey on counts.
func isKeyArg(c *redis.CommandSpec, i int) bool {
	if c.FirstKey <= 0 || i < c.FirstKey {
		return false
	}
	if c.LastKey >= 0 && i > c.LastKey {
		return false
	}
	return c.KeyStep <= 1 || (i-c.FirstKey)%c.KeyStep == 0
}

// needsQuote reports whether a key must be quoted to be typed as one
// argument: it is empty or holds blanks, quotes, backslashes, control
// characters or bytes that are not UTF-8.
func needsQuote(s string) bool {
	if s == "" || !utf8.ValidString(s) {
		return true
	}
	for _, r := range s {
		if r <= ' ' || r == '"' || r == '\'' || r == '\\' || r == 0x7f {
			return true
		}
	}
	return false
}

// QuoteRedis writes s as one double-quoted Console argument, escaped the
// way redis.SplitArgs reads it back.
func QuoteRedis(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == utf8.RuneError && size == 1, r < ' ', r == 0x7f:
			b.WriteString(`\x`)
			b.WriteByte("0123456789abcdef"[s[i]>>4])
			b.WriteByte("0123456789abcdef"[s[i]&15])
		default:
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	b.WriteByte('"')
	return b.String()
}
