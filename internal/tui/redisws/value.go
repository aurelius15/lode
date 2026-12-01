package redisws

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/aurelius15/lode/internal/backend/redis"
	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/components/textview"
	"github.com/aurelius15/lode/internal/tui/keys"
	"github.com/aurelius15/lode/internal/tui/session"
	"github.com/aurelius15/lode/internal/tui/theme"
)

// The value view's memory bound: it stops loading pages at maxViewItems
// items or maxViewBytes of item data (fields, values, members, entries),
// whichever comes first; the rest stays unread (the Console reads it).
// Pages are appended, so their cost does not grow with what is loaded;
// what is kept is the items (for y) and their rendered, wrapped lines.
const (
	maxViewItems = 200_000
	maxViewBytes = 32 << 20
)

// itemNoun names a type's items: "fields", "elements", …
func itemNoun(t string, n int64) string {
	one, many := "item", "items"
	switch t {
	case redis.TypeHash:
		one, many = "field", "fields"
	case redis.TypeList:
		one, many = "element", "elements"
	case redis.TypeSet, redis.TypeZSet:
		one, many = "member", "members"
	case redis.TypeStream:
		one, many = "entry", "entries"
	case redis.TypeString, redis.TypeJSON:
		return components.HumanBytes(n)
	}
	return plural(n, one, many)
}

// valueSummary is the first line about a key: "hash · 150 fields · TTL
// 23m · 12 kB" (meta may be nil).
func valueSummary(v redis.Value, m *redis.KeyMeta) string {
	parts := []string{typeText(v.Type)}
	if v.Total >= 0 {
		s := itemNoun(v.Type, v.Total)
		if v.Type == redis.TypeString {
			s += " · " + decode.Detect(v.Bytes).String()
		}
		parts = append(parts, s)
	}
	if m != nil && m.Err == nil && m.Type != "" {
		parts = append(parts, "TTL "+ttlText(m.TTL))
		if m.Size >= 0 {
			parts = append(parts, "mem "+components.HumanBytes(m.Size))
		}
	}
	return strings.Join(parts, " · ")
}

// valueLines renders a value: for the side panel (full false) one line
// per item cut to width w, for the value view (full true) every item in
// full (the view wraps long lines).
func valueLines(th *theme.Theme, v redis.Value, items []redis.Item, w int, full bool) []string {
	l := newItemLayout(v, items, w, full)
	return append(headerLines(th, v, l, w, full), itemLines(th, v, items, l, w, full)...)
}

// itemLayout is the width of an item column: hash fields, list indexes
// or zset scores. The value view fixes it when its first page renders and
// appends later pages with it, so a page costs O(page): list indexes are
// sized for the last index; a longer field of a later page pushes its
// value right and a wider score is shown whole, out of alignment (the
// view never cuts them).
type itemLayout struct{ col int }

func newItemLayout(v redis.Value, items []redis.Item, w int, full bool) itemLayout {
	col := 5
	switch v.Type {
	case redis.TypeHash:
		for _, it := range items {
			col = max(col, lipgloss.Width(decode.SingleLine(it.Field)))
		}
		col = min(col, max(w/2, 8))
		if full {
			col = min(col, 40)
		}
	case redis.TypeList:
		if n := len(items); n > 0 {
			col = max(col, len(strconv.FormatInt(items[n-1].Index, 10)))
		}
		if full && v.Total > 0 {
			// Later pages: up to the last index.
			col = max(col, len(strconv.FormatInt(v.Total-1, 10)))
		}
	case redis.TypeZSet:
		for _, it := range items {
			col = max(col, len(formatDouble(it.Score)))
		}
	}
	return itemLayout{col: col}
}

// headerLines are a value's lines before its items: the whole of a
// string or JSON document, the column header of collections, a stream's
// groups.
func headerLines(th *theme.Theme, v redis.Value, l itemLayout, w int, full bool) []string {
	group := th.Group.Render
	switch v.Type {
	case redis.TypeString:
		var lines []string
		if v.Truncated {
			lines = append(lines, th.Dim.Render(fmt.Sprintf("showing the first %s of %s", components.HumanBytes(int64(len(v.Bytes))), components.HumanBytes(v.Total))))
		}
		return append(lines, decode.Pretty(v.Bytes)...)
	case redis.TypeJSON:
		if p, ok := decode.PrettyJSON(string(v.Bytes)); ok {
			return decode.Lines(p)
		}
		return decode.Lines(string(v.Bytes))
	case redis.TypeHash:
		fit := components.Fit
		if full {
			fit = components.PadRight
		}
		return []string{group(fit("field", l.col) + "  value")}
	case redis.TypeList:
		return []string{group(components.Align("index", l.col, true) + "  value")}
	case redis.TypeSet:
		return []string{group("member")}
	case redis.TypeZSet:
		return []string{group(components.Align("score", l.col, true) + "  member")}
	case redis.TypeStream:
		return append(streamGroupLines(th, v, w, full), group("ENTRIES (newest first)"))
	}
	return nil
}

