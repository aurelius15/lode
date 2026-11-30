package decode

import (
	"strings"
	"testing"
)

func TestBytes(t *testing.T) {
	cases := []struct {
		in   []byte
		want string
		text bool
	}{
		{[]byte("avatar-1"), "avatar-1", true},
		{[]byte("line\nnext\ttab"), "line\nnext\ttab", true},
		{[]byte{0xde, 0xad, 0xbe, 0xef}, "0xdeadbeef", false},
		{[]byte("bell\a"), "0x62656c6c07", false},
		{[]byte{}, "", true},
		{[]byte("héllo"), "héllo", true},
	}
	for _, c := range cases {
		got, text := Bytes(c.in)
		if got != c.want || text != c.text {
			t.Errorf("Bytes(%q) = %q, %v; want %q, %v", c.in, got, text, c.want, c.text)
		}
	}
}

func TestHexDump(t *testing.T) {
	lines := HexDump([]byte("0123456789abcdefXY"))
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "00000000  30 31") || !strings.Contains(lines[1], "|XY|") {
		t.Errorf("dump = %q", lines)
	}
	if got := HexDump(nil); len(got) != 1 || got[0] != "" {
		t.Errorf("empty dump = %q", got)
	}
}

func TestJSON(t *testing.T) {
	if !IsJSON(` {"a": 1}`) || !IsJSON(`[1, 2]`) {
		t.Error("objects and arrays are JSON")
	}
	for _, s := range []string{`"str"`, `42`, `{bad}`, ``, `null`} {
		if IsJSON(s) {
			t.Errorf("IsJSON(%q) = true", s)
		}
	}
	got, ok := PrettyJSON(`{"plan":"pro","langs":["en","de"]}`)
	want := "{\n  \"plan\": \"pro\",\n  \"langs\": [\n    \"en\",\n    \"de\"\n  ]\n}"
	if !ok || got != want {
		t.Errorf("PrettyJSON = %q", got)
	}
	if got, ok := PrettyJSON("{nope"); ok || got != "{nope" {
		t.Errorf("invalid JSON = %q, %v", got, ok)
	}
}

func TestSingleLine(t *testing.T) {
	cases := map[string]string{
		"plain":                         "plain",
		"a\nb":                          "a↵b",
		"a\r\nb":                        "a↵b",
		"tab\there":                     "tab here",
		"esc \x1b[31mred\x1b[0m":        "esc �[31mred�[0m",
		"c1 \u009b2J":                   "c1 �2J",
		"bad \xff utf8":                 "bad � utf8",
		"wide 漢字 ok":                    "wide 漢字 ok",
		"\x07bell":                      "�bell",
		"del\x7f":                       "del�",
		strings.Repeat("x", 3) + "\x00": "xxx�",
	}
	for in, want := range cases {
		if got := SingleLine(in); got != want {
			t.Errorf("SingleLine(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLines(t *testing.T) {
	got := Lines("one\n\ttwo\r\nthree \x1b[2J")
	want := []string{"one", "    two", "three �[2J"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("Lines = %q", got)
	}
}
