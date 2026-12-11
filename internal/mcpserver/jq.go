package mcpserver

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/itchyny/gojq"

	"github.com/aurelius15/lode/internal/backend/kafka"
)

const (
	// maxGroups caps the distinct values count_by counts; outputs with a
	// value first seen after that are counted together as other.
	maxGroups = 10_000
	// timestampLayout is a message's time in a result: RFC 3339, in
	// milliseconds, UTC.
	timestampLayout = "2006-01-02T15:04:05.000Z07:00"
)

// jqProgram is a jq program kafka_read_messages runs on each message (jq)
// or on what jq returns for it (count_by), with gojq (SPEC §7.4). gojq
// gives a program nothing but its input: the environment ($ENV, env) is
// empty unless a loader is passed, and input, inputs, debug, stderr,
// input_filename and modules do not compile. The read's context bounds it.
type jqProgram struct {
	code *gojq.Code
}

// compileJQ compiles src; empty src is nil, no program.
func compileJQ(src string) (*jqProgram, error) {
	if strings.TrimSpace(src) == "" {
		return nil, nil
	}
	q, err := gojq.Parse(src)
	if err != nil {
		return nil, err
	}
	code, err := gojq.Compile(q)
	if err != nil {
		return nil, err
	}
	return &jqProgram{code: code}, nil
}

// each runs p on v and passes each output to yield until yield returns
// false. It returns the program's error, or ctx's when ctx ended. halt
// ends the outputs without an error, as it ends jq without one.
func (p *jqProgram) each(ctx context.Context, v any, yield func(any) bool) error {
	it := p.code.RunWithContext(ctx, v)
	for {
		out, ok := next(it)
		if !ok {
			return nil
		}
		if err, isErr := out.(error); isErr {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if h := (*gojq.HaltError)(nil); errors.As(err, &h) && h.Value() == nil {
				return nil
			}
			return err
		}
		if !yield(out) {
			return nil
		}
	}
}

// next is it.Next, with a panic in gojq turned into an error output: the
// SDK does not recover a tool handler's panic, so one would end lode mcp.
func next(it gojq.Iter) (out any, ok bool) {
	defer func() {
		if r := recover(); r != nil {
			out, ok = fmt.Errorf("jq failed: %v", r), true
		}
	}()
	return it.Next()
}

// jqInput is the message a jq program reads: the fields
// kafka_read_messages returns, uncut, with the value parsed when it is
// JSON. A key, value or header value that is not UTF-8 is base64, with a
// *_encoding field as in the result.
func jqInput(r kafka.Record) map[string]any {
	m := map[string]any{
		"partition": int(r.Partition),
		"offset":    int(r.Offset),
		"timestamp": r.Timestamp.UTC().Format(timestampLayout),
	}
	m["key"] = jqText(r.Key, m, "key_encoding")
	m["value"] = jqText(r.Value, m, "value_encoding")
	if v, ok := parseJSON(r.Value); ok {
		m["value"] = v
	}
	headers := make([]any, 0, len(r.Headers))
	for _, h := range r.Headers {
		hm := map[string]any{"key": h.Key}
		hm["value"] = jqText(h.Value, hm, "value_encoding")
		headers = append(headers, hm)
	}
	m["headers"] = headers
	return m
}

// jqText returns b as a jq string: nil stays null, UTF-8 text as is, other
// bytes base64, with encodingKey set to base64 in m.
func jqText(b []byte, m map[string]any, encodingKey string) any {
	switch {
	case b == nil:
		return nil
	case utf8.Valid(b):
		return string(b)
	}
	m[encodingKey] = "base64"
	return base64.StdEncoding.EncodeToString(b)
}

// parseJSON decodes b when it is one JSON value, keeping numbers exact
// (json.Number, which gojq reads as int, float or big integer).
func parseJSON(b []byte) (any, bool) {
	if len(b) == 0 || !json.Valid(b) {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, false
	}
	return v, true
}

// jqResult turns a program's output into a result value: integers beyond
// ±2^53 become text and NaN or ±Inf text, as SQL values do (values.go),
// and an output whose JSON is over maxValueBytes comes back as that JSON,
// cut, as a string; the bool reports the cut.
func jqResult(v any) (any, bool) {
	v = exactJSON(v)
	data, err := json.Marshal(v)
	if err != nil {
		// Not reached: gojq outputs are JSON values.
		return capText(err.Error())
	}
	if len(data) > maxValueBytes {
		return capText(string(data))
	}
	return v, false
}

// exactJSON returns v with its numbers made safe for any JSON client (see
// jqResult). It copies what it changes, never a program's own values.
func exactJSON(v any) any {
	switch x := v.(type) {
	case int:
		return exact(int64(x))
	case *big.Int:
		if x.IsInt64() {
			return exact(x.Int64())
		}
		return x.String()
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return exact(n)
		}
		if !strings.ContainsAny(string(x), ".eE") {
			return string(x) // an integer beyond int64
		}
		return x
	case float64:
		f, _ := finite(x)
		return f
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = exactJSON(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = exactJSON(e)
		}
		return out
	}
	return v
}

// countOut is one value count_by found, with how often.
type countOut struct {
	Value any   `json:"value"`
	Count int64 `json:"count"`
}

// counter counts count_by's outputs by their value: two outputs are the
// same value when their JSON is (object keys sorted).
type counter struct {
	groups map[string]*countOut
	other  int64 // outputs whose value came after maxGroups others
}

func newCounter() *counter { return &counter{groups: map[string]*countOut{}} }

// add counts one output.
func (c *counter) add(v any) {
	v, _ = jqResult(v)
	data, _ := json.Marshal(v)
	key := string(data)
	if g := c.groups[key]; g != nil {
		g.Count++
		return
	}
	if len(c.groups) == maxGroups {
		c.other++
		return
	}
	c.groups[key] = &countOut{Value: v, Count: 1}
}

// top returns the limit most frequent values, most frequent first (ties
// by their JSON), within the result limit; the bool reports whether
// values were left out.
func (c *counter) top(limit int) ([]countOut, bool) {
	keys := make([]string, 0, len(c.groups))
	for k := range c.groups {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int {
		return cmp.Or(cmp.Compare(c.groups[b].Count, c.groups[a].Count), strings.Compare(a, b))
	})
	out := []countOut{}
	var b budget
	for _, k := range keys {
		g := *c.groups[k]
		if len(out) == limit || !b.fits(g) {
			return out, true
		}
		out = append(out, g)
	}
	return out, false
}
