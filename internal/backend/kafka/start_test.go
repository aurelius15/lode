package kafka

import (
	"testing"
	"time"
)

func TestParseTime(t *testing.T) {
	now := time.Date(2026, 11, 30, 18, 24, 51, 0, time.Local)
	ok := map[string]time.Time{
		"-15m":                      now.Add(-15 * time.Minute),
		"15m":                       now.Add(-15 * time.Minute),
		"-2h":                       now.Add(-2 * time.Hour),
		"-1h30m":                    now.Add(-90 * time.Minute),
		"-90s":                      now.Add(-90 * time.Second),
		"-1d":                       now.Add(-24 * time.Hour),
		"-1d12h":                    now.Add(-36 * time.Hour),
		"2026-11-30 18:00":          time.Date(2026, 11, 30, 18, 0, 0, 0, time.Local),
		"2026-11-30 18:00:05":       time.Date(2026, 11, 30, 18, 0, 5, 0, time.Local),
		"2026-11-30T18:00":          time.Date(2026, 11, 30, 18, 0, 0, 0, time.Local),
		"2026-11-30":                time.Date(2026, 11, 30, 0, 0, 0, 0, time.Local),
		"2026-11-30T18:00:00Z":      time.Date(2026, 11, 30, 18, 0, 0, 0, time.UTC),
		"2026-11-30T18:00:00+02:00": time.Date(2026, 11, 30, 16, 0, 0, 0, time.UTC),
		"1764527091":                time.Unix(1764527091, 0),
		"1764527091123":             time.UnixMilli(1764527091123),
		"  -5m  ":                   now.Add(-5 * time.Minute),
	}
	for in, want := range ok {
		got, err := ParseTime(in, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("ParseTime(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "yesterday", "-15x", "--5m", "2026-13-01", "12345", "-d"} {
		if got, err := ParseTime(bad, now); err == nil {
			t.Errorf("ParseTime(%q) = %v, want an error", bad, got)
		}
	}
}

func TestParseStart(t *testing.T) {
	now := time.Date(2026, 11, 30, 18, 24, 51, 0, time.UTC)
	cases := []struct {
		kind  StartKind
		in    string
		want  Start
		label string
	}{
		{StartNewest, "ignored", Start{Kind: StartNewest}, "newest"},
		{StartOldest, "", Start{Kind: StartOldest}, "oldest"},
		{StartNewestMinus, "100", Start{Kind: StartNewestMinus, N: 100}, "newest-100"},
		{StartNewestMinus, "1,000", Start{Kind: StartNewestMinus, N: 1000}, "newest-1000"},
		{StartOffset, "4123987", Start{Kind: StartOffset, N: 4123987}, "offset 4123987"},
		{StartOffset, "0", Start{Kind: StartOffset, N: 0}, "offset 0"},
		{StartTimestamp, "-15m", Start{Kind: StartTimestamp, Time: now.Add(-15 * time.Minute), Label: "-15m"}, "-15m"},
	}
	for _, c := range cases {
		got, err := ParseStart(c.kind, c.in, now)
		if err != nil || got.Kind != c.want.Kind || got.N != c.want.N || !got.Time.Equal(c.want.Time) || got.String() != c.label {
			t.Errorf("ParseStart(%v, %q) = %+v (%q), %v", c.kind, c.in, got, got.String(), err)
		}
	}
	for _, c := range []struct {
		kind StartKind
		in   string
	}{
		{StartNewestMinus, ""}, {StartNewestMinus, "0"}, {StartNewestMinus, "-5"}, {StartNewestMinus, "ten"},
		{StartOffset, ""}, {StartOffset, "-1"}, {StartOffset, "1.5"},
		{StartTimestamp, ""}, {StartTimestamp, "soon"},
	} {
		if _, err := ParseStart(c.kind, c.in, now); err == nil {
			t.Errorf("ParseStart(%v, %q): want an error", c.kind, c.in)
		}
	}
}
