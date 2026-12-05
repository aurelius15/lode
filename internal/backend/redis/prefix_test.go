package redis

import (
	"context"
	"fmt"
	"slices"
	"testing"
)

func TestMatchPrefix(t *testing.T) {
	for in, want := range map[string]string{
		"":          "*",
		"user:":     "user:*",
		`a*b?[c]\d`: `a\*b\?\[c\]\\d*`,
	} {
		if got := MatchPrefix(in); got != want {
			t.Errorf("MatchPrefix(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestKeysWithPrefix(t *testing.T) {
	s, cl, rec := newMini(t, false)
	for i := range 30 {
		must(t, s.Set(fmt.Sprintf("user:%d", i), "x"))
	}
	must(t, s.Set("user*star", "x"))
	must(t, s.Set("order:1", "x"))
	ctx := context.Background()

	keys, complete, err := KeysWithPrefix(ctx, cl, "user:1")
	if err != nil || !complete {
		t.Fatalf("complete %v, err %v", complete, err)
	}
	want := []string{"user:1", "user:10", "user:11", "user:12", "user:13", "user:14", "user:15", "user:16", "user:17", "user:18", "user:19"}
	if !slices.Equal(keys, want) {
		t.Errorf("keys %v", keys)
	}
	// Glob characters in the prefix match themselves only.
	if keys, _, _ := KeysWithPrefix(ctx, cl, "user*"); !slices.Equal(keys, []string{"user*star"}) {
		t.Errorf("user*: %v", keys)
	}
	if slices.Contains(rec.names(), "keys") {
		t.Error("KEYS was used")
	}

	// The search stops after PrefixSteps steps (miniredis ignores COUNT,
	// so a fake pages instead).
	p := &pager{per: 3}
	keys, complete, err = KeysWithPrefix(ctx, p, "k")
	if err != nil || complete || len(keys) != 3*PrefixSteps || p.steps != PrefixSteps {
		t.Errorf("%d keys, complete %v, %d steps, err %v", len(keys), complete, p.steps, err)
	}
	// … or once it has PrefixMax keys.
	p = &pager{per: 60}
	keys, _, _ = KeysWithPrefix(ctx, p, "k")
	if p.steps != 2 || len(keys) != 120 {
		t.Errorf("%d keys in %d steps", len(keys), p.steps)
	}
}

// pager is a Browser whose endless SCAN returns per keys a step.
type pager struct {
	Browser
	per, steps int
}

func (p *pager) Scan(_ context.Context, cur ScanCursor, _ string, _ int) ([]string, ScanCursor, error) {
	p.steps++
	keys := make([]string, p.per)
	for i := range keys {
		keys[i] = fmt.Sprintf("k%d-%d", p.steps, i)
	}
	return keys, ScanCursor{started: true, next: map[string]uint64{"": uint64(p.steps)}, done: map[string]bool{}}, nil
}
