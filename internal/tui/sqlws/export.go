package sqlws

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/aurelius15/lode/internal/backend/sqldb"
)

// exportFormat is a Query-tab export format (SPEC §6.4).
type exportFormat int

const (
	formatCSV exportFormat = iota
	formatJSONL
)

func (f exportFormat) ext() string {
	if f == formatJSONL {
		return "jsonl"
	}
	return "csv"
}

func (f exportFormat) String() string {
	if f == formatJSONL {
		return "JSON lines"
	}
	return "CSV"
}

// Export file modes: results may hold sensitive data.
const (
	exportFileMode fs.FileMode = 0o600
	exportDirMode  fs.FileMode = 0o700
)

// writeExport writes rs to a new file at path. It never overwrites: an
// existing file is an error. Missing directories are created (0700).
func writeExport(path string, f exportFormat, rs *sqldb.ResultSet) (err error) {
	if err := os.MkdirAll(filepath.Dir(path), exportDirMode); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, exportFileMode)
	if err != nil {
		return err // fs.ErrExist when the file exists
	}
	defer func() {
		if cerr := file.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(path)
		}
	}()
	w := bufio.NewWriter(file)
	if f == formatJSONL {
		err = writeJSONL(w, rs)
	} else {
		err = writeCSV(w, rs)
	}
	if err != nil {
		return err
	}
	return w.Flush()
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

// writeJSONL writes one JSON object per row with the columns in result
// order (a repeated column name gets a _2, _3 … suffix). NULL is null,
// numbers and booleans are JSON numbers and booleans (NUMERIC / DECIMAL
// text too, unchanged), JSON columns are embedded as JSON, binary values
// that are not text are 0x… hex strings, everything else is a string.
func writeJSONL(w io.Writer, rs *sqldb.ResultSet) error {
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
		b = append(b, '}', '\n')
		if _, err := w.Write(b); err != nil {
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
func expandHome(path, home string) string {
	if home == "" {
		return path
	}
	if path == "~" {
		return home
	}
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		return filepath.Join(home, rest)
	}
	return path
}

// shortenHome shows paths under the home directory as ~/….
func shortenHome(path, home string) string {
	if home == "" {
		return path
	}
	if rest, ok := strings.CutPrefix(path, home+string(filepath.Separator)); ok {
		return "~/" + rest
	}
	return path
}