// itemLines renders items of a collection (strings and JSON have none).
func itemLines(th *theme.Theme, v redis.Value, items []redis.Item, l itemLayout, w int, full bool) []string {
	fit := func(s string, n int) string {
		if full {
			return components.PadRight(s, n)
		}
		return components.Fit(s, n)
	}
	preview := func(b []byte, n int) string {
		if full {
			s, _ := decode.Bytes(b)
			return decode.SingleLine(s)
		}
		s, _ := decode.Preview(b, max(n, 1))
		return s
	}
	lines := make([]string, 0, len(items))
	switch v.Type {
	case redis.TypeHash:
		for _, it := range items {
			lines = append(lines, fit(decode.SingleLine(it.Field), l.col)+"  "+preview(it.Value, w-l.col-2))
		}
	case redis.TypeList:
		for _, it := range items {
			lines = append(lines, components.Align(strconv.FormatInt(it.Index, 10), l.col, true)+"  "+preview(it.Value, w-l.col-2))
		}
	case redis.TypeSet:
		for _, it := range items {
			lines = append(lines, preview([]byte(it.Field), w))
		}
	case redis.TypeZSet:
		for _, it := range items {
			score := formatDouble(it.Score)
			if !full || len(score) <= l.col {
				// The view never cuts a score that is wider than the
				// first page's.
				score = components.Align(score, l.col, true)
			}
			lines = append(lines, score+"  "+preview([]byte(it.Field), w-l.col-2))
		}
	case redis.TypeStream:
		for _, it := range items {
			if full {
				lines = append(lines, th.Accent.Render(decode.SingleLine(it.Field)))
				for i := 0; i+1 < len(it.Entry); i += 2 {
					lines = append(lines, "  "+decode.SingleLine(it.Entry[i])+"  "+preview([]byte(it.Entry[i+1]), 0))
				}
				continue
			}
			var b strings.Builder
			for i := 0; i+1 < len(it.Entry); i += 2 {
				if i > 0 {
					b.WriteByte(' ')
				}
				b.WriteString(it.Entry[i] + "=" + it.Entry[i+1])
			}
			lines = append(lines, decode.SingleLine(it.Field)+"  "+preview([]byte(b.String()), w-len(it.Field)-2))
		}
	}
	return lines
}

func streamGroupLines(th *theme.Theme, v redis.Value, w int, full bool) []string {
	switch {
	case v.GroupsErr != nil:
		return []string{th.Group.Render("GROUPS"), th.Error.Render(components.Fit("cannot read groups: "+errText(v.GroupsErr), max(w, 20)))}
	case len(v.Groups) == 0:
		return []string{th.Group.Render("GROUPS") + th.Dim.Render(" none")}
	}
	rows := [][]string{{"group", "consumers", "pending", "lag"}}
	if full {
		rows[0] = append(rows[0], "last delivered")
	}
	for _, g := range v.Groups {
		lag := components.Unknown
		if g.Lag >= 0 {
			lag = commas(g.Lag)
		}
		r := []string{decode.SingleLine(g.Name), commas(g.Consumers), commas(g.Pending), lag}
		if full {
			r = append(r, decode.SingleLine(g.LastDelivered))
		}
		rows = append(rows, r)
	}
	widths := make([]int, len(rows[0]))
	for _, r := range rows {
		for i, c := range r {
			widths[i] = max(widths[i], lipgloss.Width(c))
		}
	}
	out := []string{th.Group.Render("GROUPS")}
	for i, r := range rows {
		var b strings.Builder
		for j, c := range r {
			if j > 0 {
				b.WriteString("  ")
			}
			b.WriteString(components.Align(c, widths[j], j > 0 && j < 4))
		}
		line := b.String()
		if i == 0 {
			line = th.Dim.Render(line)
		}
		out = append(out, line)
	}
	return out
}

// valueText is what `y` copies of a value: a string's text (binary as
// 0x… hex), a JSON document, or the loaded items as shown.
func valueText(th *theme.Theme, v redis.Value, items []redis.Item) (string, bool) {
	switch v.Type {
	case redis.TypeString:
		return decode.Copyable(v.Bytes)
	case redis.TypeJSON:
		return string(v.Bytes), true
	}
	lines := valueLines(th, v, items, 0, true)
	if len(lines) <= 1 {
		return "", false
	}
	// The lines are styled for the screen; the clipboard gets plain text.
	return ansi.Strip(strings.Join(lines[1:], "\n")), true
}

// valueView is the full-screen value of a key (SPEC §6.5 `enter`): pages
// load as the view nears the end of what is loaded.
type valueView struct {
	theme *theme.Theme
	key   string
	meta  *redis.KeyMeta

	first redis.Value
	items []redis.Item
	bytes int64 // item data loaded (see maxViewBytes)
	next  redis.ValuePage
	// capped is set when loading stopped at the memory bound.
	capped bool
	err    error
	slot   session.Slot

	text textview.Model
	// layout is fixed when the first page renders; later pages append
	// their lines (rendered counts the items in text).
	layout   itemLayout
	rendered int
	// dirty asks for the whole text to be rendered again (first page,
	// error).
	dirty bool
}

