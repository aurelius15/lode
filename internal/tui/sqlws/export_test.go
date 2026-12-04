package sqlws

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aurelius15/lode/internal/backend/sqldb"
)

func sampleResult() *sqldb.ResultSet {
	return &sqldb.ResultSet{
		Fields: []sqldb.Field{
			{Name: "id", Type: "INT8"}, {Name: "note", Type: "TEXT"}, {Name: "doc", Type: "JSONB"},
			{Name: "raw", Type: "BYTEA"}, {Name: "amount", Type: "NUMERIC"}, {Name: "at", Type: "TIMESTAMPTZ"},
			{Name: "ok", Type: "BOOL"}, {Name: "id", Type: "INT4"}, {Name: "f", Type: "FLOAT8"},
		},
		Rows: [][]any{
			{int64(1), "plain", `{"a": [1, 2], "b": "x"}`, []byte("text bytes"), "12.50",
				time.Date(2026, 11, 30, 18, 0, 0, 0, time.UTC), true, int64(7), 1.5},
			{int64(2), nil, nil, nil, nil, nil, nil, nil, nil},
			{int64(3), "", "not json", []byte{0xde, 0xad, 0x00}, "NaN",
				time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), false, int64(8), math.Inf(1)},
			{int64(4), "comma, \"quote\"\nnewline", "[]", []byte{}, "-0.001", nil, nil, nil, 1e-7},
		},
	}
}

func TestWriteCSV(t *testing.T) {
	var b bytes.Buffer
	if err := writeCSV(&b, sampleResult()); err != nil {
		t.Fatal(err)
	}
	want := `id,note,doc,raw,amount,at,ok,id,f
1,plain,"{""a"": [1, 2], ""b"": ""x""}",text bytes,12.50,2026-11-30 18:00:00+00:00,true,7,1.5
2,,,,,,,,
3,"",not json,0xdead00,NaN,2026-01-02 03:04:05+00:00,false,8,+Inf
4,"comma, ""quote""
newline",[],"",-0.001,,,,1e-07
`
	if got := b.String(); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestWriteJSONL(t *testing.T) {
	var b bytes.Buffer
	if err := writeJSONL(&b, sampleResult()); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")
	want := []string{
		`{"id":1,"note":"plain","doc":{"a":[1,2],"b":"x"},"raw":"text bytes","amount":12.50,"at":"2026-11-30 18:00:00+00:00","ok":true,"id_2":7,"f":1.5}`,
		`{"id":2,"note":null,"doc":null,"raw":null,"amount":null,"at":null,"ok":null,"id_2":null,"f":null}`,
		`{"id":3,"note":"","doc":"not json","raw":"0xdead00","amount":"NaN","at":"2026-01-02 03:04:05+00:00","ok":false,"id_2":8,"f":"+Inf"}`,
		`{"id":4,"note":"comma, \"quote\"\nnewline","doc":[],"raw":"","amount":-0.001,"at":null,"ok":null,"id_2":null,"f":1e-07}`,
	}
	if len(lines) != len(want) {
		t.Fatalf("%d lines:\n%s", len(lines), b.String())
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Errorf("line %d:\n got %s\nwant %s", i, lines[i], want[i])
		}
		if !json.Valid([]byte(lines[i])) {
			t.Errorf("line %d is not valid JSON", i)
		}
	}
}

func TestWriteJSON(t *testing.T) {
	var b bytes.Buffer
	if err := writeJSON(&b, sampleResult()); err != nil {
		t.Fatal(err)
	}
	if !json.Valid(b.Bytes()) {
		t.Fatalf("not valid JSON:\n%s", b.String())
	}
	// Same values as JSON lines, as one indented array.
	var jl bytes.Buffer
	if err := writeJSONL(&jl, sampleResult()); err != nil {
		t.Fatal(err)
	}
	want := "[" + strings.Join(strings.Split(strings.TrimSuffix(jl.String(), "\n"), "\n"), ",") + "]"
	var compact bytes.Buffer
	if err := json.Compact(&compact, b.Bytes()); err != nil || compact.String() != want {
		t.Fatalf("values differ from JSON lines:\n got %s\nwant %s", compact.String(), want)
	}
	head := "[\n  {\n    \"id\": 1,\n    \"note\": \"plain\",\n    \"doc\": {\n      \"a\": [\n        1,\n"
	if got := b.String(); !strings.HasPrefix(got, head) || !strings.HasSuffix(got, "\n  }\n]\n") {
		t.Fatalf("layout:\n%s", got)
	}

	b.Reset()
	if err := writeJSON(&b, &sqldb.ResultSet{Fields: []sqldb.Field{{Name: "id", Type: "INT8"}}}); err != nil || b.String() != "[]\n" {
		t.Fatalf("no rows: %v %q", err, b.String())
	}
}

func TestWithExt(t *testing.T) {
	for _, c := range []struct {
		path     string
		from, to exportFormat
		want     string
	}{
		{"~/Downloads/c-1.csv", formatCSV, formatJSONL, "~/Downloads/c-1.jsonl"},
		{"~/Downloads/c-1.jsonl", formatJSONL, formatJSON, "~/Downloads/c-1.json"},
		{"~/Downloads/c-1.json", formatJSON, formatCSV, "~/Downloads/c-1.csv"},
		{"~/out/users.txt", formatCSV, formatJSON, "~/out/users.txt"},
		{"~/out/users.json", formatJSONL, formatCSV, "~/out/users.json"},
	} {
		if got := withExt(c.path, c.from, c.to); got != c.want {
			t.Errorf("withExt(%q, %v, %v) = %q, want %q", c.path, c.from, c.to, got, c.want)
		}
	}
	if got := formatNames(); strings.Join(got, ",") != "CSV,JSON lines,JSON" {
		t.Errorf("formatNames = %q", got)
	}
}

func TestWriteExportFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new", "dir")
	path := filepath.Join(dir, "out.csv")
	if err := writeExport(path, formatCSV, sampleResult()); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode: %v %v", fi, err)
	}
	if di, _ := os.Stat(dir); di.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", di.Mode())
	}
	// Never overwrites.
	if err := writeExport(path, formatJSONL, sampleResult()); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("overwrite: %v", err)
	}
	if data, _ := os.ReadFile(path); !strings.HasPrefix(string(data), "id,note") {
		t.Fatalf("file changed:\n%s", data)
	}
}

func TestHomePaths(t *testing.T) {
	if got := expandHome("~/Downloads/x.csv", "/home/u"); got != "/home/u/Downloads/x.csv" {
		t.Errorf("expand: %s", got)
	}
	if got := expandHome("~other/x", "/home/u"); got != "~other/x" {
		t.Errorf("~user is not expanded: %s", got)
	}
	if got := shortenHome("/home/u/Downloads/x.csv", "/home/u"); got != "~/Downloads/x.csv" {
		t.Errorf("shorten: %s", got)
	}
	if got := shortenHome("/home/user2/x", "/home/u"); got != "/home/user2/x" {
		t.Errorf("shorten other: %s", got)
	}
}

func TestIsReadOnlyError(t *testing.T) {
	for _, s := range []string{
		"ERROR: cannot execute INSERT in a read-only transaction (SQLSTATE 25006)",
		"Error 1792 (25006): Cannot execute statement in a READ ONLY transaction.",
	} {
		if !isReadOnlyError(errors.New(s)) {
			t.Errorf("%q not recognised", s)
		}
	}
	if isReadOnlyError(errors.New("syntax error")) {
		t.Error("syntax error is not read-only")
	}
}
