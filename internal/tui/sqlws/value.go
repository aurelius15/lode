package sqlws

import (
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/tui/components/grid"
)

// Value rendering for the Data view, the record view and (M3) the Query
// tab. Values come from sqldb.ResultSet: nil, int64, uint64, float64,
// bool, string, time.Time or []byte (binary columns only).

// Cell renders a value for one grid cell. The grid makes the text safe for
// the terminal and truncates it.
func Cell(v any, typ string) grid.Cell {
	if v == nil {
		return grid.Cell{Null: true}
	}
	return grid.Cell{Text: Text(v, typ), Right: isNumeric(v, typ)}
}

// Text is the full text of a value, as copied with `y`: binary values
// that are not text become 0x… hex. NULL is "". The result is not yet safe
// for the terminal (see decode.SingleLine / decode.Lines).
func Text(v any, typ string) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case []byte:
		s, _ := decode.Bytes(x)
		return s
	case time.Time:
		return formatTime(x, typ)
	case int64:
		return strconv.FormatInt(x, 10)
	case int32:
		return strconv.FormatInt(int64(x), 10)
	case int:
		return strconv.Itoa(x)
	case uint64:
		return strconv.FormatUint(x, 10)
	case float64:
		if isSingleFloat(typ) {
			// pgx widens float4 to float64; format at the stored precision.
			return formatFloat(x, 32)
		}
		return formatFloat(x, 64)
	case float32:
		return formatFloat(float64(x), 32)
	case bool:
		return strconv.FormatBool(x)
	default:
		return fmt.Sprint(x)
	}
}

// RecordLines renders a value for the record view: JSON pretty-printed,
// binary as a hex dump, text split into lines; all safe for the terminal.
// NULL is reported separately so it can be dimmed.
func RecordLines(v any, typ string) (lines []string, null bool) {
	switch x := v.(type) {
	case nil:
		return []string{grid.NullText}, true
	case []byte:
		if !decode.IsText(x) {
			return decode.HexDump(x), false
		}
	}
	s := Text(v, typ)
	if isJSONType(typ) || decode.IsJSON(s) {
		if p, ok := decode.PrettyJSON(s); ok {
			s = p
		}
	}
	return decode.Lines(s), false
}

func isJSONType(typ string) bool { return typ == "JSON" || typ == "JSONB" }

func isNumeric(v any, typ string) bool {
	switch v.(type) {
	case int64, int32, int, uint64, float64, float32:
		return true
	}
	switch typ {
	case "NUMERIC", "DECIMAL":
		return true
	}
	return false
}

// formatTime renders dates as dates, timestamps without time zone without
// an offset, and everything else with its offset. Times are shown in the
// zone the driver returned (the session time zone).
func formatTime(t time.Time, typ string) string {
	switch typ {
	case "DATE":
		return t.Format(time.DateOnly)
	case "TIMESTAMP", "DATETIME":
		return t.Format("2006-01-02 15:04:05.999999")
	}
	return t.Format("2006-01-02 15:04:05.999999-07:00")
}

// isSingleFloat reports single-precision column types (Postgres real,
// MySQL FLOAT).
func isSingleFloat(typ string) bool { return typ == "FLOAT4" || typ == "FLOAT" }

// formatFloat prints the shortest text that round-trips at the given
// precision (32 or 64 bits), avoiding exponents for everyday magnitudes.
func formatFloat(f float64, bits int) string {
	if a := math.Abs(f); a != 0 && (a < 1e-4 || a >= 1e15) {
		return strconv.FormatFloat(f, 'g', -1, bits)
	}
	return strconv.FormatFloat(f, 'f', -1, bits)
}
