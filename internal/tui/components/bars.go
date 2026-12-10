package components

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/aurelius15/lode/internal/tui/theme"
)

// Hint is a key and what it does.
type Hint struct {
	Key  string
	Desc string
}

// HintFor turns a key binding into a Hint, so a binding, the status bar and
// every help overlay that shows it cannot drift apart.
func HintFor(b key.Binding) Hint {
	h := b.Help()
	return Hint{Key: h.Key, Desc: h.Desc}
}

// Hints renders hints as "enter open · c check".
func Hints(t *theme.Theme, hs []Hint) string {
	parts := make([]string, 0, len(hs))
	for _, h := range hs {
		parts = append(parts, t.Key.Render(h.Key)+" "+t.Dim.Render(h.Desc))
	}
	return strings.Join(parts, t.Dim.Render(" · "))
}

// Bar renders one full-width line with left and right parts in style st.
// The right part wins when space is short; the left part is truncated.
func Bar(st lipgloss.Style, width int, left, right string) string {
	if width <= 0 {
		return ""
	}
	lw, rw := lipgloss.Width(left), lipgloss.Width(right)
	if rw > width {
		right = ansi.Truncate(right, width, "…")
		rw = lipgloss.Width(right)
	}
	if lw+rw+1 > width {
		left = ansi.Truncate(left, max(width-rw-1, 0), "…")
		lw = lipgloss.Width(left)
	}
	gap := max(width-lw-rw, 0)
	return st.Width(width).MaxWidth(width).Render(left + strings.Repeat(" ", gap) + right)
}

// Zone is a horizontal range [Start, End) of cells, used for mouse hit
// testing.
type Zone struct {
	Start, End int
}

// Contains reports whether x is inside the zone.
func (z Zone) Contains(x int) bool { return x >= z.Start && x < z.End }

// Tabs renders "1 Tables  2 Query  3 Activity  4 Info " and returns the
// cell range of each tab relative to the start of the string.
func Tabs(t *theme.Theme, base lipgloss.Style, names []string, active int) (string, []Zone) {
	var b strings.Builder
	zones := make([]Zone, 0, len(names))
	pos := 0
	for i, n := range names {
		if i > 0 {
			b.WriteString(base.Render("  "))
			pos += 2
		}
		label := string(rune('1'+i)) + " " + n
		st := base.Inherit(t.TabIdle)
		if i == active {
			st = base.Inherit(t.TabActive)
		}
		b.WriteString(st.Render(label))
		w := lipgloss.Width(label)
		zones = append(zones, Zone{Start: pos, End: pos + w})
		pos += w
	}
	b.WriteString(base.Render(" "))
	return b.String(), zones
}

// HelpSection is a titled group of key hints for the help overlay.
type HelpSection struct {
	Title string
	Keys  []Hint
}

// Help box layout: border (2 rows) plus title and footer with their blank
// lines; columns are separated by helpGap cells; padding is 2 cells on
// each side inside the border.
const (
	helpChromeRows = 6
	helpChromeCols = 6
	helpGap        = 4
	helpMaxCols    = 3
)

// helpBlock is one section rendered as plain lines with its widths.
type helpBlock struct {
	title string
	keys  []Hint
	keyW  int // widest key
	descW int // widest description
}

func (b helpBlock) height() int { return 1 + len(b.keys) }

// helpLayout is a split of the sections into contiguous columns.
type helpLayout struct {
	cols   [][]helpBlock
	height int // content rows
	width  int // content cells
}

func layoutHelp(blocks []helpBlock, groups []int) helpLayout {
	var l helpLayout
	start := 0
	for i, n := range groups {
		col := blocks[start : start+n]
		start += n
		h, kw, dw := 0, 0, 0
		for j, b := range col {
			if j > 0 {
				h++ // blank line between sections
			}
			h += b.height()
			kw, dw = max(kw, b.keyW), max(dw, b.descW, lipgloss.Width(b.title))
		}
		w := kw + 2 + dw
		if kw == 0 {
			w = dw
		}
		if i > 0 {
			l.width += helpGap
		}
		l.width += w
		l.height = max(l.height, h)
		l.cols = append(l.cols, col)
	}
	return l
}

