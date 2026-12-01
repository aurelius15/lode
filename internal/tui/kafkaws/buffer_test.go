package kafkaws

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aurelius15/lode/internal/backend/kafka"
)

func rec(p int32, off int64, key, val string) kafka.Record {
	r := kafka.Record{Topic: "t", Partition: p, Offset: off, Value: []byte(val)}
	if key != "" {
		r.Key = []byte(key)
	}
	return r
}

func TestRing(t *testing.T) {
	r := newRing(3)
	for i := range 5 {
		dropped := r.push(newEntry(rec(0, int64(i), "", "v"), time.Time{}))
		if dropped != (i >= 3) {
			t.Fatalf("push %d: dropped = %v", i, dropped)
		}
	}
	if r.len() != 3 || r.cap() != 3 || r.dropped != 2 {
		t.Fatalf("len %d cap %d dropped %d", r.len(), r.cap(), r.dropped)
	}
	var offs []int64
	for i := range r.len() {
		offs = append(offs, r.at(i).rec.Offset)
	}
	if fmt.Sprint(offs) != "[2 3 4]" {
		t.Fatalf("oldest first: %v", offs)
	}
	r.clear()
	if r.len() != 0 || r.dropped != 0 {
		t.Fatal("clear")
	}
	r.push(newEntry(rec(0, 9, "", "v"), time.Time{}))
	if r.at(0).rec.Offset != 9 {
		t.Fatal("push after clear")
	}
}

func TestFilter(t *testing.T) {
	msgs := []kafka.Record{
		rec(0, 0, "order-1", `{"type":"Paid"}`),
		rec(0, 1, "order-2", `{"type":"created"}`),
		rec(0, 2, "", "plain PAID text"),
		{Value: []byte{0xff, 'p', 'a', 'i', 'd'}},
		{Key: []byte("é-key"), Value: nil},
	}
	cases := []struct {
		filter string
		want   []int
	}{
		{"", []int{0, 1, 2, 3, 4}},
		{"   ", []int{0, 1, 2, 3, 4}},
		{"paid", []int{0, 2, 3}},
		{"ORDER-2", []int{1}},
		{"É-KEY", []int{4}},
		{"re:", []int{0, 1, 2, 3, 4}},
		{`re:"type":"[a-z]+"`, []int{1}},
		{`re:(?i)paid`, []int{0, 2, 3}},
		{`re:^order-\d$`, []int{0, 1}},
		{"nothing", nil},
	}
	for _, c := range cases {
		m, err := parseFilter(c.filter)
		if err != nil {
			t.Fatalf("%q: %v", c.filter, err)
		}
		var got []int
		for i := range msgs {
			if m.matches(&msgs[i]) {
				got = append(got, i)
			}
		}
		if fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("filter %q matched %v, want %v", c.filter, got, c.want)
		}
	}
	if _, err := parseFilter("re:("); err == nil {
		t.Fatal("bad regex accepted")
	}
}

func TestContainsFold(t *testing.T) {
	for _, c := range []struct {
		hay, sub string
		want     bool
	}{
		{"Hello World", "world", true},
		{"Hello", "hello world", false},
		{"aaab", "aab", true},
		{"", "", true},
		{"abc", "", true},
		{"ÄBC", "äbc", true},
	} {
		if got := containsFold([]byte(c.hay), c.sub); got != c.want {
			t.Errorf("containsFold(%q, %q) = %v", c.hay, c.sub, got)
		}
	}
}

