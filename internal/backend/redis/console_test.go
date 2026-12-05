package redis

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestSplitArgs(t *testing.T) {
	ok := map[string][]string{
		`GET key`:                {"GET", "key"},
		`  set  a   b  `:         {"set", "a", "b"},
		`SET k "hello world"`:    {"SET", "k", "hello world"},
		`SET k "a\nb\t\"q\"\\"`:  {"SET", "k", "a\nb\t\"q\"\\"},
		`SET k "\x41\x00z"`:      {"SET", "k", "A\x00z"},
		`SET k 'it\'s "raw" \n'`: {"SET", "k", `it's "raw" \n`},
		`SET k ""`:               {"SET", "k", ""},
		`HSET h "a b"c`:          nil, // closing quote not followed by a space
		`GET "open`:              nil,
		`GET 'open`:              nil,
		`SET k a"b c"`:           {"SET", "k", "ab c"},
		``:                       {},
		`SET k {"j":"son"}`:      nil, // as redis-cli: quote then ':'
		`SET k '{"j":"son"}'`:    {"SET", "k", `{"j":"son"}`},
	}
	for in, want := range ok {
		got, err := SplitArgs(in)
		if want == nil {
			if err == nil {
				t.Errorf("SplitArgs(%q) = %q, want an error", in, got)
			}
			continue
		}
		if err != nil || len(got)+len(want) > 0 && !slices.Equal(got, want) {
			t.Errorf("SplitArgs(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestSensitive(t *testing.T) {
	yes := [][]string{
		{"AUTH", "pw"},
		{"auth", "user", "pw"},
		{"HELLO", "3", "AUTH", "u", "pw"},
		{"CONFIG", "SET", "requirepass", "pw"},
		{"config", "set", "maxmemory", "1gb", "masterauth", "pw"},
		{"MIGRATE", "h", "6379", "", "0", "5000", "AUTH", "pw", "KEYS", "a"},
		{"MIGRATE", "h", "6379", "k", "0", "5000", "AUTH2", "u", "pw"},
		{"ACL", "SETUSER", "bob", "on", ">secret"},
	}
	for _, a := range yes {
		if !Sensitive(a) {
			t.Errorf("Sensitive(%q) = false", a)
		}
	}
	no := [][]string{{"GET", "auth"}, {"CONFIG", "SET", "maxmemory", "1gb"}, {"HELLO", "3"}, {"ACL", "WHOAMI"}, {}}
	for _, a := range no {
		if Sensitive(a) {
			t.Errorf("Sensitive(%q) = true", a)
		}
	}
}

func TestCommandName(t *testing.T) {
	cases := map[string][]string{
		"CONFIG SET": {"config", "set", "requirepass", "pw"},
		"GET":        {"get", "k"},
		"CLIENT":     {"client"},
		"AUTH":       {"auth", "pw"},
	}
	for want, args := range cases {
		if got := CommandName(args); got != want {
			t.Errorf("CommandName(%q) = %q", args, got)
		}
	}
}

func TestCheckBlockedAndConfirm(t *testing.T) {
	_, cl, rec := newMini(t, false)
	ctx := context.Background()
	for _, line := range []string{"MONITOR", "shutdown nosave", "DEBUG SLEEP 1", "KEYS *", "MULTI", "EXEC", "AUTH pw", "client reply off"} {
		args, _ := SplitArgs(line)
		p, err := cl.Check(ctx, args)
		if err != nil || p.Kind != PlanBlocked || p.Reason == "" {
			t.Errorf("%s: %+v %v", line, p, err)
		}
		if _, err := cl.Exec(ctx, args); err == nil {
			t.Errorf("Exec(%s) ran", line)
		}
	}
	p, _ := cl.Check(ctx, []string{"KEYS", "*"})
	if !strings.Contains(p.Reason, "Keys tab") {
		t.Errorf("KEYS reason: %s", p.Reason)
	}
	for _, line := range []string{"FLUSHDB", "flushall async", "CONFIG SET maxmemory 1gb", "CLIENT KILL ID 7", "SCRIPT FLUSH", "function flush"} {
		args, _ := SplitArgs(line)
		if p, err := cl.Check(ctx, args); err != nil || p.Kind != PlanConfirm {
			t.Errorf("%s: %+v %v", line, p, err)
		}
	}
	for _, line := range []string{"GET k", "CONFIG GET maxmemory", "CLIENT LIST", "SCRIPT EXISTS x"} {
		args, _ := SplitArgs(line)
		if p, err := cl.Check(ctx, args); err != nil || p.Kind != PlanRun {
			t.Errorf("%s: %+v %v", line, p, err)
		}
	}
	p, _ = cl.Check(ctx, []string{"psubscribe", "a*", "b*"})
	if p.Kind != PlanSubscribe || p.Sub != SubPatterns || !slices.Equal(p.Channels, []string{"a*", "b*"}) {
		t.Errorf("psubscribe: %+v", p)
	}
	p, _ = cl.Check(ctx, []string{"select", "4"})
	if p.Kind != PlanSelect || p.DB != 4 {
		t.Errorf("select: %+v", p)
	}
	for _, n := range rec.names() {
		if n == "keys" || n == "monitor" || n == "multi" || n == "auth" {
			t.Errorf("%s reached the server", n)
		}
	}
	cl.cluster = true
	if p, _ := cl.Check(ctx, []string{"select", "1"}); p.Kind != PlanBlocked {
		t.Errorf("select in cluster mode: %+v", p)
	}
}

func TestCheckReadOnly(t *testing.T) {
	_, cl, rec := newMini(t, true)
	ctx := context.Background()
	refused := []string{"SET k v", "DEL k", "FLUSHDB", "FLUSHALL", "EVAL 'return 1' 0", "EVALSHA abc 0", "CONFIG SET maxmemory 1", "CONFIG GET maxmemory", "SCRIPT FLUSH", "NOSUCHCMD a"}
	for _, line := range refused {
		args, err := SplitArgs(line)
		if err != nil {
			t.Fatal(err)
		}
		p, err := cl.Check(ctx, args)
		if err != nil || p.Kind != PlanReadOnly || !strings.Contains(p.Reason, "read-only") {
			t.Errorf("%s: %+v %v", line, p, err)
		}
		if _, err := cl.Exec(ctx, args); !errors.Is(err, ErrReadOnly) {
			t.Errorf("Exec(%s): %v", line, err)
		}
	}
	for _, line := range []string{"GET k", "HGETALL h", "TTL k", "SCAN 0", "SUBSCRIBE ch", "PING"} {
		args, _ := SplitArgs(line)
		if p, err := cl.Check(ctx, args); err != nil || p.Kind == PlanReadOnly || p.Kind == PlanBlocked {
			t.Errorf("%s: %+v %v", line, p, err)
		}
	}
	p, _ := cl.Check(ctx, []string{"eval", "x", "0"})
	if !strings.Contains(p.Reason, "EVAL_RO") {
		t.Errorf("EVAL reason: %s", p.Reason)
	}
	// COMMAND is read once and cached.
	n := 0
	for _, c := range rec.names() {
		if c == "command" {
			n++
		}
		switch c {
		case "set", "del", "flushdb", "flushall", "eval", "evalsha", "config", "script", "nosuchcmd":
			t.Errorf("%s reached the server", c)
		}
	}
	if n != 1 {
		t.Errorf("COMMAND sent %d times", n)
	}
}

func TestExecReplies(t *testing.T) {
	s, cl, _ := newMini(t, false)
	must(t, s.Set("k", "v"))
	s.HSet("h", "b", "2", "a", "1")
	_, _ = s.SetAdd("set", "x")
	ctx := context.Background()
	run := func(line string) Reply {
		t.Helper()
		args, err := SplitArgs(line)
		if err != nil {
			t.Fatal(err)
		}
		r, err := cl.Exec(ctx, args)
		if err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		return r
	}
	if r := run("GET nope"); r.Kind != ReplyNil {
		t.Errorf("nil: %+v", r)
	}
	if r := run("SET a b"); r.Kind != ReplyStatus || r.Str != "OK" {
		t.Errorf("status: %+v", r)
	}
	if r := run("TYPE h"); r.Kind != ReplyStatus || r.Str != "hash" {
		t.Errorf("type: %+v", r)
	}
	if r := run("GET k"); r.Kind != ReplyString || r.Str != "v" {
		t.Errorf("string: %+v", r)
	}
	if r := run("INCR n"); r.Kind != ReplyInt || r.Int != 1 {
		t.Errorf("int: %+v", r)
	}
	if r := run("LPUSH k x"); r.Kind != ReplyError || !strings.Contains(r.Str, "WRONGTYPE") {
		t.Errorf("error: %+v", r)
	}
	r := run("HGETALL h")
	if r.Kind != ReplyMap || len(r.Elems) != 4 || r.Elems[0].Str != "a" || r.Elems[3].Str != "2" {
		t.Errorf("map: %+v", r)
	}
	if r := run("SMEMBERS set"); r.Kind != ReplySet || len(r.Elems) != 1 {
		t.Errorf("set: %+v", r)
	}
	if r := run("INCRBYFLOAT f 1.5"); r.Kind != ReplyString || r.Str != "1.5" {
		t.Errorf("float string: %+v", r)
	}
	specs, err := cl.Commands(ctx)
	i := slices.IndexFunc(specs, func(s CommandSpec) bool { return s.Name == "HGETALL" })
	if err != nil || i < 0 || specs[i].FirstKey != 1 || specs[i].LastKey != 1 || specs[i].KeyStep != 1 {
		t.Errorf("commands: %d specs, %v", len(specs), err)
	}
	// miniredis answers like Redis 5: subcommands come from the fallback.
	i = slices.IndexFunc(specs, func(s CommandSpec) bool { return s.Name == "CONFIG" })
	if i < 0 || !slices.ContainsFunc(specs[i].Subcommands, func(s CommandSpec) bool { return s.Name == "GET" }) {
		t.Errorf("CONFIG subcommands: %+v", specs[i])
	}
	if !slices.IsSortedFunc(specs, func(a, b CommandSpec) int { return strings.Compare(a.Name, b.Name) }) {
		t.Error("specs are not sorted")
	}
}
