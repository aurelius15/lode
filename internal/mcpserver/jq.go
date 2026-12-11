package mcpserver

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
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
// input_filename and modules do not compile. The read's context ends it
// between gojq's steps; one step that needs more memory or stack than
// there is still ends lode mcp (SPEC §7.4).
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

// parseJSON decodes b when it is one JSON value in UTF-8 (json.Valid lets
// other bytes through inside strings, which a decoder would replace),
// keeping numbers exact: json.Number, which gojq reads as an int, a float
// or a big integer.
func parseJSON(b []byte) (any, bool) {
	if len(b) == 0 || !utf8.Valid(b) || !json.Valid(b) {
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

// maxDepth caps how deeply a program's output may nest, as
// encoding/json's decoder caps its input: lode walks an output
// recursively, and a deeper one would overflow the stack.
const maxDepth = 10_000

var errTooDeep = fmt.Errorf("an output nests deeper than %d levels", maxDepth)

// jqJSON returns the JSON of a program's output, with integers beyond
// ±2^53, NaN, ±Inf and numbers no float64 holds as text, as SQL values
// are (values.go), so a client that decodes JSON numbers as floats cannot
// change an id. An output nested deeper than maxDepth is an error.
func jqJSON(v any) ([]byte, error) {
	e, err := exactJSON(v, 0)
	if err != nil {
		return nil, err
	}
	return json.Marshal(e)
}

// exactJSON returns v with its numbers made safe (see jqJSON). It copies
// what it changes, never a program's own values.
func exactJSON(v any, depth int) (any, error) {
	if depth > maxDepth {
		return nil, errTooDeep
	}
	switch x := v.(type) {
	case int:
		return exact(int64(x)), nil
	case *big.Int:
		if x.IsInt64() {
			return exact(x.Int64()), nil
		}
		return x.String(), nil
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return exact(n), nil
		}
		if !strings.ContainsAny(string(x), ".eE") {
			return string(x), nil // an integer beyond int64
		}
		if !floatHolds(x) {
			return string(x), nil // such as 1e400
		}
		return x, nil
	case float64:
		f, _ := finite(x)
		return f, nil
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			var err error
			if out[i], err = exactJSON(e, depth+1); err != nil {
				return nil, err
			}
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			var err error
			if out[k], err = exactJSON(e, depth+1); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	return v, nil
}

// floatHolds reports whether a float64 holds n: 1e400 is beyond its
// range, and a client decoding it as a float fails or gets ±Inf (1e-400
// just reads as 0).
func floatHolds(n json.Number) bool {
	_, err := n.Float64()
	return err == nil
}

// capJSON returns JSON as a result value: itself, or when it is over
// maxValueBytes, that JSON cut, as a string, so the result stays valid
// JSON; the bool reports the cut.
func capJSON(data []byte) (any, bool) {
	if len(data) > maxValueBytes {
		return capText(string(data))
	}
	return json.RawMessage(data), false
}

// countOut is one value count_by found, with how often.
type countOut struct {
	Value any   `json:"value"`
	Count int64 `json:"count"`
}

// tally is a value counter counts.
type tally struct {
	key   string
	text  string // the value's JSON, cut past maxValueBytes (capText)
	cut   bool
	count int64
}

// out returns t as a result value: its JSON, or when cut that JSON as a
// string (capJSON).
func (t *tally) out() countOut {
	if t.cut {
		return countOut{Value: t.text, Count: t.count}
	}
	return countOut{Value: json.RawMessage(t.text), Count: t.count}
}

// counter counts count_by's outputs by their value: two outputs are the
// same value when their whole JSON is (object keys sorted), also when a
// long one is shown cut.
type counter struct {
	groups map[string]*tally
	other  int64 // outputs whose value came after maxGroups others
	cut    bool  // a value shown was cut
}

func newCounter() *counter { return &counter{groups: map[string]*tally{}} }

// maxGroupKey is the longest JSON counter keys a group by; a longer one
// is keyed by its SHA-256, so 10,000 groups stay small.
const maxGroupKey = 64

// add counts one output, given as its JSON (jqJSON).
func (c *counter) add(data []byte) {
	key := string(data)
	if len(data) > maxGroupKey {
		// A NUL byte never starts JSON, so a hash key cannot be a JSON one.
		sum := sha256.Sum256(data)
		key = "\x00" + string(sum[:])
	}
	if g := c.groups[key]; g != nil {
		g.count++
		return
	}
	if len(c.groups) == maxGroups {
		c.other++
		return
	}
	text, cut := capText(string(data))
	c.cut = c.cut || cut
	c.groups[key] = &tally{key: key, text: text, cut: cut, count: 1}
}

// top returns the limit most frequent values, most frequent first (ties
// by their JSON, then their key, so the order is always the same), within
// the result limit; the bool reports whether values were left out.
func (c *counter) top(limit int) ([]countOut, bool) {
	gs := make([]*tally, 0, len(c.groups))
	for _, g := range c.groups {
		gs = append(gs, g)
	}
	slices.SortFunc(gs, func(a, b *tally) int {
		return cmp.Or(cmp.Compare(b.count, a.count), strings.Compare(a.text, b.text), strings.Compare(a.key, b.key))
	})
	out := []countOut{}
	var b budget
	for _, g := range gs {
		o := g.out()
		if len(out) == limit || !b.fits(o) {
			return out, true
		}
		out = append(out, o)
	}
	return out, false
}
