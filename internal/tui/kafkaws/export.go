package kafkaws

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"time"
	"unicode/utf8"

	"github.com/aurelius15/lode/internal/backend/kafka"
)

// jsonHeader is one header in an exported line.
type jsonHeader struct {
	Key           *string `json:"key"`
	KeyEncoding   string  `json:"key_encoding,omitempty"`
	Value         *string `json:"value"`
	ValueEncoding string  `json:"value_encoding,omitempty"`
}

// jsonMessage is one exported line (SPEC §6.6: partition, offset,
// timestamp, key, value, headers).
type jsonMessage struct {
	Topic         string       `json:"topic"`
	Partition     int32        `json:"partition"`
	Offset        int64        `json:"offset"`
	Timestamp     string       `json:"timestamp"`
	Key           *string      `json:"key"`
	KeyEncoding   string       `json:"key_encoding,omitempty"`
	Value         *string      `json:"value"`
	ValueEncoding string       `json:"value_encoding,omitempty"`
	Headers       []jsonHeader `json:"headers"`
}

// encodeBytes returns b as a JSON string field: UTF-8 text as is, other
// bytes base64 with the encoding named; nil is null.
func encodeBytes(b []byte) (*string, string) {
	if b == nil {
		return nil, ""
	}
	if utf8.Valid(b) {
		s := string(b)
		return &s, ""
	}
	s := base64.StdEncoding.EncodeToString(b)
	return &s, "base64"
}

// writeJSONL writes one JSON object per message, oldest first. Keys,
// values, header keys and header values are strings when they are valid
// UTF-8 (JSON values stay text, so the exact bytes survive), otherwise
// base64 with a *_encoding field; null is null. Timestamps are RFC 3339 in
// UTC with milliseconds.
func writeJSONL(w io.Writer, recs []kafka.Record) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, r := range recs {
		m := jsonMessage{
			Topic:     r.Topic,
			Partition: r.Partition,
			Offset:    r.Offset,
			Timestamp: r.Timestamp.UTC().Format("2006-01-02T15:04:05.000Z07:00"),
			Headers:   []jsonHeader{},
		}
		m.Key, m.KeyEncoding = encodeBytes(r.Key)
		m.Value, m.ValueEncoding = encodeBytes(r.Value)
		for _, h := range r.Headers {
			var jh jsonHeader
			// Header keys are strings in franz-go but may hold any bytes.
			jh.Key, jh.KeyEncoding = encodeBytes([]byte(h.Key))
			jh.Value, jh.ValueEncoding = encodeBytes(h.Value)
			m.Headers = append(m.Headers, jh)
		}
		if err := enc.Encode(m); err != nil {
			return err
		}
	}
	return nil
}

// formatTime renders a message time for the list: the time of day for
// today's messages, the date and time otherwise.
func formatTime(t, now time.Time) string {
	if t.IsZero() {
		return "–"
	}
	t, now = t.Local(), now.Local()
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return t.Format("15:04:05")
	}
	return t.Format("01-02 15:04")
}
