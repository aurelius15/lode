package components

import (
	"strconv"
	"strings"
)

// Unknown is shown for values that are not known (row estimates of views,
// sizes of views, …).
const Unknown = "–"

// HumanCount formats a count compactly: 42, 900K, 1.2M, 3.4B. Negative
// values are unknown.
func HumanCount(n int64) string {
	if n < 0 {
		return Unknown
	}
	if n < 1000 {
		return strconv.FormatInt(n, 10)
	}
	return scaled(float64(n), 1000, []string{"K", "M", "B", "T"}, "")
}

// HumanBytes formats a size with 1024-based units like pg_size_pretty:
// 512 B, 16 kB, 840 MB, 2.1 GB. Negative values are unknown.
func HumanBytes(n int64) string {
	if n < 0 {
		return Unknown
	}
	if n < 1024 {
		return strconv.FormatInt(n, 10) + " B"
	}
	return scaled(float64(n), 1024, []string{"kB", "MB", "GB", "TB", "PB"}, " ")
}

// scaled divides v by base until it fits a unit. Values below 10 keep one
// decimal ("1.2M"), larger ones are rounded ("840 MB").
func scaled(v, base float64, units []string, sep string) string {
	for i, u := range units {
		v /= base
		last := i == len(units)-1
		var s string
		if v < 9.95 {
			s = strconv.FormatFloat(v, 'f', 1, 64)
			s = strings.TrimSuffix(s, ".0")
		} else {
			if v >= base-0.5 && !last {
				continue
			}
			s = strconv.FormatFloat(v, 'f', 0, 64)
		}
		return s + sep + u
	}
	return ""
}
