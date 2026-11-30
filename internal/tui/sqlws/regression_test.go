package sqlws

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/aurelius15/lode/internal/backend/sqldb"
	"github.com/aurelius15/lode/internal/config"
)

// The record view must not open over a page that is about to change.
func TestRecordViewRefusedWhileLoading(t *testing.T) {
	h := newHarness(t, config.TypePostgres)
	h.selectTable("orders")
	h.keys("enter")
	h.fake.SetDelay(time.Hour)
	cmd, _ := h.tab.Key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")})
	h.tab.Key(tea.KeyMsg{Type: tea.KeyEnter})
	if len(h.tab.stack) != 1 || !strings.Contains(h.status(), "loading page 2") {
		t.Fatalf("stack %d status %q", len(h.tab.stack), h.status())
	}
	h.tab.Cancel()
	h.run(cmd)
}

// The record view keeps its own page: a later page load cannot pull the
// rows out from under it.
func TestRecordViewSnapshot(t *testing.T) {
	h := newHarness(t, config.TypePostgres)
	h.selectTable("orders")
	h.keys("enter", "G", "enter")
	data := h.tab.stack[0].(*dataView)
	rec := h.tab.stack[1].(*recordView)
	_, gen := data.req.Start()
	data.onPage(pageMsg{v: data, gen: gen, depth: len(data.pages) + 1, rs: &sqldb.ResultSet{Fields: data.rs.Fields, Rows: data.rs.Rows[:5]}})
	h.keys("left", "y")
	if rec.row != 98 || len(h.copied) != 1 || h.copied[0] != "99" {
		t.Fatalf("row %d copied %v", rec.row, h.copied)
	}
}

// A field taller than the screen scrolls line by line before ↓ moves on.
func TestRecordViewScrollsTallField(t *testing.T) {
	h := newHarness(t, config.TypePostgres)
	h.selectTable("users")
	h.keys("enter", "enter")                                        // id of user 1
	view := func() string { return ansi.Strip(h.tab.View(120, 6)) } // 4 lines
	view()
	h.keys("j", "j", "j") // profile: 9 lines of JSON
	v := view()
	if !strings.Contains(v, "▸ profile") {
		t.Fatalf("profile not selected:\n%s", v)
	}
	// profile spans lines 3–10; the view shows 4 lines from line 3.
	for range 4 {
		h.keys("j")
		view()
	}
	rec := h.tab.stack[1].(*recordView)
	if rec.field != 3 || rec.top != 7 || !strings.Contains(view(), "]") {
		t.Fatalf("field %d top %d, view:\n%s", rec.field, rec.top, view())
	}
	h.keys("j")
	view()
	if rec.field != 4 {
		t.Fatalf("after the end of profile ↓ should reach avatar, field %d", rec.field)
	}
	h.keys("k")
	view()
	if rec.field != 3 {
		t.Fatalf("↑ back into profile, field %d", rec.field)
	}
	h.keys("pgdown")
	view()
	if rec.top != 6 {
		t.Fatalf("pgdown: top %d", rec.top)
	}
}

// Details dropped while the tab was hidden are loaded when it shows again.
func TestDescribeAfterHiddenTick(t *testing.T) {
	h := newHarness(t, config.TypePostgres)
	h.selectTable("orders")
	h.tab.details = map[string]detail{}
	h.tab.Deactivate()
	h.run(h.tab.Update(describeTick{seq: h.tab.descSeq})) // fires while hidden: nothing
	if _, ok := h.tab.details[h.tab.list.SelectedKey()]; ok {
		t.Fatal("described while hidden")
	}
	h.run(h.tab.Activate())
	if _, ok := h.tab.details[h.tab.list.SelectedKey()]; !ok {
		t.Fatal("details not loaded after showing the tab again")
	}
}

// Tables without columns (legal in Postgres) must not crash.
func TestZeroColumnTable(t *testing.T) {
	h := newHarness(t, config.TypePostgres)
	h.selectTable("orders")
	h.keys("enter")
	data := h.tab.stack[0].(*dataView)
	_, gen := data.req.Start()
	data.onPage(pageMsg{v: data, gen: gen, rs: &sqldb.ResultSet{Rows: [][]any{{}, {}}}})
	h.keys("enter", "y", "right")
	if len(h.tab.stack) != 1 || len(h.copied) != 0 {
		t.Fatalf("stack %d copied %v", len(h.tab.stack), h.copied)
	}
	_ = h.view()
}

// An `a` reload interrupted by leaving the tab resumes with namespaces.
func TestInterruptedNamespaceReloadResumes(t *testing.T) {
	h := newHarness(t, config.TypePostgres)
	h.fake.SetDelay(time.Hour)
	cmd, _ := h.tab.Key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	h.tab.Deactivate()
	h.run(cmd)
	h.fake.SetDelay(0)
	h.run(h.tab.Activate())
	if len(h.tab.namespaces) != 4 {
		t.Fatalf("namespaces after resume: %v", h.tab.namespaces)
	}
}

// A describe started before `r` cannot fill the cache after it.
func TestRefreshDropsRunningDescribe(t *testing.T) {
	h := newHarness(t, config.TypePostgres)
	h.selectTable("orders")
	k := h.tab.list.SelectedKey()
	delete(h.tab.details, k)
	h.fake.SetDelay(time.Hour)
	describe := h.tab.Update(describeTick{seq: h.tab.descSeq})
	refresh, _ := h.tab.Key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	h.run(describe) // cancelled by r, dropped
	if d, ok := h.tab.details[k]; ok {
		t.Fatalf("stale describe result cached: %+v", d)
	}
	h.tab.Cancel()
	h.run(refresh)
	h.fake.SetDelay(0)
	h.keys("r")
	if d, ok := h.tab.details[k]; !ok || d.err != nil {
		t.Fatalf("details after refresh: %+v", d)
	}
}

// ctrl+c during a first load leaves a clear state, and cancels side-panel
// loads too.
func TestCancelledStates(t *testing.T) {
	h := newHarness(t, config.TypePostgres)
	h.selectTable("orders")
	h.fake.SetDelay(time.Hour)
	cmd, _ := h.tab.Key(tea.KeyMsg{Type: tea.KeyEnter})
	if !h.tab.Cancel() {
		t.Fatal("nothing cancelled")
	}
	h.run(cmd)
	h.keys("x") // clears the note
	mustContain(t, h.view(), "cancelled — r retries")
	h.keys("esc")
	k := h.tab.list.SelectedKey()
	delete(h.tab.details, k)
	describe := h.tab.Update(describeTick{seq: h.tab.descSeq})
	if !h.tab.Cancel() {
		t.Fatal("ctrl+c should cancel the side panel's load")
	}
	h.run(describe)
	if d := h.tab.details[k]; !errors.Is(d.err, errCancelled) {
		t.Fatalf("details = %+v", d)
	}
	mustContain(t, h.view(), "cancelled — r retries")
}
