package redisws

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"github.com/aurelius15/lode/internal/backend/redis"
	"github.com/aurelius15/lode/internal/tui/theme"
)

func str(s string) redis.Reply { return redis.Reply{Kind: redis.ReplyString, Str: s} }

func TestFormatReply(t *testing.T) {
	cases := []struct {
		r    redis.Reply
		want []string
	}{
		{redis.Reply{Kind: redis.ReplyNil}, []string{"(nil)"}},
		{redis.Reply{Kind: redis.ReplyStatus, Str: "OK"}, []string{"OK"}},
		{redis.Reply{Kind: redis.ReplyError, Str: "ERR bad\x1b[2J"}, []string{"(error) ERR bad�[2J"}},
		{redis.Reply{Kind: redis.ReplyInt, Int: -3}, []string{"(integer) -3"}},
		{redis.Reply{Kind: redis.ReplyDouble, Float: 0.1}, []string{"(double) 0.1"}},
		{redis.Reply{Kind: redis.ReplyDouble, Float: math.Inf(-1)}, []string{"(double) -inf"}},
		{redis.Reply{Kind: redis.ReplyBool, Bool: true}, []string{"(true)"}},
		{redis.Reply{Kind: redis.ReplyBigNum, Str: "123456789012345678901234567890"}, []string{"(big number) 123456789012345678901234567890"}},
		{str("a\"b\\c\nd\x00é🔑\xff"), []string{`"a\"b\\c\nd\x00é🔑\xff"`}},
		{redis.Reply{Kind: redis.ReplyArray}, []string{"(empty array)"}},
		{redis.Reply{Kind: redis.ReplySet}, []string{"(empty set)"}},
		{redis.Reply{Kind: redis.ReplyMap}, []string{"(empty hash)"}},
		{redis.Reply{Kind: redis.ReplySet, Elems: []redis.Reply{str("a"), str("b")}}, []string{`1~ "a"`, `2~ "b"`}},
		{redis.Reply{Kind: redis.ReplyArray, Elems: []redis.Reply{
			str("x"),
			{Kind: redis.ReplyArray, Elems: []redis.Reply{str("y"), {Kind: redis.ReplyInt, Int: 2}}},
		}}, []string{`1) "x"`, `2) 1) "y"`, `   2) (integer) 2`}},
		{redis.Reply{Kind: redis.ReplyMap, Elems: []redis.Reply{
			str("k"), str("v"),
			str("nested"), {Kind: redis.ReplyArray, Elems: []redis.Reply{str("a"), str("b")}},
		}}, []string{`1# "k" => "v"`, `2# "nested" => 1) "a"`, `               2) "b"`}},
	}
	for _, c := range cases {
		if got := formatReply(c.r); !slices.Equal(got, c.want) {
			t.Errorf("formatReply(%+v)\n got %q\nwant %q", c.r, got, c.want)
		}
	}
	// Ten or more elements pad the index like redis-cli.
	var elems []redis.Reply
	for range 10 {
		elems = append(elems, str("e"))
	}
	got := formatReply(redis.Reply{Kind: redis.ReplyArray, Elems: elems})
	if got[0] != ` 1) "e"` || got[9] != `10) "e"` {
		t.Errorf("padding: %q", got)
	}
}

func TestBuildTree(t *testing.T) {
	keys := []string{"user:1:cart", "user:1:session", "user:2:cart", "plain", "user:", "a::b"}
	root := buildTree(keys, ":")
	rows := root.rows(map[string]bool{})
	var got []string
	for _, r := range rows {
		got = append(got, r.label)
	}
	if !slices.Equal(got, []string{"a:", "user:", "plain"}) {
		t.Fatalf("top level: %q", got)
	}
	if rows[1].count != 4 {
		t.Fatalf("user: count = %d", rows[1].count)
	}
	rows = root.rows(map[string]bool{"user:": true, "user:1:": true, "a:": true})
	got = got[:0]
	for _, r := range rows {
		got = append(got, strings.Repeat(">", r.depth)+r.label)
	}
	want := []string{"a:", ">:", "user:", ">1:", ">>cart", ">>session", ">2:", ">user:", "plain"}
	if !slices.Equal(got, want) {
		t.Fatalf("open rows:\n got %q\nwant %q", got, want)
	}
}

func TestTTLText(t *testing.T) {
	cases := map[time.Duration]string{
		redis.NoTTL: "–", 500 * time.Millisecond: "500ms", 45 * time.Second: "45s",
		23 * time.Minute: "23m", 5*time.Hour + 59*time.Minute: "5h", 72 * time.Hour: "3d",
	}
	for d, want := range cases {
		if got := ttlText(d); got != want {
			t.Errorf("ttlText(%v) = %q, want %q", d, got, want)
		}
	}
	if got := commas(1234567); got != "1,234,567" {
		t.Errorf("commas = %q", got)
	}
}

// Review finding: `y` in a stream's value view copied the screen's
// colour codes.
func TestValueTextIsPlain(t *testing.T) {
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(termenv.Ascii) })
	v := redis.Value{Type: redis.TypeStream, Total: 1, Groups: []redis.StreamGroup{{Name: "g", Lag: -1}}}
	items := []redis.Item{{Field: "1-0", Entry: []string{"k", "v"}}}
	s, ok := valueText(theme.New(), v, items)
	if !ok || strings.Contains(s, "\x1b") || !strings.Contains(s, "1-0") || !strings.Contains(s, "k  v") {
		t.Fatalf("copied %q", s)
	}
}
