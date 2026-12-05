package sqlws

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"github.com/aurelius15/lode/internal/backend/sqldb"
	"github.com/aurelius15/lode/internal/config"
)

// openOrdersData opens the Data view of public.orders and moves to the
// column with index col (id, user_id, status, total, created_at, meta).
func openOrdersData(t *testing.T, col int) (*harness, *dataView) {
	t.Helper()
	h := newHarness(t, config.TypePostgres)
	h.selectTable("orders")
	h.keys("enter")
	for range col {
		h.keys("right")
	}
	return h, h.tab.stack[0].(*dataView)
}

// column returns the values of one column of the page on screen.
func column(v *dataView, col int) []any {
	out := make([]any, len(v.rs.Rows))
	for i, r := range v.rs.Rows {
		out[i] = r[col]
	}
	return out
}

func int64s(vals []any) []int64 {
	out := make([]int64, len(vals))
	for i, v := range vals {
		out[i] = v.(int64)
	}
	return out
}

func TestOrderByIndexedColumn(t *testing.T) {
	h, v := openOrdersData(t, 1) // user_id: orders_user_id_idx
	h.keys("o")
	if h.tab.Capturing() {
		t.Fatal("an index serves the order: no warning expected")
	}
	mustContain(t, h.view(), "public.orders · rows 1–100 of ≈1.2M · page 1 · ordered by user_id ▲",
		"OFFSET paging", "user_id ▲")
	ids := int64s(column(v, 1))
	if !slices.IsSorted(ids) {
		t.Fatalf("user_id not ascending: %v", ids)
	}
	if _, col := v.grid.Cursor(); col != 1 {
		t.Fatalf("selected column %d, want the ordered one", col)
	}
	last := ids[len(ids)-1]
	h.keys("n")
	mustContain(t, h.view(), "rows 101–200", "page 2 · ordered by user_id ▲")
	if next := int64s(column(v, 1)); next[0] < last || !slices.IsSorted(next) {
		t.Fatalf("page 2 does not continue the order: %d after %d", next[0], last)
	}
	// The same key again: back to the default order, page 1.
	h.keys("o")
	view := h.view()
	mustContain(t, view, "rows 1–100", "page 1")
	if strings.Contains(view, "ordered by") || strings.Contains(view, "▲") {
		t.Fatalf("default order expected:\n%s", view)
	}
	if got := int64s(column(v, 0)); got[0] != 1 || got[99] != 100 {
		t.Fatalf("default order ids %d…%d", got[0], got[99])
	}
	h.keys("O")
	mustContain(t, h.view(), "ordered by user_id ▼")
	if n := h.fake.Calls("OrderIndex"); n != 1 {
		t.Fatalf("index checks = %d, want 1 (cached per column)", n)
	}
}

func TestOrderByPrimaryKeyDescending(t *testing.T) {
	h, v := openOrdersData(t, 0)
	h.keys("O")
	view := h.view()
	mustContain(t, view, "ordered by id ▼", "id ▼")
	if strings.Contains(view, "OFFSET") {
		t.Fatalf("an order by the primary key keeps keyset paging:\n%s", view)
	}
	if got := int64s(column(v, 0)); got[0] != 250 || got[99] != 151 {
		t.Fatalf("ids %d…%d, want 250…151", got[0], got[99])
	}
	if !v.next.Keyset() || !v.next.Order.Desc {
		t.Fatalf("next cursor %+v", v.next)
	}
	h.keys("n", "n")
	mustContain(t, h.view(), "rows 201–250", "page 3")
	if got := int64s(column(v, 0)); got[0] != 50 || got[49] != 1 {
		t.Fatalf("last page ids %d…%d", got[0], got[49])
	}
	h.keys("N")
	if got := int64s(column(v, 0)); got[0] != 150 {
		t.Fatalf("previous page starts at id %d", got[0])
	}
}

