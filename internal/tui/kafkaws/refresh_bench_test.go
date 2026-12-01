package kafkaws

import (
	"fmt"
	"testing"
	"time"

	"github.com/aurelius15/lode/internal/backend/kafka"
	"github.com/aurelius15/lode/internal/tui/theme"
)

// benchRefresh measures rebuilding and rendering the Messages list with n
// buffered messages (once per batch while a topic streams).
func benchRefresh(b *testing.B, n int) {
	m := NewMessages(Options{Theme: theme.New(), BufferSize: n, Now: time.Now}, nil)
	m.topic.Name = "t"
	now := time.Now()
	for i := range n {
		e := newEntry(kafka.Record{Partition: int32(i % 6), Offset: int64(i), Timestamp: now, Key: fmt.Appendf(nil, "order-%d", i),
			Value: fmt.Appendf(nil, `{"type":"paid","order":%d,"amount":12.30,"items":[{"sku":"a","qty":1}]}`, i)}, now)
		e.match = true
		m.buf.push(e)
	}
	b.ResetTimer()
	for range b.N {
		m.refresh()
		_ = m.View(120, 30)
	}
}

func BenchmarkRefresh5k(b *testing.B)   { benchRefresh(b, 5000) }
func BenchmarkRefresh100k(b *testing.B) { benchRefresh(b, 100000) }
