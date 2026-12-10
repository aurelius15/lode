package sqlws

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/aurelius15/lode/internal/backend/sqldb"
	"github.com/aurelius15/lode/internal/export"
)

// exportFormat is a Query-tab export format (SPEC §6.4), in the order
// the export dialog's format choice cycles through them.
type exportFormat int

const (
	formatCSV exportFormat = iota
	formatJSONL
	formatJSON
	numFormats
)

func (f exportFormat) ext() string {
	switch f {
	case formatJSONL:
		return "jsonl"
	case formatJSON:
		return "json"
	}
	return "csv"
}

func (f exportFormat) String() string {
	switch f {
	case formatJSONL:
		return "JSON lines"
	case formatJSON:
		return "JSON"
	}
	return "CSV"
}

// formatNames are the export dialog's choices, indexed by exportFormat.
func formatNames() []string {
	names := make([]string, numFormats)
	for f := range numFormats {
		names[f] = f.String()
	}
	return names
}

// withExt swaps path's extension for to's when it is from's, so a format
// change in the dialog follows the default name but keeps any other
// name the user typed.
func withExt(path string, from, to exportFormat) string {
	if base, ok := strings.CutSuffix(path, "."+from.ext()); ok {
		return base + "." + to.ext()
	}
	return path
}

// writeExport writes rs to a new file at path (see export.WriteFile: 0600,
// never overwriting).
func writeExport(path string, f exportFormat, rs *sqldb.ResultSet) error {
	return export.WriteFile(path, func(w io.Writer) error { return render(w, f, rs) })
}

// exportText is rs in format f, as the file would hold it, for the
// clipboard.
func exportText(f exportFormat, rs *sqldb.ResultSet) (string, error) {
	var b strings.Builder
	err := render(&b, f, rs)
	return b.String(), err
}

// render writes rs to w in format f.
func render(w io.Writer, f exportFormat, rs *sqldb.ResultSet) error {
	switch f {
	case formatJSONL:
		return writeJSONL(w, rs)
	case formatJSON:
		return writeJSON(w, rs)
	}
	return writeCSV(w, rs)
}

// writeCSV writes a header and the rows (RFC 4180 quoting, "\n" line
// ends). NULL is an empty field and an empty string is "", so the two stay
// distinguishable; values are rendered like `y` copies them (binary as
// 0x…, times with their offset).
func writeCSV(w io.Writer, rs *sqldb.ResultSet) error {
	var b strings.Builder
	line := func(fields []string, null []bool) error {
		b.Reset()
		for i, f := range fields {
			if i > 0 {
				b.WriteByte(',')
			}
			switch {
			case null != nil && null[i]:
			case f == "" || strings.ContainsAny(f, ",\"\r\n") || f[0] == ' ' || f[0] == '\t':
				b.WriteByte('"')
				b.WriteString(strings.ReplaceAll(f, `"`, `""`))
				b.WriteByte('"')
			default:
				b.WriteString(f)
			}
		}
		b.WriteByte('\n')
		_, err := io.WriteString(w, b.String())
		return err
	}
	header := make([]string, len(rs.Fields))
	for i, f := range rs.Fields {
		header[i] = f.Name
	}
	if err := line(header, nil); err != nil {
		return err
	}
	fields := make([]string, len(rs.Fields))
	null := make([]bool, len(rs.Fields))
	for _, row := range rs.Rows {
		for i := range rs.Fields {
			var v any
			if i < len(row) {
				v = row[i]
			}
			null[i] = v == nil
			fields[i] = Text(v, rs.Fields[i].Type)
		}
		if err := line(fields, null); err != nil {
			return err
		}
	}
	return nil
}

// writeJSONL writes one JSON object per row (see rowObjects), one per
// line.
func writeJSONL(w io.Writer, rs *sqldb.ResultSet) error {
	return rowObjects(rs, func(obj []byte) error {
		_, err := w.Write(append(obj, '\n'))
		return err
	})
}

// writeJSON writes one JSON array of the row objects (see rowObjects),
// indented by two spaces; "[]" without rows.
func writeJSON(w io.Writer, rs *sqldb.ResultSet) error {
	if len(rs.Rows) == 0 {
		_, err := io.WriteString(w, "[]\n")
		return err
	}
	var buf bytes.Buffer
	sep := "[\n  "
	err := rowObjects(rs, func(obj []byte) error {
		buf.Reset()
		buf.WriteString(sep)
		sep = ",\n  "
		if err := json.Indent(&buf, obj, "  ", "  "); err != nil {
			return err
		}
		_, err := w.Write(buf.Bytes())
		return err
	})
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, "\n]\n")
	return err
}

// rowObjects calls emit with each row as a compact JSON object, columns in
// result order (a repeated column name gets a _2, _3 … suffix). NULL is
// null, numbers and booleans are JSON numbers and booleans (NUMERIC /
// DECIMAL text too, unchanged), JSON columns are embedded as JSON, binary
// values that are not text are 0x… hex strings, everything else is a
// string. The slice is reused after emit returns.
func rowObjects(rs *sqldb.ResultSet, emit func(obj []byte) error) error {
	keys := make([][]byte, len(rs.Fields))
	seen := map[string]int{}
	for i, f := range rs.Fields {
		name := f.Name
		if n := seen[f.Name]; n > 0 {
			name = fmt.Sprintf("%s_%d", f.Name, n+1)
		}
		seen[f.Name]++
		k, err := json.Marshal(name)
		if err != nil {
			return err
		}
		keys[i] = k
	}
	var b []byte
	for _, row := range rs.Rows {
		b = append(b[:0], '{')
		for i, f := range rs.Fields {
			if i > 0 {
				b = append(b, ',')
			}
			b = append(b, keys[i]...)
			b = append(b, ':')
			var v any
			if i < len(row) {
				v = row[i]
			}
			jv, err := jsonValue(v, f.Type)
			if err != nil {
				return err
			}
			b = append(b, jv...)
		}
		b = append(b, '}')
		if err := emit(b); err != nil {
			return err
		}
	}
	return nil
}

func jsonValue(v any, typ string) ([]byte, error) {
	switch x := v.(type) {
	case nil:
		return []byte("null"), nil
	case bool:
		return strconv.AppendBool(nil, x), nil
	case int64, int32, int, uint64:
		return []byte(Text(x, typ)), nil
	case float64, float32:
		f, _ := x.(float64)
		if f32, ok := x.(float32); ok {
			f = float64(f32)
		}
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return json.Marshal(Text(x, typ))
		}
		return []byte(Text(x, typ)), nil
	case string:
		switch {
		case isJSONType(typ) && json.Valid([]byte(x)):
			var buf bytes.Buffer
			if err := json.Compact(&buf, []byte(x)); err == nil {
				return buf.Bytes(), nil
			}
		case (typ == "NUMERIC" || typ == "DECIMAL") && isJSONNumber(x):
			return []byte(x), nil
		}
	}
	return json.Marshal(Text(v, typ))
}

// isJSONNumber reports whether s is a valid JSON number literal.
func isJSONNumber(s string) bool {
	if s == "" {
		return false
	}
	var n json.Number
	return json.Unmarshal([]byte(s), &n) == nil && n.String() == s
}

// expandHome turns a leading ~ into the home directory.
func expandHome(path, home string) string { return export.ExpandHome(path, home) }

// shortenHome shows paths under the home directory as ~/….
func shortenHome(path, home string) string { return export.ShortenHome(path, home) }
