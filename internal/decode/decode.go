// Package decode turns raw values into display text: JSON (pretty-printed),
// UTF-8 text or hex. It is shared by the SQL Data view and, later, Kafka
// messages and Redis values (SPEC §8).
//
// Everything that reaches the terminal goes through SingleLine or Lines,
// which replace control characters so stored data cannot move the cursor,
// change colours or otherwise drive the terminal.
package decode

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Replacement is shown instead of a control character.
const Replacement = '�'

// Newline marks a line break in single-line text.
const Newline = '↵'

// TabWidth is the number of spaces a tab expands to in multi-line text.
const TabWidth = 4

// IsText reports whether b is valid UTF-8 without control characters other
// than tab, newline and carriage return.
func IsText(b []byte) bool {
	if !utf8.Valid(b) {
		return false
	}
	for _, r := range string(b) {
		if r != '\t' && r != '\n' && r != '\r' && unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// Bytes returns b as text when it is text (IsText), otherwise as "0x…"
// hex. The bool reports whether it is text.
func Bytes(b []byte) (string, bool) {
	if IsText(b) {
		return string(b), true
	}
	return "0x" + hex.EncodeToString(b), false
}

// HexDump returns a hex dump of b, 16 bytes per line with offsets and an
// ASCII column (the format of `hexdump -C`).
func HexDump(b []byte) []string {
	if len(b) == 0 {
		return []string{""}
	}
	return strings.Split(strings.TrimRight(hex.Dump(b), "\n"), "\n")
}

// IsJSON reports whether s is a JSON object or array.
func IsJSON(s string) bool {
	t := strings.TrimSpace(s)
	if t == "" || (t[0] != '{' && t[0] != '[') {
		return false
	}
	return json.Valid([]byte(t))
}

// PrettyJSON indents valid JSON with two spaces. It returns s unchanged and
// false when s is not valid JSON.
func PrettyJSON(s string) (string, bool) {
	var buf bytes.Buffer
	if err := json.Indent(&buf, []byte(strings.TrimSpace(s)), "", "  "); err != nil {
		return s, false
	}
	return buf.String(), true
}

// SingleLine makes s safe to print on one line: newlines become ↵, tabs a
// space, carriage returns are dropped and other control characters (and
// invalid UTF-8) become �.
func SingleLine(s string) string {
	if isPlain(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToValidUTF8(s, string(Replacement)) {
		switch {
		case r == '\n':
			b.WriteRune(Newline)
		case r == '\t':
			b.WriteByte(' ')
		case r == '\r':
		case unicode.IsControl(r):
			b.WriteRune(Replacement)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Lines splits s into lines that are safe to print: tabs expand to
// TabWidth spaces, carriage returns are dropped and other control
// characters (and invalid UTF-8) become �.
func Lines(s string) []string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if isPlain(l) {
			continue
		}
		var b strings.Builder
		for _, r := range strings.ToValidUTF8(l, string(Replacement)) {
			switch {
			case r == '\t':
				b.WriteString(strings.Repeat(" ", TabWidth))
			case r == '\r':
			case unicode.IsControl(r):
				b.WriteRune(Replacement)
			default:
				b.WriteRune(r)
			}
		}
		lines[i] = b.String()
	}
	return lines
}

// isPlain reports whether s is printable ASCII, the common fast path.
func isPlain(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c >= 0x7f {
			return false
		}
	}
	return true
}