// compositions returns every split of n items into k non-empty contiguous
// groups.
func compositions(n, k int) [][]int {
	if k == 1 {
		return [][]int{{n}}
	}
	var out [][]int
	for first := 1; first <= n-k+1; first++ {
		for _, rest := range compositions(n-first, k-1) {
			out = append(out, append([]int{first}, rest...))
		}
	}
	return out
}

// chooseHelpLayout picks the layout: one column when it fits, otherwise
// the lowest split into columns that fits the width (fewer columns win
// ties). When nothing fits the height the box scrolls.
func chooseHelpLayout(blocks []helpBlock, maxW, maxH int) helpLayout {
	one := layoutHelp(blocks, []int{len(blocks)})
	if one.height <= maxH && one.width <= maxW || len(blocks) < 2 {
		return one
	}
	best := one
	for k := 2; k <= min(helpMaxCols, len(blocks)); k++ {
		for _, g := range compositions(len(blocks), k) {
			l := layoutHelp(blocks, g)
			if l.width <= maxW && l.height < best.height {
				best = l
			}
		}
	}
	return best
}

// render returns the content rows of the layout, columns side by side.
func (l helpLayout) render(t *theme.Theme) []string {
	var cols [][]string
	var widths []int
	for _, col := range l.cols {
		kw, dw := 0, 0
		for _, b := range col {
			kw, dw = max(kw, b.keyW), max(dw, b.descW, lipgloss.Width(b.title))
		}
		var lines []string
		for j, b := range col {
			if j > 0 {
				lines = append(lines, "")
			}
			lines = append(lines, t.Group.Render(strings.ToUpper(b.title)))
			for _, k := range b.keys {
				lines = append(lines, t.Key.Render(PadRight(k.Key, kw))+"  "+t.Text.Render(k.Desc))
			}
		}
		cols = append(cols, lines)
		widths = append(widths, kw+2+dw)
	}
	rows := make([]string, l.height)
	for r := range rows {
		var b strings.Builder
		for i, col := range cols {
			if i > 0 {
				b.WriteString(strings.Repeat(" ", helpGap))
			}
			cell := ""
			if r < len(col) {
				cell = col[r]
			}
			if i < len(cols)-1 {
				cell = PadRight(cell, widths[i])
			}
			b.WriteString(cell)
		}
		rows[r] = b.String()
	}
	return rows
}

// HelpBox renders the help overlay so that it fits maxWidth × maxHeight
// cells: sections are laid out in columns when one column is too tall,
// and the content scrolls when even that does not fit. scroll is the
// first content row shown; it is clamped, and the largest useful value is
// returned so the caller can clamp its own state.
func HelpBox(t *theme.Theme, title string, sections []HelpSection, maxWidth, maxHeight, scroll int) (string, int) {
	blocks := make([]helpBlock, 0, len(sections))
	for _, s := range sections {
		b := helpBlock{title: s.Title, keys: s.Keys}
		for _, k := range s.Keys {
			b.keyW = max(b.keyW, lipgloss.Width(k.Key))
			b.descW = max(b.descW, lipgloss.Width(k.Desc))
		}
		blocks = append(blocks, b)
	}
	inner := max(maxWidth-helpChromeCols, 10)
	avail := max(maxHeight-helpChromeRows, 1)
	if maxHeight <= 0 {
		avail = 1 << 30
	}
	l := chooseHelpLayout(blocks, inner, avail)
	rows := l.render(t)
	maxScroll := max(len(rows)-avail, 0)
	scroll = min(max(scroll, 0), maxScroll)
	footer := "esc or ? to close"
	if maxScroll > 0 {
		rows = rows[scroll : scroll+avail]
		footer = fmt.Sprintf("↑↓ scroll (%d–%d of %d) · %s", scroll+1, scroll+avail, l.height, footer)
	}
	w := min(max(l.width, lipgloss.Width(title), lipgloss.Width(footer)), inner)
	lines := make([]string, 0, len(rows)+4)
	lines = append(lines, Fit(t.Title.Render(title), w), "")
	for _, r := range rows {
		lines = append(lines, Fit(r, w))
	}
	lines = append(lines, "", Fit(t.Dim.Render(footer), w))
	return t.HelpBox.Render(strings.Join(lines, "\n")), maxScroll
}
