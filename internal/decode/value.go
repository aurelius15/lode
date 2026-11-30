package decode

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"unicode/utf8"
)

// Kind is what a raw value (a Kafka key or value, a Redis string) holds.
type Kind int

// Value kinds, in detection order.
const (
	// Null is a missing value (a Kafka null key or tombstone).
	Null Kind = iota
	// JSON is a valid JSON object or array.
	JSON
	// Text is valid UTF-8 without control characters (see IsText).
	Text
	// Binary is anything else.
	Binary
)

// String names the kind ("json", "text", "binary", "null").
func (k Kind) String() string {
	switch k {
	case JSON:
		return "json"
	case Text:
		return "text"
	case Binary:
		return "binary"
	default:
		return "null"
	}
}

// Detect classifies b; nil is Null, an empty value is Text.
func Detect(b []byte) Kind {
	switch {
	case b == nil:
		return Null
	case !IsText(b):
		return Binary
	case IsJSON(string(b)):
		return JSON
	}
	return Text
}

// previewHexBytes is how many bytes a binary preview shows.
const previewHexBytes = 24

// Preview renders b on one line of at most limit runes, safe for the
// terminal: JSON compacted, text with ↵ for line breaks, binary as 0x… hex
// of its first bytes. Null is "null". The bool reports a truncation.
func Preview(b []byte, limit int) (string, bool) {
	var s string
	switch Detect(b) {
	case Null:
		return "null", false
	case Binary:
		n := min(len(b), previewHexBytes)
		s = "0x" + hex.EncodeToString(b[:n])
		if n < len(b) {
			return s + "…", true
		}
		return s, false
	case JSON:
		var buf bytes.Buffer
		if json.Compact(&buf, b) == nil {
			s = buf.String()
		} else {
			s = string(b)
		}
	default:
		s = string(b)
	}
	return truncateRunes(SingleLine(s), limit)
}

func truncateRunes(s string, limit int) (string, bool) {
	if limit <= 0 || utf8.RuneCountInString(s) <= limit {
		return s, false
	}
	n := 0
	for i := range s {
		if n == limit-1 {
			return s[:i] + "…", true
		}
		n++
	}
	return s, false
}

// Pretty renders b for a detail view, one entry per line, safe for the
// terminal: JSON indented, text as its lines, binary as a hex dump. Null
// is a single "null" line.
func Pretty(b []byte) []string {
	switch Detect(b) {
	case Null:
		return []string{"null"}
	case Binary:
		return HexDump(b)
	case JSON:
		if p, ok := PrettyJSON(string(b)); ok {
			return Lines(p)
		}
	}
	return Lines(string(b))
}

// Copyable returns the text `y` copies for b: text as is, binary as 0x…
// hex. Null returns false.
func Copyable(b []byte) (string, bool) {
	if b == nil {
		return "", false
	}
	s, _ := Bytes(b)
	return s, true
}
