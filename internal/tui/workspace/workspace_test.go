package workspace

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/tui/theme"
)

// recTab records the messages routed to it.
type recTab struct {
	*Placeholder
	got       []tea.Msg
	active    bool
	activated int
}

func (r *recTab) Update(msg tea.Msg) tea.Cmd { r.got = append(r.got, msg); return nil }
func (r *recTab) Activate() tea.Cmd          { r.active = true; r.activated++; return nil }
func (r *recTab) Deactivate()                { r.active = false }

func recTabs(t *theme.Theme) []Tab {
	out := Placeholders(t, backend.KindSQL)
	for i, p := range out {
		out[i] = &recTab{Placeholder: p.(*Placeholder)}
	}
	return out
}

var pg = config.Connection{Name: "pg", Type: config.TypePostgres, Valid: true}

func TestRoutingAndReset(t *testing.T) {
	th := theme.New()
	old := recTabs(th)
	closed := 0
	ws := New(th, pg, 0, old, func() error { closed++; return nil })
	ws.Show()
	if !old[0].(*recTab).active {
		t.Fatal("Show should activate the tab")
	}

	// Messages come back wrapped for the same tab; app-level ones pass.
	msg := ws.wrap(0, func() tea.Msg { return "result" })()
	if _, ok := msg.(Msg); !ok {
		t.Fatalf("not wrapped: %T", msg)
	}
	if c := ws.wrap(0, func() tea.Msg { return CopyMsg{Text: "x"} })(); c != (CopyMsg{Text: "x"}) {
		t.Fatalf("CopyMsg wrapped: %#v", c)
	}
	batch := ws.wrap(0, tea.Batch(func() tea.Msg { return "a" }, func() tea.Msg { return "b" }))()
	if b, ok := batch.(tea.BatchMsg); !ok || len(b) != 2 {
		t.Fatalf("batch = %#v", batch)
	}
	ws.Update(msg)
	if got := old[0].(*recTab).got; len(got) != 1 || got[0] != "result" {
		t.Fatalf("routed %v", got)
	}

	// After Reset the old tab's late result is dropped, not given to the
	// new tab at the same index.
	late := ws.wrap(0, func() tea.Msg { return "late" })()
	fresh := recTabs(th)
	cmd := ws.Reset(pg, fresh, nil)
	if cmd != nil {
		cmd()
	}
	if closed != 1 {
		t.Fatalf("old resources closed %d times", closed)
	}
	if !fresh[0].(*recTab).active || old[0].(*recTab).active {
		t.Fatal("Reset should deactivate the old tab and activate the new one")
	}
	ws.Update(late)
	if got := fresh[0].(*recTab).got; len(got) != 0 {
		t.Fatalf("stale message reached the new tab: %v", got)
	}
	other := New(th, pg, 0, recTabs(th), nil)
	ws.Update(other.wrap(0, func() tea.Msg { return "foreign" })())
	if got := fresh[0].(*recTab).got; len(got) != 0 {
		t.Fatalf("another workspace's message reached this one: %v", got)
	}
}

func TestTabSwitchingActivates(t *testing.T) {
	th := theme.New()
	tabs := recTabs(th)
	ws := New(th, pg, 0, tabs, nil)
	ws.SetSize(100, 20)
	ws.Show()
	ws.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("3")})
	if ws.Active() != 2 || tabs[0].(*recTab).active || !tabs[2].(*recTab).active {
		t.Fatal("switching tabs should deactivate the old and activate the new tab")
	}
	ws.Hide()
	if tabs[2].(*recTab).active {
		t.Fatal("Hide should deactivate the visible tab")
	}
	ws.Show()
	if tabs[2].(*recTab).activated != 2 {
		t.Fatal("Show should activate it again")
	}
	if cmd := ws.Update(tea.KeyMsg{Type: tea.KeyEsc}); cmd == nil {
		t.Fatal("unused esc should go home")
	} else if _, ok := cmd().(GoHomeMsg); !ok {
		t.Fatal("esc did not ask to go home")
	}
}

// TabMsg hands a message to another tab of the workspace, visible or not.
func TestTabMsgRouting(t *testing.T) {
	th := theme.New()
	tabs := recTabs(th)
	ws := New(th, pg, 1, tabs, nil)
	ws.Show()
	ws.Update(ws.wrap(1, func() tea.Msg { return TabMsg{Tab: 0, Msg: "produced"} })())
	if got := tabs[0].(*recTab).got; len(got) != 1 || got[0] != "produced" {
		t.Fatalf("tab 0 got %v", got)
	}
	if got := tabs[1].(*recTab).got; len(got) != 0 {
		t.Fatalf("the sender got %v", got)
	}
	if ws.Active() != 1 {
		t.Fatal("TabMsg switched tabs")
	}
	ws.Update(ws.wrap(1, func() tea.Msg { return TabMsg{Tab: 9, Msg: "lost"} })())
}

func TestTabIndex(t *testing.T) {
	if TabIndex(backend.KindKafka, "groups") != 2 || TabIndex(backend.KindSQL, "2") != 1 || TabIndex(backend.KindRedis, "nope") != -1 {
		t.Fatal("TabIndex")
	}
}
