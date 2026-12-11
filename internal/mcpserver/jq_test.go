package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aurelius15/lode/internal/backend/kafka"
)

// runJQ runs src on v and returns its outputs as JSON.
func runJQ(t *testing.T, src string, v any) ([]string, error) {
	t.Helper()
	p, err := compileJQ(src)
	if err != nil {
		t.Fatalf("compile %q: %v", src, err)
	}
	var outs []string
	err = p.each(context.Background(), v, func(out any) bool {
		r, _ := jqResult(out)
		data, _ := json.Marshal(r)
		outs = append(outs, string(data))
		return true
	})
	return outs, err
}

// TestJQSeesOnlyItsInput: a program cannot read the environment (lode's
// env: passwords live there), other input, files or modules, nor write
// to stderr.
func TestJQSeesOnlyItsInput(t *testing.T) {
	t.Setenv("LODE_JQ_TEST_SECRET", "s3cret")
	for _, src := range []string{"env", "$ENV"} {
		outs, err := runJQ(t, src, nil)
		if err != nil || len(outs) != 1 || outs[0] != "{}" {
			t.Errorf("%s = %v, %v; want {}", src, outs, err)
		}
	}
	for _, src := range []string{"input", "inputs", "debug", `debug("x")`, "stderr", "input_filename",
		`import "a" as a; .`, `include "a"; .`, "$__prog_args"} {
		if _, err := compileJQ(src); err == nil {
			t.Errorf("%s compiled; want an error", src)
		}
	}
	if p, err := compileJQ("  "); p != nil || err != nil {
		t.Errorf("blank program = %v, %v; want none", p, err)
	}
	if _, err := compileJQ(".value |"); err == nil {
		t.Error("a syntax error compiled")
	}
}

func TestJQInput(t *testing.T) {
	ts := time.Date(2026, 11, 30, 18, 24, 51, 123e6, time.FixedZone("CET", 3600))
	in := jqInput(kafka.Record{
		Partition: 3, Offset: 4123987, Timestamp: ts,
		Key:   []byte("order-88213"),
		Value: []byte(`{"type":"paid","amount":129.90,"id":1234567890123456789012}`),
		Headers: []kafka.Header{
			{Key: "trace-id", Value: []byte("9f2c")},
			{Key: "bin", Value: []byte{0xff, 0x00}},
			{Key: "empty"},
		},
	})
	for src, want := range map[string]string{
		".partition":                            "3",
		".offset":                               "4123987",
		".timestamp":                            `"2026-11-30T17:24:51.123Z"`,
		".key":                                  `"order-88213"`,
		".value.type":                           `"paid"`,
		".value.amount":                         "129.90",
		".value.id":                             `"1234567890123456789012"`,
		".value.id + 1":                         `"1234567890123456789013"`,
		`(.headers | from_entries)["trace-id"]`: `"9f2c"`,
		`.headers[1]`:                           `{"key":"bin","value":"/wA=","value_encoding":"base64"}`,
		`.headers[2].value`:                     "null",
		"has(\"key_encoding\")":                 "false",
	} {
		outs, err := runJQ(t, src, in)
		if err != nil || len(outs) != 1 || outs[0] != want {
			t.Errorf("%s = %v, %v; want %s", src, outs, err, want)
		}
	}

	for _, tc := range []struct {
		value []byte
		want  string
	}{
		{nil, `{"value":null}`},
		{[]byte("plain text"), `{"value":"plain text"}`},
		{[]byte(`"a JSON string"`), `{"value":"a JSON string"}`},
		{[]byte("42"), `{"value":42}`},
		{[]byte(`{"a":1} {"b":2}`), `{"value":"{\"a\":1} {\"b\":2}"}`},
		{[]byte{0xff, 0xfe}, `{"value":"//4=","value_encoding":"base64"}`},
	} {
		in := jqInput(kafka.Record{Value: tc.value})
		outs, err := runJQ(t, "{value} + (if .value_encoding then {value_encoding} else {} end)", in)
		if err != nil || len(outs) != 1 || outs[0] != tc.want {
			t.Errorf("value %q = %v, %v; want %s", tc.value, outs, err, tc.want)
		}
	}
	if in := jqInput(kafka.Record{Key: []byte{0xff}}); in["key"] != "/w==" || in["key_encoding"] != "base64" {
		t.Errorf("binary key = %v, %v", in["key"], in["key_encoding"])
	}
	if in := jqInput(kafka.Record{}); in["key"] != nil {
		t.Errorf("null key = %v; want nil", in["key"])
	}
}