func TestOrderWithoutIndexAsksFirst(t *testing.T) {
	h, v := openOrdersData(t, 4) // created_at: no index starts with it
	pages := h.fake.Calls("Page")
	h.keys("O")
	if !h.tab.Capturing() {
		t.Fatal("the warning should take every key")
	}
	mustContain(t, h.view(), "Order public.orders by created_at descending?",
		"No index of public.orders serves an order by created_at, so the",
		"server reads all ≈1.2M rows and sorts them for every page, which",
		"Each page times out after 1s; ctrl+c cancels it.", "y order anyway", "n/esc cancel")
	if h.fake.Calls("Page") != pages {
		t.Fatal("nothing may run before the user confirms")
	}
	if hints := h.tab.Hints(); len(hints) != 0 {
		t.Fatalf("hints while the dialog is open: %v", hints)
	}
	h.keys("q", "1", "enter") // ignored by the dialog
	if !h.tab.Capturing() || h.fake.Calls("Page") != pages {
		t.Fatal("stray keys must not confirm or close the warning")
	}
	h.keys("esc")
	if h.tab.Capturing() || len(h.tab.stack) != 1 || h.home {
		t.Fatal("esc closes the warning and stays in the data view")
	}
	if h.status() != "order unchanged" || strings.Contains(h.view(), "ordered by") {
		t.Fatalf("status %q", h.status())
	}
	h.keys("O", "n")
	if h.tab.Capturing() || h.status() != "order unchanged" {
		t.Fatal("n cancels")
	}
	h.keys("O")
	if n := h.fake.Calls("OrderIndex"); n != 1 {
		t.Fatalf("index checks = %d, want 1", n)
	}
	h.keys("y")
	mustContain(t, h.view(), "ordered by created_at ▼", "OFFSET paging", "2026-02-03 22:50:00+00:00")
	times := column(v, 4)
	for i := 1; i < len(times); i++ {
		if times[i].(time.Time).After(times[i-1].(time.Time)) {
			t.Fatalf("created_at not descending at row %d", i)
		}
	}
	// Paging in an order the user accepted asks no more.
	h.keys("n")
	if h.tab.Capturing() {
		t.Fatal("paging must not warn again")
	}
	mustContain(t, h.view(), "rows 101–200", "ordered by created_at ▼")
}

func TestOrderSmallTableWithoutIndex(t *testing.T) {
	h := newHarness(t, config.TypePostgres)
	h.selectTable("users") // ≈120 rows
	h.keys("enter", "right", "O")
	if h.tab.Capturing() {
		t.Fatal("a small table orders without asking")
	}
	mustContain(t, h.view(), "ordered by email ▼", "user99@example.com")
}

func TestOrderIndexCheckFails(t *testing.T) {
	h, _ := openOrdersData(t, 1)
	h.fake.SetErr(errors.New("permission denied for table pg_index\nDETAIL: more"))
	h.keys("o")
	h.fake.SetErr(nil)
	mustContain(t, h.view(), "Could not check the indexes of public.orders (permission denied",
		"for table pg_index). Without an index on user_id the server")
	h.keys("y")
	mustContain(t, h.view(), "ordered by user_id ▲")
	// A failed check is not cached: the next order by user_id checks again
	// and needs no warning.
	h.keys("o", "o")
	if h.tab.Capturing() || h.fake.Calls("OrderIndex") != 2 {
		t.Fatalf("capturing %v, checks %d", h.tab.Capturing(), h.fake.Calls("OrderIndex"))
	}
}

func TestOrderCtrlC(t *testing.T) {
	h, v := openOrdersData(t, 4)
	h.keys("o")
	if !h.tab.Cancel() || h.tab.Capturing() || h.status() != "order unchanged" {
		t.Fatal("ctrl+c closes the warning")
	}
	// A slow index check: paging waits for it, ctrl+c stops it.
	pages := h.fake.Calls("Page")
	h.fake.SetDelay(time.Hour)
	v.indexes = map[string]string{}
	cmd, _ := h.tab.Key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("o")})
	if !strings.Contains(h.status(), "checking the indexes of public.orders for created_at…") {
		t.Fatalf("status = %q", h.status())
	}
	h.keys("n")
	if h.fake.Calls("Page") != pages {
		t.Fatal("paging during the check must wait")
	}
	if !h.tab.Cancel() {
		t.Fatal("ctrl+c stops the check")
	}
	h.run(cmd) // context.Canceled, dropped
	if h.tab.Capturing() || h.status() != "order unchanged" || len(h.tab.stack) != 1 {
		t.Fatalf("status %q", h.status())
	}
	if h.tab.Cancel() {
		t.Fatal("nothing left to cancel")
	}
}

func TestOrderToggleDuringCheckDropsIt(t *testing.T) {
	h, _ := openOrdersData(t, 4)
	h.fake.SetDelay(time.Hour)
	cmd, _ := h.tab.Key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("o")})
	h.keys("o") // the same order again: back to the order on screen
	h.run(cmd)
	if h.tab.Capturing() || h.tab.busy() {
		t.Fatal("the check should be dropped")
	}
	h.fake.SetDelay(0)
	if strings.Contains(h.view(), "ordered by") {
		t.Fatal("order changed")
	}
}

