package components

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/aurelius15/lode/internal/tui/theme"
)

// Hint is a key and what it does.
type Hint struct {
	Key  string
	Desc string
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

// HelpBox renders the help overlay content.
func HelpBox(t *theme.Theme, title string, sections []HelpSection, maxWidth int) string {
	keyW := 0
	for _, s := range sections {
		for _, k := range s.Keys {
			keyW = max(keyW, lipgloss.Width(k.Key))
		}
	}
	var lines []string
	lines = append(lines, t.Title.Render(title), "")
	for i, s := range sections {
		if i > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, t.Group.Render(strings.ToUpper(s.Title)))
		for _, k := range s.Keys {
			lines = append(lines, t.Key.Render(PadRight(k.Key, keyW))+"  "+t.Text.Render(k.Desc))
		}
	}
	lines = append(lines, "", t.Dim.Render("esc or ? to close"))
	body := strings.Join(lines, "\n")
	box := t.HelpBox.Render(body)
	if maxWidth > 0 && lipgloss.Width(box) > maxWidth {
		box = t.HelpBox.Width(max(maxWidth-2, 10)).Render(body)
	}
	return box
}
