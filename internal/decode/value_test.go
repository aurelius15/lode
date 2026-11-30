package decode

import (
	"strings"
	"testing"
)

func TestDetectAndPreview(t *testing.T) {
	cases := []struct {
		in      []byte
		kind    Kind
		preview string
	}{
		{nil, Null, "null"},
		{[]byte{}, Text, ""},
		{[]byte(`{ "type": "paid",` + "\n" + ` "amount": 129.90 }`), JSON, `{"type":"paid","amount":129.90}`},
		{[]byte(`[1, 2]`), JSON, `[1,2]`},
		{[]byte("plain text\nsecond line"), Text, "plain text↵second line"},
		{[]byte("42"), Text, "42"},
		{[]byte("\x1b[2Jboom"), Binary, "0x1b5b324a626f6f6d"},
		{[]byte{0xde, 0xad, 0xbe, 0xef}, Binary, "0xdeadbeef"},
	}
	for _, c := range cases {
		if k := Detect(c.in); k != c.kind {
			t.Errorf("Detect(%q) = %v, want %v", c.in, k, c.kind)
		}
		if p, _ := Preview(c.in, 80); p != c.preview {
			t.Errorf("Preview(%q) = %q, want %q", c.in, p, c.preview)
		}
	}
	long := []byte(strings.Repeat("é", 100))
	if p, cut := Preview(long, 10); !cut || p != strings.Repeat("é", 9)+"…" {
		t.Errorf("long preview = %q, %v", p, cut)
	}
	bin := make([]byte, 100)
	if p, cut := Preview(bin, 80); !cut || !strings.HasSuffix(p, "…") || len(p) != 2+48+len("…") {
		t.Errorf("binary preview = %q, %v", p, cut)
	}
}

func TestPrettyAndCopyable(t *testing.T) {
	if got := Pretty([]byte(`{"a":1}`)); strings.Join(got, "\n") != "{\n  \"a\": 1\n}" {
		t.Errorf("json: %q", got)
	}
	if got := Pretty([]byte("a\tb\nc")); len(got) != 2 || got[0] != "a    b" {
		t.Errorf("text: %q", got)
	}
	if got := Pretty([]byte{0, 1, 2}); len(got) != 1 || !strings.HasPrefix(got[0], "00000000  00 01 02") {
		t.Errorf("binary: %q", got)
	}
	if got := Pretty(nil); len(got) != 1 || got[0] != "null" {
		t.Errorf("null: %q", got)
	}
	if s, ok := Copyable([]byte{0xff}); !ok || s != "0xff" {
		t.Errorf("copy binary: %q %v", s, ok)
	}
	if _, ok := Copyable(nil); ok {
		t.Error("null is not copyable")
	}
}