func newValueView(th *theme.Theme, key string, meta *redis.KeyMeta) *valueView {
	return &valueView{theme: th, key: key, meta: meta, dirty: true}
}

// add appends a loaded page.
func (vv *valueView) add(v redis.Value, next redis.ValuePage) {
	if vv.first.Type == "" {
		vv.first = v
		vv.dirty = true
	}
	vv.items = append(vv.items, v.Items...)
	for _, it := range v.Items {
		vv.bytes += itemBytes(it)
	}
	vv.next = next
	if !next.Done && (len(vv.items) >= maxViewItems || vv.bytes >= maxViewBytes) {
		vv.next.Done, vv.capped = true, true
	}
}

// itemBytes is an item's data size for the memory bound.
func itemBytes(it redis.Item) int64 {
	n := int64(len(it.Field) + len(it.Value))
	for _, s := range it.Entry {
		n += int64(len(s))
	}
	return n
}

// wantsMore reports whether the next page should load: the view shows
// the last screen of what is loaded.
func (vv *valueView) wantsMore(h int) bool {
	if vv.first.Type == "" || vv.next.Done || vv.slot.Busy || vv.err != nil {
		return false
	}
	n := vv.text.Lines()
	switch {
	case vv.dirty:
		n = len(vv.items) + 3 // not rendered yet: at least a line per item
	case vv.rendered < len(vv.items):
		n += len(vv.items) - vv.rendered
	}
	return vv.text.Top()+2*h >= n
}

// key handles a key; it reports whether the view used it.
func (vv *valueView) handle(msg tea.Msg) bool {
	if k, ok := msg.(tea.KeyMsg); ok && key.Matches(k, keys.Esc) {
		return false
	}
	return vv.text.Update(msg)
}

func (vv *valueView) render(w, h int) string {
	th := vv.theme
	inner := h - 2
	cw := components.ContentWidth(w - 2)
	switch {
	case vv.dirty || vv.text.Lines() == 0:
		top := vv.text.Top()
		var lines []string
		switch {
		case vv.first.Type == "" && vv.err != nil:
			lines = []string{errText(vv.err)}
		case vv.first.Type == "":
			lines = []string{"loading…"}
		default:
			vv.layout = newItemLayout(vv.first, vv.items, cw, true)
			lines = append([]string{valueSummary(vv.first, vv.meta), ""}, headerLines(th, vv.first, vv.layout, cw, true)...)
			lines = append(lines, itemLines(th, vv.first, vv.items, vv.layout, cw, true)...)
			vv.rendered = len(vv.items)
		}
		vv.text.SetText(strings.Join(lines, "\n"))
		vv.text.SetSize(cw, inner)
		vv.text.ScrollTo(top)
		vv.dirty = false
	case vv.rendered < len(vv.items):
		// A further page: render and wrap only its items.
		vv.text.SetSize(cw, inner)
		vv.text.Append(strings.Join(itemLines(th, vv.first, vv.items[vv.rendered:], vv.layout, cw, true), "\n"))
		vv.rendered = len(vv.items)
	}
	vv.text.SetSize(cw, inner)
	body := vv.text.View()
	title := decode.SingleLine(vv.key)
	if vv.first.Type != "" && vv.first.Total >= 0 && len(vv.items) > 0 {
		title += fmt.Sprintf(" · %s of %s loaded", commas(int64(len(vv.items))), commas(vv.first.Total))
	}
	if vv.capped {
		title += " · limit"
	}
	if n := vv.text.Lines(); n > inner {
		title += fmt.Sprintf(" · lines %d–%d of %d", vv.text.Top()+1, min(vv.text.Top()+inner, n), n)
	}
	lines := append([]string(nil), body...)
	switch {
	case vv.slot.Busy && len(lines) < inner:
		lines = append(lines, th.Dim.Render("loading more…"))
	case vv.err != nil && vv.first.Type != "":
		lines = append(lines, th.Error.Render("cannot load more: "+errText(vv.err)))
	case vv.capped && len(lines) < inner:
		lines = append(lines, th.Dim.Render(fmt.Sprintf("stopped at %s items (%s): the Console reads the rest",
			commas(int64(len(vv.items))), components.HumanBytes(vv.bytes))))
	}
	return components.Frame(th, h, components.Pane{Title: title, Lines: lines, Width: w - 2})
}

// textPage is a read-only full-screen text (a console reply).
type textPage struct {
	title string
	copy  string
	text  textview.Model
}

func newTextPage(title string, lines []string, copyText string) *textPage {
	p := &textPage{title: title, copy: copyText}
	p.text.SetText(strings.Join(lines, "\n"))
	return p
}

func (p *textPage) render(th *theme.Theme, w, h int) string {
	p.text.SetSize(components.ContentWidth(w-2), h-2)
	title := p.title
	if n := p.text.Lines(); n > h-2 {
		title += fmt.Sprintf(" · lines %d–%d of %d", p.text.Top()+1, min(p.text.Top()+h-2, n), n)
	}
	return components.Frame(th, h, components.Pane{Title: title, Lines: p.text.View(), Width: w - 2})
}
