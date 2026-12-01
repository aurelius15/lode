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

// maxViewItems caps the items the value view loads; more stay unread.
const maxViewItems = 20_000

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
	group := th.Group.Render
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
	var lines []string
	switch v.Type {
	case redis.TypeString:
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
		fw := 5
		for _, it := range items {
			fw = max(fw, lipgloss.Width(decode.SingleLine(it.Field)))
		}
		fw = min(fw, max(w/2, 8))
		if full {
			fw = min(fw, 40)
		}
		lines = append(lines, group(fit("field", fw)+"  value"))
		for _, it := range items {
			lines = append(lines, fit(decode.SingleLine(it.Field), fw)+"  "+preview(it.Value, w-fw-2))
		}
	case redis.TypeList:
		iw := 5
		if n := len(items); n > 0 {
			iw = max(iw, len(strconv.FormatInt(items[n-1].Index, 10)))
		}
		lines = append(lines, group(components.Align("index", iw, true)+"  value"))
		for _, it := range items {
			lines = append(lines, components.Align(strconv.FormatInt(it.Index, 10), iw, true)+"  "+preview(it.Value, w-iw-2))
		}
	case redis.TypeSet:
		lines = append(lines, group("member"))
		for _, it := range items {
			lines = append(lines, preview([]byte(it.Field), w))
		}
	case redis.TypeZSet:
		sw := 5
		for _, it := range items {
			sw = max(sw, len(formatDouble(it.Score)))
		}
		lines = append(lines, group(components.Align("score", sw, true)+"  member"))
		for _, it := range items {
			lines = append(lines, components.Align(formatDouble(it.Score), sw, true)+"  "+preview([]byte(it.Field), w-sw-2))
		}
	case redis.TypeStream:
		lines = append(lines, streamGroupLines(th, v, w, full)...)
		lines = append(lines, group("ENTRIES (newest first)"))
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
	next  redis.ValuePage
	err   error
	slot  session.Slot

	text  textview.Model
	dirty bool
}

func newValueView(th *theme.Theme, key string, meta *redis.KeyMeta) *valueView {
	return &valueView{theme: th, key: key, meta: meta, dirty: true}
}

// add appends a loaded page.
func (vv *valueView) add(v redis.Value, next redis.ValuePage) {
	if vv.first.Type == "" {
		vv.first = v
	}
	vv.items = append(vv.items, v.Items...)
	vv.next = next
	if len(vv.items) >= maxViewItems {
		vv.next.Done = true
	}
	vv.dirty = true
}

// wantsMore reports whether the next page should load: the view shows
// the last screen of what is loaded.
func (vv *valueView) wantsMore(h int) bool {
	if vv.first.Type == "" || vv.next.Done || vv.slot.Busy || vv.err != nil {
		return false
	}
	n := vv.text.Lines()
	if vv.dirty {
		n = len(vv.items) + 3 // not rendered yet: at least a line per item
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
	if vv.dirty || vv.text.Lines() == 0 {
		top := vv.text.Top()
		var lines []string
		switch {
		case vv.first.Type == "" && vv.err != nil:
			lines = []string{errText(vv.err)}
		case vv.first.Type == "":
			lines = []string{"loading…"}
		default:
			lines = append([]string{valueSummary(vv.first, vv.meta), ""}, valueLines(th, vv.first, vv.items, cw, true)...)
		}
		vv.text.SetText(strings.Join(lines, "\n"))
		vv.text.SetSize(cw, inner)
		vv.text.ScrollTo(top)
		vv.dirty = false
	}
	vv.text.SetSize(cw, inner)
	body := vv.text.View()
	title := decode.SingleLine(vv.key)
	if vv.first.Type != "" && vv.first.Total >= 0 && len(vv.items) > 0 {
		title += fmt.Sprintf(" · %s of %s loaded", commas(int64(len(vv.items))), commas(vv.first.Total))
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
