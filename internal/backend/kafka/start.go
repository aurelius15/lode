package kafka

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// StartKind is where reading starts (SPEC §6.6).
type StartKind int

// Start kinds.
const (
	// StartNewest tails: only records produced from now on.
	StartNewest StartKind = iota
	// StartNewestMinus starts N records before the end of each partition.
	StartNewestMinus
	// StartOldest starts at the log start of each partition.
	StartOldest
	// StartOffset starts at an exact offset of one partition.
	StartOffset
	// StartTimestamp starts at the first record at or after a time.
	StartTimestamp
)

// StartKinds lists the kinds in picker order.
var StartKinds = []StartKind{StartNewest, StartNewestMinus, StartOldest, StartOffset, StartTimestamp}

// String returns the kind's name as the picker shows it.
func (k StartKind) String() string {
	switch k {
	case StartNewestMinus:
		return "newest − N"
	case StartOldest:
		return "oldest"
	case StartOffset:
		return "offset"
	case StartTimestamp:
		return "timestamp"
	default:
		return "newest"
	}
}

// Start is a start position.
type Start struct {
	Kind StartKind
	// N is the count of StartNewestMinus or the offset of StartOffset.
	N int64
	// Time is the instant of StartTimestamp.
	Time time.Time
	// Label is how the user wrote it ("-15m"), shown in titles.
	Label string
}

// Newest is the default start position.
var Newest = Start{Kind: StartNewest}

// String describes the position for titles: "newest", "newest-100",
// "oldest", "offset 4123987", "-15m" or "2026-11-30 18:24:51".
func (s Start) String() string {
	switch s.Kind {
	case StartNewestMinus:
		return fmt.Sprintf("newest-%d", s.N)
	case StartOldest:
		return "oldest"
	case StartOffset:
		return fmt.Sprintf("offset %d", s.N)
	case StartTimestamp:
		if s.Label != "" {
			return s.Label
		}
		return s.Time.Local().Format("2006-01-02 15:04:05")
	default:
		return "newest"
	}
}

// ParseStart builds a start position of kind k from the value the user
// typed: a count for newest − N, an offset for offset, a time for
// timestamp (see ParseTime); newest and oldest take no value.
func ParseStart(k StartKind, value string, now time.Time) (Start, error) {
	value = strings.TrimSpace(value)
	switch k {
	case StartNewest, StartOldest:
		return Start{Kind: k}, nil
	case StartNewestMinus:
		n, err := parseCount(value)
		if err != nil {
			return Start{}, fmt.Errorf("count: %w", err)
		}
		if n == 0 {
			return Start{}, errors.New("count: must be at least 1")
		}
		return Start{Kind: k, N: n}, nil
	case StartOffset:
		n, err := parseCount(value)
		if err != nil {
			return Start{}, fmt.Errorf("offset: %w", err)
		}
		return Start{Kind: k, N: n}, nil
	case StartTimestamp:
		t, err := ParseTime(value, now)
		if err != nil {
			return Start{}, err
		}
		return Start{Kind: k, Time: t, Label: value}, nil
	}
	return Start{}, fmt.Errorf("unknown start position %d", k)
}

// parseCount parses a non-negative integer; "1,000" and "1_000" are
// accepted.
func parseCount(s string) (int64, error) {
	s = strings.NewReplacer(",", "", "_", "").Replace(s)
	if s == "" {
		return 0, errors.New("enter a number")
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%q is not a non-negative whole number", s)
	}
	return n, nil
}

// timeLayouts are the absolute forms ParseTime accepts, in local time
// unless they carry a zone.
var timeLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02T15:04:05",
	"2006-01-02 15:04:05",
	"2006-01-02T15:04",
	"2006-01-02 15:04",
	"2006-01-02",
}

// ParseTime parses a timestamp start position:
//
//   - relative to now: -15m, -2h, -1d, -1h30m, -90s (the minus is
//     optional; days are 24 h);
//   - absolute, local time unless a zone is given: 2026-11-30 18:24,
//     2026-11-30 18:24:51, 2026-11-30T18:24:51Z, 2026-11-30;
//   - a Unix time: 10 digits are seconds, 13 milliseconds.
func ParseTime(s string, now time.Time) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, errors.New("time: enter -15m, -2h or 2026-11-30 18:24")
	}
	if d, ok := parseAgo(s); ok {
		return now.Add(-d), nil
	}
	if isDigits(s) {
		n, err := strconv.ParseInt(s, 10, 64)
		if err == nil {
			switch len(s) {
			case 10:
				return time.Unix(n, 0), nil
			case 13:
				return time.UnixMilli(n), nil
			}
		}
	}
	for _, layout := range timeLayouts {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("time: cannot read %q; use -15m, -2h, 2026-11-30 18:24 or an RFC 3339 time", s)
}

// parseAgo parses "-15m", "2h", "-1d12h" as a duration into the past.
func parseAgo(s string) (time.Duration, bool) {
	s = strings.TrimPrefix(s, "-")
	if s == "" || s[0] < '0' || s[0] > '9' {
		return 0, false
	}
	var days time.Duration
	if i := strings.IndexByte(s, 'd'); i > 0 {
		n, err := strconv.Atoi(s[:i])
		if err != nil {
			return 0, false
		}
		days, s = time.Duration(n)*24*time.Hour, s[i+1:]
		if s == "" {
			return days, true
		}
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, false
	}
	return days + d, true
}

func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}
