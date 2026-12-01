package redisws

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/aurelius15/lode/internal/backend/redis"
	"github.com/aurelius15/lode/internal/tui/theme"
)

// M7 follow-up: the wheel scrolls back through a subscription's kept
// messages; new messages do not move a view scrolled back, and wheel down
// returns to the newest.
func TestSubscriptionWheel(t *testing.T) {
	at := time.Date(2026, 11, 30, 18, 0, 0, 0, time.UTC)
	c := &Console{theme: theme.New(), opts: Options{Now: func() time.Time { return at }}}
	s := &subscription{gen: 1, channels: []string{"news"}, started: true, cancel: func() {}, entry: &entry{}}
	for i := range 40 {
		s.lines = append(s.lines, subLine{at: at, channel: "news", payload: fmt.Appendf(nil, "msg-%02d", i)})
		s.count++
	}
	c.sub = s
	view := func() string { return ansi.Strip(c.View(100, 12)) } // 10 lines of messages
	has := func(want ...string) {
		t.Helper()
		v := view()
		for _, w := range want {
			if !strings.Contains(v, w) {
				t.Fatalf("view lacks %q:\n%s", w, v)
			}
		}
	}
	has("msg-39", "msg-30")
	up := tea.MouseMsg{Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress}
	down := tea.MouseMsg{Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress}
	c.Update(up)
	has("msg-27", "msg-36", "3 newer lines below")
	if strings.Contains(view(), "msg-37") {
		t.Fatalf("wheel up did not scroll:\n%s", view())
	}
	c.onSubBatch(subBatchMsg{gen: 1, msgs: []redis.PubSubMsg{{Channel: "news", Payload: []byte("msg-40")}, {Channel: "news", Payload: []byte("msg-41")}}})
	has("msg-27", "msg-36", "5 newer lines below")
	for range 20 {
		c.Update(up)
	}
	has("msg-00", "msg-09", "32 newer lines below") // 42 kept, 10 shown
	c.Update(down)
	c.Update(down)
	has("msg-06", "26 newer lines below")
	for range 20 {
		c.Update(down)
	}
	has("msg-41")
	if strings.Contains(view(), "below") {
		t.Fatalf("not back at the newest:\n%s", view())
	}
}
