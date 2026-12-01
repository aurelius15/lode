package tui

import (
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/exp/golden"
)

var ctrlO = tea.KeyMsg{Type: tea.KeyCtrlO}

func TestSwitcherGolden(t *testing.T) {
	tm := openOrders(t)
	tm.Send(ctrlO)
	for _, m := range typeKeys("dev") {
		tm.Send(m)
	}
	waitFor(t, tm, "> dev")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

// SPEC §11: switching between two open connections with ctrl+o keeps
// each workspace's state; ctrl+o enter goes back to the previous one.
func TestSwitcherKeepsWorkspaceState(t *testing.T) {
	m := openByFilter(t, newModel(t, Options{}, 120, 30), "orders-prod")
	m = drive(t, m, keyMsg("j"), keyMsg("j"))
	mustContain(t, m, "orders selected", "public.orders", "REFERENCED BY")
	// Some query text in a second tab of the same workspace.
	m = drive(t, m, keyMsg("2"), paste("select 42 as answer"), keyMsg("esc"), keyMsg("1"))

	m = drive(t, m, ctrlO)
	if !m.SwitcherOpen() {
		t.Fatal("ctrl+o did not open the switcher")
	}
	m = drive(t, m, append(typeKeys("bill"), keyMsg("enter"))...)
	if m.ActiveWorkspace() != "billing-dev" || m.SwitcherOpen() {
		t.Fatalf("active %q, switcher open %v", m.ActiveWorkspace(), m.SwitcherOpen())
	}
	if m.Workspace("orders-prod").Visible() {
		t.Fatal("the workspace switched away from is still shown (its loads would keep running)")
	}

	// ctrl+o enter: the previous workspace is the first entry.
	m = drive(t, m, ctrlO, keyMsg("enter"))
	if m.ActiveWorkspace() != "orders-prod" {
		t.Fatalf("ctrl+o enter opened %q", m.ActiveWorkspace())
	}
	mustContain(t, m, "selection kept", "public.orders", "REFERENCED BY")
	m = drive(t, m, keyMsg("2"))
	mustContain(t, m, "query text kept", "select 42 as answer")
}

// ctrl+o works from home and while a text input has focus; esc, ctrl+o
// and ctrl+c close it without quitting; typed keys are text.
func TestSwitcherKeys(t *testing.T) {
	m := newModel(t, Options{}, 120, 30)
	m = drive(t, m, ctrlO)
	if !m.SwitcherOpen() {
		t.Fatal("ctrl+o on the home screen")
	}
	m = drive(t, m, keyMsg("q"), keyMsg("?"), keyMsg("h"))
	if !m.SwitcherOpen() || m.HelpOpen() {
		t.Fatal("q, ? and h must be text in the switcher")
	}
	mustContain(t, m, "query typed", "> q?h", "no connection matches")
	for _, k := range []tea.Msg{keyMsg("esc"), ctrlO, keyMsg("ctrl+c")} {
		m = drive(t, m, ctrlO)
		nm, cmd := m.Update(k)
		m = nm.(Model)
		if m.SwitcherOpen() {
			t.Fatalf("%v did not close the switcher", k)
		}
		if cmd != nil {
			if _, quit := cmd().(tea.QuitMsg); quit {
				t.Fatalf("%v quit", k)
			}
		}
	}
	// From the Query editor, where plain keys are text.
	m = drive(t, openByFilter(t, m, "orders-prod"), keyMsg("2"))
	m = drive(t, m, ctrlO, keyMsg("down"), keyMsg("enter"))
	if m.ActiveWorkspace() == "orders-prod" || m.ActiveWorkspace() == "" {
		t.Fatalf("switching from the editor opened %q", m.ActiveWorkspace())
	}
}

// The type and env match too; name matches rank first; invalid
// connections are not offered.
func TestSwitcherMatches(t *testing.T) {
	m := newModel(t, Options{}, 120, 30)
	names := func(q string) []string {
		mm := drive(t, m, append([]tea.Msg{ctrlO}, typeKeys(q)...)...)
		var out []string
		for _, e := range mm.switcher.matches {
			out = append(out, e.conn.Name)
		}
		return out
	}
	if got := names("redis"); !slices.Equal(got, []string{"redis-local", "cache-prod"}) {
		t.Errorf("redis: %v", got)
	}
	if got := names("prod"); len(got) < 2 || !strings.HasSuffix(got[0], "-prod") {
		t.Errorf("prod: %v", got)
	}
	if got := names("ordpr"); len(got) == 0 || got[0] != "orders-prod" {
		t.Errorf("fuzzy ordpr: %v", got)
	}
	if got := names("zzz"); len(got) != 0 {
		t.Errorf("zzz: %v", got)
	}
}

func TestFuzzy(t *testing.T) {
	cases := []struct {
		q, s string
		ok   bool
	}{
		{"op", "orders-prod", true},
		{"ordersprod", "orders-prod", true},
		{"po", "orders-prod", true}, // p…o: "prod" has p then o
		{"x", "orders-prod", false},
		{"", "anything", true},
	}
	for _, tc := range cases {
		if _, _, ok := fuzzy(tc.q, tc.s); ok != tc.ok {
			t.Errorf("fuzzy(%q, %q) = %v", tc.q, tc.s, ok)
		}
	}
	prefix, _, _ := fuzzy("ord", "orders-prod")
	inner, _, _ := fuzzy("ord", "xx-order")
	if prefix <= inner {
		t.Errorf("a prefix match should score higher: %d vs %d", prefix, inner)
	}
	_, hits, _ := fuzzy("op", "orders-prod")
	if !slices.Equal(hits, []int{0, 7}) {
		t.Errorf("hits %v", hits)
	}
	// Review: positions are those of the drawn name, also where
	// strings.ToLower would change the rune count (İ → i̇).
	if _, hits, _ := fuzzy("x", "İx"); !slices.Equal(hits, []int{1}) {
		t.Errorf("hits after İ: %v", hits)
	}
}

// Review: a connection removed or broken before enter does not hide the
// workspace on screen.
func TestSwitcherTargetGone(t *testing.T) {
	m := openByFilter(t, newModel(t, Options{}, 120, 30), "orders-prod")
	if cmd := m.switchTo("gone-meanwhile"); cmd != nil || m.ActiveWorkspace() != "orders-prod" || !m.Workspace("orders-prod").Visible() {
		t.Fatal("switching to a missing connection hid the current workspace")
	}
}

func TestSwitcherFits(t *testing.T) {
	for _, sz := range [][2]int{{60, 10}, {80, 24}, {99, 30}, {120, 30}, {200, 50}} {
		w, h := sz[0], sz[1]
		m := newModel(t, Options{}, w, h)
		checkFits(t, "home+switcher", drive(t, m, ctrlO), w, h)
		ws := openByFilter(t, m, "orders-prod")
		checkFits(t, "workspace+switcher", drive(t, ws, ctrlO), w, h)
		checkFits(t, "switcher+query", drive(t, ws, append([]tea.Msg{ctrlO}, typeKeys("a very long query that does not match anything at all")...)...), w, h)
	}
}
