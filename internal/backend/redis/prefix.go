package redis

import (
	"context"
	"sort"
	"strings"
)

// MatchPrefix returns the SCAN MATCH pattern for keys that start with
// prefix: the glob characters in prefix (* ? [ ] \) are escaped.
func MatchPrefix(prefix string) string {
	var b strings.Builder
	for i := 0; i < len(prefix); i++ {
		switch c := prefix[i]; c {
		case '*', '?', '[', ']', '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('*')
	return b.String()
}

// Key completion bounds: one search runs at most PrefixSteps SCAN steps
// of COUNT PrefixCount (on every master in cluster mode) and stops early
// once it has PrefixMax keys.
const (
	PrefixSteps = 10
	PrefixCount = 500
	PrefixMax   = 100
)

// KeysWithPrefix finds keys that start with prefix for the Console's
// completion, with SCAN MATCH (never KEYS) within the bounds above. The
// keys are sorted; complete is false when the scan stopped before the end
// of the keyspace (so more keys may match).
func KeysWithPrefix(ctx context.Context, b Browser, prefix string) (keys []string, complete bool, err error) {
	match := MatchPrefix(prefix)
	seen := map[string]bool{}
	var cur ScanCursor
	for range PrefixSteps {
		found, next, err := b.Scan(ctx, cur, match, PrefixCount)
		if err != nil {
			return nil, false, err
		}
		for _, k := range found {
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
		cur = next
		if cur.Done() {
			complete = true
			break
		}
		if len(keys) >= PrefixMax {
			break
		}
	}
	sort.Strings(keys)
	return keys, complete, nil
}
