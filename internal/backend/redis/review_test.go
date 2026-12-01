package redis

import (
	"context"
	"testing"
	"time"
)

// Review finding: sub-millisecond and overflowing TTLs were accepted
// (PEXPIRE 1, or a wrapped negative duration that ran PERSIST).
func TestParseTTLBounds(t *testing.T) {
	for _, in := range []string{"1ns", "500us", "200000d", "36501d", "9999999999999", "100000000h"} {
		if d, err := ParseTTL(in); err == nil {
			t.Errorf("ParseTTL(%q) = %v, want an error", in, d)
		}
	}
	for in, want := range map[string]time.Duration{"1ms": time.Millisecond, "36500d": MaxTTL, "0": 0} {
		if d, err := ParseTTL(in); err != nil || d != want {
			t.Errorf("ParseTTL(%q) = %v, %v", in, d, err)
		}
	}
}

// Review finding: a stored "OK" showed as a status reply.
func TestOKValueIsAString(t *testing.T) {
	s, cl, _ := newMini(t, false)
	must(t, s.Set("k", "OK"))
	ctx := context.Background()
	r, err := cl.Exec(ctx, []string{"GET", "k"})
	if err != nil || r.Kind != ReplyString || r.Str != "OK" {
		t.Fatalf("GET of an OK value: %+v %v", r, err)
	}
	r, err = cl.Exec(ctx, []string{"SET", "k", "v"})
	if err != nil || r.Kind != ReplyStatus {
		t.Fatalf("SET: %+v %v", r, err)
	}
	r, err = cl.Exec(ctx, []string{"SET", "k", "OK", "GET"})
	if err != nil || r.Kind != ReplyString || r.Str != "v" {
		t.Fatalf("SET … GET: %+v %v", r, err)
	}
}

// Review finding: before Redis 7 XINFO GROUPS has no lag, which showed
// as 0 (caught up) instead of unknown.
func TestParseGroupsWithoutLag(t *testing.T) {
	resp2 := []any{[]any{"name", "g", "consumers", int64(2), "pending", int64(5), "last-delivered-id", "7-0"}}
	resp3 := []any{map[any]any{"name": "g", "consumers": int64(2), "pending": int64(5), "last-delivered-id": "7-0", "lag": int64(9)}}
	g2, g3 := parseGroups(resp2), parseGroups(resp3)
	if len(g2) != 1 || g2[0].Lag != -1 || g2[0].Pending != 5 || g2[0].Name != "g" || g2[0].LastDelivered != "7-0" {
		t.Errorf("RESP2 without lag: %+v", g2)
	}
	if len(g3) != 1 || g3[0].Lag != 9 || g3[0].Consumers != 2 {
		t.Errorf("RESP3: %+v", g3)
	}
	nilLag := parseGroups([]any{map[any]any{"name": "g", "lag": nil}})
	if nilLag[0].Lag != -1 {
		t.Errorf("nil lag: %+v", nilLag)
	}
}

// Review finding: may_replicate refused read commands on read-only
// connections; scripts stay refused through their own rule.
func TestReadOnlyAllowsMayReplicateReads(t *testing.T) {
	f := CommandFlags{Name: "pfcount", Flags: []string{"readonly", "may_replicate"}, ACL: []string{"@read", "@hyperloglog"}}
	if r := readOnlyReason([]string{"PFCOUNT", "h"}, f); r != "" {
		t.Errorf("PFCOUNT refused: %s", r)
	}
	if r := readOnlyReason([]string{"EVAL", "x", "0"}, CommandFlags{Name: "eval", Flags: []string{"noscript", "may_replicate"}}); r == "" {
		t.Error("EVAL allowed")
	}
}
