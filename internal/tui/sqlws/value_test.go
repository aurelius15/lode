package sqlws

import (
	"strings"
	"testing"
	"time"
)

func TestText(t *testing.T) {
	ts := time.Date(2026, 1, 2, 3, 4, 5, 600_000_000, time.UTC)
	cet := time.FixedZone("CET", 3600)
	cases := []struct {
		v    any
		typ  string
		want string
	}{
		{nil, "TEXT", ""},
		{"plain", "TEXT", "plain"},
		{int64(-42), "INT8", "-42"},
		{uint64(18446744073709551615), "UNSIGNED BIGINT", "18446744073709551615"},
		{3.5, "FLOAT8", "3.5"},
		{1234567.125, "FLOAT8", "1234567.125"},
		{1e20, "FLOAT8", "1e+20"},
		{0.00001, "FLOAT8", "1e-05"},
		{float32(1.5), "FLOAT4", "1.5"},
		{float64(float32(1.1)), "FLOAT4", "1.1"},
		{float32(1.1), "FLOAT", "1.1"},
		{1.1, "FLOAT8", "1.1"},
		{true, "BOOL", "true"},
		{[]byte("avatar-1"), "BYTEA", "avatar-1"},
		{[]byte{0xff, 0xfe}, "BYTEA", "0xfffe"},
		{ts, "TIMESTAMPTZ", "2026-01-02 03:04:05.6+00:00"},
		{ts.In(cet), "TIMESTAMPTZ", "2026-01-02 04:04:05.6+01:00"},
		{ts, "TIMESTAMP", "2026-01-02 03:04:05.6"},
		{time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), "DATE", "2026-01-02"},
		{struct{ A int }{1}, "", "{1}"},
	}
	for _, c := range cases {
		if got := Text(c.v, c.typ); got != c.want {
			t.Errorf("Text(%#v, %s) = %q, want %q", c.v, c.typ, got, c.want)
		}
	}
}

func TestCell(t *testing.T) {
	if c := Cell(nil, "TEXT"); !c.Null {
		t.Error("nil should be NULL")
	}
	if c := Cell(int64(1), "INT8"); !c.Right || c.Text != "1" {
		t.Errorf("int cell = %+v", c)
	}
	if c := Cell("12.50", "NUMERIC"); !c.Right {
		t.Error("numeric strings align right")
	}
	if c := Cell("abc", "TEXT"); c.Right {
		t.Error("text aligns left")
	}
}

func TestRecordLines(t *testing.T) {
	lines, null := RecordLines(nil, "TEXT")
	if !null || lines[0] != "NULL" {
		t.Errorf("NULL = %q %v", lines, null)
	}
	lines, _ = RecordLines(`{"plan":"pro","n":1}`, "JSONB")
	if strings.Join(lines, "\n") != "{\n  \"plan\": \"pro\",\n  \"n\": 1\n}" {
		t.Errorf("json = %q", lines)
	}
	// JSON in a text column (MariaDB JSON is LONGTEXT) is detected.
	lines, _ = RecordLines(`[1,2]`, "LONGTEXT")
	if len(lines) != 4 {
		t.Errorf("json array = %q", lines)
	}
	lines, _ = RecordLines([]byte{0, 1, 2, 0xff}, "BLOB")
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "00000000  00 01 02 ff") {
		t.Errorf("hex dump = %q", lines)
	}
	lines, _ = RecordLines("a\tb\nc \x1b[31m", "TEXT")
	if strings.Join(lines, "|") != "a    b|c �[31m" {
		t.Errorf("text = %q", lines)
	}
	lines, _ = RecordLines("{not json", "TEXT")
	if lines[0] != "{not json" {
		t.Errorf("invalid json = %q", lines)
	}
}