func TestWriteJSONL(t *testing.T) {
	ts := time.Date(2026, 11, 30, 18, 24, 51, 123e6, time.UTC)
	recs := []kafka.Record{
		{Topic: "orders", Partition: 3, Offset: 4123987, Timestamp: ts, Key: []byte("order-1"), Value: []byte(`{"a":1}`),
			Headers: []kafka.Header{{Key: "trace-id", Value: []byte("9f2c")}, {Key: "bin", Value: []byte{0xff, 0}}, {Key: "\xff\xfe", Value: nil}}},
		{Topic: "orders", Partition: 0, Offset: 7, Timestamp: ts, Key: nil, Value: []byte{0xff, 0xfe}},
		{Topic: "orders", Partition: 1, Offset: 8, Timestamp: ts, Key: []byte("tomb"), Value: nil},
	}
	var buf bytes.Buffer
	if err := writeJSONL(&buf, recs); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	want := []string{
		`{"topic":"orders","partition":3,"offset":4123987,"timestamp":"2026-11-30T18:24:51.123Z","key":"order-1","value":"{\"a\":1}","headers":[{"key":"trace-id","value":"9f2c"},{"key":"bin","value":"/wA=","value_encoding":"base64"},{"key":"//4=","key_encoding":"base64","value":null}]}`,
		`{"topic":"orders","partition":0,"offset":7,"timestamp":"2026-11-30T18:24:51.123Z","key":null,"value":"//4=","value_encoding":"base64","headers":[]}`,
		`{"topic":"orders","partition":1,"offset":8,"timestamp":"2026-11-30T18:24:51.123Z","key":"tomb","value":null,"headers":[]}`,
	}
	if len(lines) != len(want) {
		t.Fatalf("got %d lines:\n%s", len(lines), buf.String())
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Errorf("line %d:\n got %s\nwant %s", i, lines[i], want[i])
		}
		if !json.Valid([]byte(lines[i])) {
			t.Errorf("line %d is not JSON", i)
		}
	}
}

func TestParseHeaders(t *testing.T) {
	hs, err := parseHeaders("trace-id=9f2c\n\n  k = v=w\r\nempty=")
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, h := range hs {
		got = append(got, h.Key+"|"+string(h.Value))
	}
	if strings.Join(got, ",") != "trace-id|9f2c,k| v=w,empty|" {
		t.Fatalf("headers = %v", got)
	}
	for _, bad := range []string{"novalue", "=v"} {
		if _, err := parseHeaders(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestFormatting(t *testing.T) {
	for ms, want := range map[int64]string{
		604800000: "7d", 129600000: "36h", 5400000: "90m", 30000: "30s", 250: "250ms", -1: "∞", 0: "0ms",
	} {
		if got := humanMillis(ms); got != want {
			t.Errorf("humanMillis(%d) = %q, want %q", ms, got, want)
		}
	}
	for _, c := range []struct {
		tp   kafka.Topic
		want string
	}{
		{kafka.Topic{RetentionMs: 604800000, RetentionKnown: true, Cleanup: "delete"}, "7d"},
		{kafka.Topic{RetentionMs: 604800000, RetentionKnown: true, Cleanup: "compact"}, "compact"},
		{kafka.Topic{RetentionMs: 86400000, RetentionKnown: true, Cleanup: "compact,delete"}, "1d+compact"},
		{kafka.Topic{RetentionMs: -1, RetentionKnown: true, Cleanup: "delete"}, "∞"},
		{kafka.Topic{}, "–"},
	} {
		if got := retentionText(c.tp); got != c.want {
			t.Errorf("retentionText(%+v) = %q, want %q", c.tp, got, c.want)
		}
	}
	for n, want := range map[int]string{0: "0", 999: "999", 1204: "1,204", 1234567: "1,234,567"} {
		if got := commas(n); got != want {
			t.Errorf("commas(%d) = %q", n, got)
		}
	}
	now := time.Date(2026, 11, 30, 20, 0, 0, 0, time.Local)
	if got := formatTime(time.Date(2026, 11, 30, 18, 24, 51, 0, time.Local), now); got != "18:24:51" {
		t.Errorf("today: %q", got)
	}
	if got := formatTime(time.Date(2026, 11, 29, 18, 24, 51, 0, time.Local), now); got != "11-29 18:24" {
		t.Errorf("yesterday: %q", got)
	}
}