func TestJQOutputs(t *testing.T) {
	in := jqInput(kafka.Record{Value: []byte(`{"items":[{"sku":"a"},{"sku":"b"}],"status":"FAILED"}`)})
	outs, err := runJQ(t, `.value.items[] | {sku: .sku}`, in)
	if err != nil || strings.Join(outs, " ") != `{"sku":"a"} {"sku":"b"}` {
		t.Errorf("several outputs = %v, %v", outs, err)
	}
	outs, err = runJQ(t, `select(.value.status == "PAID")`, in)
	if err != nil || len(outs) != 0 {
		t.Errorf("select dropping the message = %v, %v", outs, err)
	}
	outs, err = runJQ(t, `1, halt, 2`, in)
	if err != nil || strings.Join(outs, " ") != "1" {
		t.Errorf("halt = %v, %v; want 1 and no error", outs, err)
	}
	_, err = runJQ(t, `.value.status.code`, in)
	if err == nil || !strings.Contains(err.Error(), "string") {
		t.Errorf("indexing a string: %v; want a jq error", err)
	}
	_, err = runJQ(t, `"boom" | halt_error`, in)
	if err == nil {
		t.Error("halt_error: no error")
	}
	for src, want := range map[string]string{
		"nan":                         `"NaN"`,
		"infinite":                    `"+Inf"`,
		"9007199254740993":            `"9007199254740993"`,
		"[9007199254740992, 1.5]":     `[9007199254740992,1.5]`,
		`{"a": 12345678901234567890}`: `{"a":"12345678901234567890"}`,
		"1e3":                         "1000",
	} {
		outs, err := runJQ(t, src, nil)
		if err != nil || len(outs) != 1 || outs[0] != want {
			t.Errorf("%s = %v, %v; want %s", src, outs, err, want)
		}
	}
}

// TestJQOutputCut: an output over maxValueBytes comes back as its JSON
// text, cut, so the result stays valid JSON.
func TestJQOutputCut(t *testing.T) {
	v, cut := jqResult(map[string]any{"s": strings.Repeat("x", 2*maxValueBytes)})
	s, ok := v.(string)
	if !cut || !ok || !strings.HasPrefix(s, `{"s":"xxx`) || len(s) > maxValueBytes+len("…") {
		t.Errorf("cut output = %.40q (%d bytes), %v", v, len(s), cut)
	}
	if v, cut := jqResult(map[string]any{"s": "short"}); cut || v.(map[string]any)["s"] != "short" {
		t.Errorf("short output = %v, %v", v, cut)
	}
}

// TestJQStopsWithTheRead: a program that would run for ever ends with
// the read's context.
func TestJQStopsWithTheRead(t *testing.T) {
	for _, src := range []string{"range(1e15) | empty", "[range(1e15)] | length", "def f: f; f"} {
		p, err := compileJQ(src)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		start := time.Now()
		err = p.each(ctx, nil, func(any) bool { return true })
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
			t.Errorf("%s: %v after %s; want the deadline", src, err, time.Since(start))
		}
	}
	// yield stops the outputs.
	p, _ := compileJQ("range(1e15)")
	n := 0
	if err := p.each(context.Background(), nil, func(any) bool { n++; return n < 3 }); err != nil || n != 3 {
		t.Errorf("stopped by yield: %d outputs, %v", n, err)
	}
}

type panicIter struct{}

func (panicIter) Next() (any, bool) { panic("boom") }

// TestJQPanicIsAnError: a panic in gojq is an error, not the end of the
// server.
func TestJQPanicIsAnError(t *testing.T) {
	out, ok := next(panicIter{})
	if err, isErr := out.(error); !ok || !isErr || !strings.Contains(err.Error(), "boom") {
		t.Errorf("next = %v, %v; want an error output", out, ok)
	}
}

func TestCounter(t *testing.T) {
	c := newCounter()
	for _, v := range []any{"paid", "created", "paid", nil, map[string]any{"b": 1, "a": 2}, map[string]any{"a": 2, "b": 1}, "paid"} {
		c.add(v)
	}
	got, more := c.top(10)
	data, _ := json.Marshal(got)
	want := `[{"value":"paid","count":3},{"value":{"a":2,"b":1},"count":2},{"value":"created","count":1},{"value":null,"count":1}]`
	if string(data) != want || more {
		t.Errorf("counts = %s, %v\nwant %s", data, more, want)
	}
	if got, more := c.top(2); len(got) != 2 || !more {
		t.Errorf("top 2 = %v, %v; want 2 and more", got, more)
	}

	c = newCounter()
	for i := range maxGroups + 5 {
		c.add(i)
	}
	c.add(0)
	if len(c.groups) != maxGroups || c.other != 5 || c.groups["0"].Count != 2 {
		t.Errorf("past maxGroups: %d groups, other %d", len(c.groups), c.other)
	}
	if got, more := c.top(500); len(got) == 0 || len(got) > 500 || !more || jsonSize(got) > maxResultBytes {
		t.Errorf("top 500 of %d: %d values (%d bytes), more %v", maxGroups, len(got), jsonSize(got), more)
	}
}
