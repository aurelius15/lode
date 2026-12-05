package complete

import (
	"slices"
	"strings"
	"testing"

	"github.com/aurelius15/lode/internal/backend/redis"
)

func sampleCommands() []redis.CommandSpec {
	return []redis.CommandSpec{
		{Name: "CONFIG", Subcommands: []redis.CommandSpec{{Name: "GET"}, {Name: "RESETSTAT"}, {Name: "SET"}}},
		{Name: "GET", FirstKey: 1, LastKey: 1, KeyStep: 1},
		{Name: "HGET", FirstKey: 1, LastKey: 1, KeyStep: 1},
		{Name: "HGETALL", FirstKey: 1, LastKey: 1, KeyStep: 1},
		{Name: "MGET", FirstKey: 1, LastKey: -1, KeyStep: 1},
		{Name: "MSET", FirstKey: 1, LastKey: -1, KeyStep: 2},
		{Name: "OBJECT", Subcommands: []redis.CommandSpec{{Name: "ENCODING", FirstKey: 2, LastKey: 2, KeyStep: 1}}},
		{Name: "SET", FirstKey: 1, LastKey: 1, KeyStep: 1},
	}
}

// redisAt completes line with the cursor at "|".
func redisAt(t *testing.T, r *Redis, line string, keys ...string) (Result, bool) {
	t.Helper()
	i := strings.Index(line, "|")
	line = line[:i] + line[i+1:]
	return r.Complete(line, len([]rune(line[:i])), keys)
}

func TestRedisCommands(t *testing.T) {
	r := NewRedis(sampleCommands())
	res, key := redisAt(t, r, "hge|")
	if got := texts(res); !slices.Equal(got, []string{"hget", "hgetall"}) || key || !res.Auto || res.Before != 3 {
		t.Errorf("hge: %v key %v %+v", got, key, res)
	}
	res, _ = redisAt(t, r, "  HGE|")
	if got := texts(res); !slices.Equal(got, []string{"HGET", "HGETALL"}) {
		t.Errorf("HGE: %v", got)
	}
	res, _ = redisAt(t, r, "|")
	if len(res.Items) != len(sampleCommands()) || res.Auto {
		t.Errorf("empty: %v", texts(res))
	}
	res, _ = redisAt(t, r, "config g|")
	if got := texts(res); !slices.Equal(got, []string{"get"}) {
		t.Errorf("config g: %v", got)
	}
	// Without a prefix, subcommands follow the command's case.
	for line, want := range map[string]string{"config |": "get", "CONFIG |": "GET"} {
		if res, _ := redisAt(t, r, line); len(res.Items) != 3 || res.Items[0].Text != want {
			t.Errorf("%q: %v", line, texts(res))
		}
	}
	res, _ = redisAt(t, r, "CONFIG GET |")
	if len(res.Items) != 0 {
		t.Errorf("config get: %v", texts(res))
	}
	if res, _ := redisAt(t, r, "NOPE x|"); len(res.Items) != 0 {
		t.Errorf("unknown command: %v", texts(res))
	}
}

func TestRedisKeys(t *testing.T) {
	r := NewRedis(sampleCommands())
	keys := []string{"user:1", "user:10", "user:2", "user name", `q"uote`}
	res, key := redisAt(t, r, "HGETALL user:1|", keys...)
	if got := texts(res); !key || !slices.Equal(got, []string{"user:1", "user:10"}) || res.Prefix != "user:1" {
		t.Errorf("user:1: %v key %v", got, key)
	}
	res, key = redisAt(t, r, "GET user|", keys...)
	if got := texts(res); !key || !slices.Equal(got, []string{`"user name"`, "user:1", "user:10", "user:2"}) {
		t.Errorf("user: %v", got)
	}
	// A quoted word completes inside its quote.
	res, key = redisAt(t, r, `GET "user |`, keys...)
	if got := texts(res); !key || !slices.Equal(got, []string{`"user name"`}) || res.Prefix != "user " || res.Before != 6 {
		t.Errorf("quoted: %v %+v", got, res)
	}
	// Key positions: SET's value, MSET's values and CONFIG GET's
	// argument are not keys; MGET's are; OBJECT ENCODING's second.
	for line, want := range map[string]bool{
		"SET k |":             false,
		"MGET a b |":          true,
		"MSET a 1 |":          true,
		"MSET a 1 b |":        false,
		"OBJECT ENCODING |":   true,
		"OBJECT ENCODING k |": false,
		`GET "done" |`:        false,
		`GET "done"|`:         false,
	} {
		if _, key := redisAt(t, r, line); key != want {
			t.Errorf("%q: key %v, want %v", line, key, want)
		}
	}
}

func TestQuoteRedisRoundTrips(t *testing.T) {
	for _, k := range []string{"plain", "with space", `q"uote`, `back\slash`, "tab\tnew\nline", "\x00\xff\x7f", "ünïcode", "it's"} {
		q := QuoteRedis(k)
		args, err := redis.SplitArgs("GET " + q)
		if err != nil || len(args) != 2 || args[1] != k {
			t.Errorf("%q → %s → %q, %v", k, q, args, err)
		}
		if needsQuote(k) == (k == "plain" || k == "ünïcode") {
			t.Errorf("needsQuote(%q) = %v", k, needsQuote(k))
		}
	}
}
