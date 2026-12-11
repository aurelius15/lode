package kafka

import (
	"fmt"
	"testing"
)

func TestFilter(t *testing.T) {
	rec := func(key, val string, headers ...Header) Record {
		r := Record{Value: []byte(val), Headers: headers}
		if key != "" {
			r.Key = []byte(key)
		}
		return r
	}
	msgs := []Record{
		rec("order-1", `{"type":"Paid"}`),
		rec("order-2", `{"type":"created"}`, Header{Key: "trace-id", Value: []byte("9F2C01")}),
		rec("", "plain PAID text", Header{Key: "source", Value: []byte("billing")}, Header{Key: "trace-id", Value: []byte("77aa")}),
		{Value: []byte{0xff, 'p', 'a', 'i', 'd'}},
		{Key: []byte("é-key"), Value: nil, Headers: []Header{{Key: "Retry", Value: nil}}},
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
		// Headers, each read as key=value.
		{"trace-id", []int{1, 2}},
		{"trace-id=9f2c", []int{1}},
		{"9f2c01", []int{1}},
		{"BILLING", []int{2}},
		{"source=billing", []int{2}},
		{"retry=", []int{4}},
		{"id=77", []int{2}},
		{"source=77aa", nil}, // one header at a time
		{`re:^trace-id=[0-9a-f]+$`, []int{2}},
		{`re:(?i)^trace-id=9f2c`, []int{1}},
		{`re:^Retry=$`, []int{4}},
	}
	for _, c := range cases {
		f, err := ParseFilter(c.filter)
		if err != nil {
			t.Fatalf("%q: %v", c.filter, err)
		}
		var got []int
		for i := range msgs {
			if f.Match(&msgs[i]) {
				got = append(got, i)
			}
		}
		if fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("filter %q matched %v, want %v", c.filter, got, c.want)
		}
	}
	if _, err := ParseFilter("re:("); err == nil {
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