func TestOrderCheckResumesAfterTabSwitch(t *testing.T) {
	h, _ := openOrdersData(t, 4)
	h.fake.SetDelay(time.Hour)
	cmd, _ := h.tab.Key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("O")})
	h.tab.Deactivate()
	h.run(cmd)
	h.fake.SetDelay(0)
	h.run(h.tab.Activate())
	if !h.tab.Capturing() {
		t.Fatal("the resumed check should end in the warning")
	}
	mustContain(t, h.view(), "Order public.orders by created_at descending?")
}

func TestOrderHeaderClick(t *testing.T) {
	h, v := openOrdersData(t, 0)
	h.view() // renders the header zones
	click := func(col int) {
		t.Helper()
		for x := range 120 {
			if v.grid.ColumnAt(x) == col {
				// The grid sits inside the frame: one border row, two
				// columns of border and padding.
				h.run(h.tab.Update(tea.MouseMsg{X: x + 2, Y: 1, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft}))
				h.view()
				return
			}
		}
		t.Fatalf("column %d not on screen", col)
	}
	click(0)
	mustContain(t, h.view(), "ordered by id ▲")
	click(0)
	mustContain(t, h.view(), "ordered by id ▼")
	click(0)
	if strings.Contains(h.view(), "ordered by") {
		t.Fatal("third click: default order")
	}
	click(1) // another column's header selects it
	if _, col := v.grid.Cursor(); col != 1 || strings.Contains(h.view(), "ordered by") {
		t.Fatalf("selected column %d", col)
	}
	click(1)
	mustContain(t, h.view(), "ordered by user_id ▲")
}

func TestOrderWarning(t *testing.T) {
	tb := sqldb.Table{Namespace: "public", Name: "orders", Kind: sqldb.KindTable, Rows: 1_200_000}
	if w := orderWarning(tb, "id", "orders_pkey", nil, time.Second); w != nil {
		t.Fatalf("index: %v", w)
	}
	small := tb
	small.Rows = SmallTableRows
	if w := orderWarning(small, "note", "", nil, time.Second); w != nil {
		t.Fatalf("small table: %v", w)
	}
	cases := []struct {
		tb   sqldb.Table
		err  error
		want []string
	}{
		{tb, nil, []string{"No index of public.orders serves an order by note", "reads all ≈1.2M rows"}},
		{sqldb.Table{Namespace: "public", Name: "fresh", Kind: sqldb.KindTable, Rows: -1}, nil,
			[]string{"No index of public.fresh serves an order by note", "reads every row"}},
		{sqldb.Table{Namespace: "public", Name: "v", Kind: sqldb.KindView, Rows: -1}, nil,
			[]string{"public.v is a view: lode cannot tell whether an index serves this order", "may read every row"}},
		{sqldb.Table{Namespace: "public", Name: "f", Kind: sqldb.KindForeign, Rows: -1}, nil,
			[]string{"public.f is a foreign table"}},
		{small, errors.New("timeout"), []string{"Could not check the indexes of public.orders (timeout)", "all ≈10K rows"}},
	}
	for _, c := range cases {
		w := orderWarning(c.tb, "note", "", c.err, 5*time.Second)
		text := strings.Join(w, " ")
		for _, want := range c.want {
			if !strings.Contains(text, want) {
				t.Errorf("%s: missing %q in %q", c.tb.Name, want, text)
			}
		}
		if !strings.HasSuffix(text, "Each page times out after 5s; ctrl+c cancels it.") {
			t.Errorf("%s: %q", c.tb.Name, text)
		}
		for _, l := range w {
			if ansi.StringWidth(l) > orderWrap {
				t.Errorf("line wider than %d: %q", orderWrap, l)
			}
		}
	}
}

func TestOrderWarningFits(t *testing.T) {
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(termenv.Ascii)
	h, _ := openOrdersData(t, 4)
	h.keys("o")
	for _, sz := range [][2]int{{60, 8}, {80, 22}, {99, 28}, {200, 48}} {
		lines := strings.Split(h.tab.View(sz[0], sz[1]), "\n")
		if len(lines) != sz[1] {
			t.Errorf("%v: %d lines", sz, len(lines))
		}
		for i, l := range lines {
			if w := ansi.StringWidth(l); w != sz[0] {
				t.Errorf("%v: line %d is %d wide: %q", sz, i, w, ansi.Strip(l))
			}
		}
	}
	// On 80 columns the whole warning shows, uncut.
	view := ansi.Strip(h.tab.View(80, 24))
	mustContain(t, view, "slow and loads the server.", "y order anyway · n/esc cancel")
}
