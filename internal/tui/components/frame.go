// Package components holds reusable TUI pieces: the split frame, header,
// status bar, hints, help overlay and text helpers.
package components

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/aurelius15/lode/internal/tui/theme"
)

// Pane is one column of a Frame.
type Pane struct {
	// Title is drawn in the top border.
	Title string
	// Lines is the content, one entry per row. Lines are padded or
	// truncated to the pane width.
	Lines []string
	// Width is the outer width of the pane, excluding the shared border
	// columns.
	Width int
}

// ContentWidth returns the usable width of a pane of outer width w (one
// space of padding on each side).
func ContentWidth(w int) int {
	if w < 2 {
		return 0
	}
	return w - 2
}

// SplitWidths returns outer widths for a two-pane frame of total width w
// with the side pane taking about sidePct percent.
func SplitWidths(w, sidePct int) (left, right int) {
	inner := w - 3 // three border columns
	right = w * sidePct / 100
	left = inner - right
	return left, right
}

// Frame renders panes side by side inside one border:
//
//	┌ Left ────────┬ Right ───────┐
//	│ content      │ content      │
//	└──────────────┴──────────────┘
//
// height is the total height including the top and bottom border.
func Frame(t *theme.Theme, height int, panes ...Pane) string {
	if len(panes) == 0 || height < 2 {
		return ""
	}
	b := t.Border.Render
	var out strings.Builder

	// Top border with titles.
	out.WriteString(b("┌"))
	for i, p := range panes {
		out.WriteString(titleSegment(t, p.Title, p.Width))
		if i < len(panes)-1 {
			out.WriteString(b("┬"))
		}
	}
	out.WriteString(b("┐"))

	rows := height - 2
	for r := range rows {
		out.WriteByte('\n')
		out.WriteString(b("│"))
		for i, p := range panes {
			line := ""
			if r < len(p.Lines) {
				line = p.Lines[r]
			}
			cw := ContentWidth(p.Width)
			out.WriteString(" ")
			out.WriteString(Fit(line, cw))
			if p.Width >= 2 {
				out.WriteString(" ")
			}
			if i < len(panes)-1 {
				out.WriteString(b("│"))
			}
		}
		out.WriteString(b("│"))
	}

	out.WriteByte('\n')
	out.WriteString(b("└"))
	for i, p := range panes {
		out.WriteString(b(strings.Repeat("─", max(p.Width, 0))))
		if i < len(panes)-1 {
			out.WriteString(b("┴"))
		}
	}
	out.WriteString(b("┘"))
	return out.String()
}

// Section is one part of a Stack.
type Section struct {
	Title string
	// Lines is the content, padded or truncated to the width.
	Lines []string
	// Height is the number of content rows.
	Height int
}

// Stack renders sections one above the other inside one border of total
// width w, each titled in the line above it:
//
//	┌ query ───────┐
//	│ content      │
//	├ result ──────┤
//	│ content      │
//	└──────────────┘
//
// The height is the sum of the section heights plus one line per section
// and the bottom border.
func Stack(t *theme.Theme, w int, sections ...Section) string {
	if len(sections) == 0 || w < 2 {
		return ""
	}
	b := t.Border.Render
	inner := w - 2
	cw := ContentWidth(inner)
	var out strings.Builder
	for i, s := range sections {
		if i == 0 {
			out.WriteString(b("┌") + titleSegment(t, s.Title, inner) + b("┐"))
		} else {
			out.WriteString("\n" + b("├") + titleSegment(t, s.Title, inner) + b("┤"))
		}
		for r := range s.Height {
			line := ""
			if r < len(s.Lines) {
				line = s.Lines[r]
			}
			out.WriteString("\n" + b("│") + " " + Fit(line, cw))
			if inner >= 2 {
				out.WriteString(" ")
			}
			out.WriteString(b("│"))
		}
	}
	out.WriteString("\n" + b("└"+strings.Repeat("─", inner)+"┘"))
	return out.String()
}

func titleSegment(t *theme.Theme, title string, w int) string {
	if w <= 0 {
		return ""
	}
	if title == "" || w < 4 {
		return t.Border.Render(strings.Repeat("─", w))
	}
	title = ansi.Truncate(title, w-2, "…")
	tw := lipgloss.Width(title)
	rest := w - tw - 2
	return " " + t.Title.Render(title) + " " + t.Border.Render(strings.Repeat("─", max(rest, 0)))
}

// Fit truncates s to w cells (with an ellipsis) and pads it with spaces to
// exactly w cells. It is ANSI-aware.
func Fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if lipgloss.Width(s) > w {
		s = ansi.Truncate(s, w, "…")
	}
	if pad := w - lipgloss.Width(s); pad > 0 {
		s += strings.Repeat(" ", pad)
	}
	return s
}

// Align fits s into exactly w cells, truncating with … and padding on the
// right, or on the left when right is set. It is ANSI-aware.
func Align(s string, w int, right bool) string {
	if !right {
		return Fit(s, w)
	}
	if w <= 0 {
		return ""
	}
	if lipgloss.Width(s) > w {
		s = ansi.Truncate(s, w, "…")
	}
	return strings.Repeat(" ", max(w-lipgloss.Width(s), 0)) + s
}

// PadRight pads s with spaces to w cells without truncating.
func PadRight(s string, w int) string {
	if pad := w - lipgloss.Width(s); pad > 0 {
		return s + strings.Repeat(" ", pad)
	}
	return s
}

// Wrap wraps s to w cells, breaking long words, and returns the lines.
func Wrap(s string, w int) []string {
	if w <= 0 {
		return nil
	}
	return strings.Split(ansi.Wrap(s, w, " ,/:;"), "\n")
}

// Overlay draws box centred over base, which is width × height cells.
func Overlay(base, box string, width, height int) string {
	x := max((width-lipgloss.Width(box))/2, 0)
	y := max((height-len(strings.Split(box, "\n")))/2, 0)
	return OverlayAt(base, box, x, y, width, height)
}

// OverlayAt draws box over base, which is width × height cells, with its
// top-left corner at cell (x, y). Rows of the box below the base are
// dropped; columns past width are cut.
func OverlayAt(base, box string, x, y, width, height int) string {
	lines := strings.Split(base, "\n")
	for len(lines) < height {
		lines = append(lines, "")
	}
	boxLines := strings.Split(box, "\n")
	bw := min(lipgloss.Width(box), max(width-x, 0))
	for i, bl := range boxLines {
		row := y + i
		if row < 0 {
			continue
		}
		if row >= len(lines) {
			break
		}
		base := PadRight(lines[row], width)
		left := ansi.Cut(base, 0, x)
		right := ansi.Cut(base, x+bw, width)
		lines[row] = left + ansi.ResetStyle + PadRight(ansi.Cut(bl, 0, bw), bw) + ansi.ResetStyle + right
	}
	return strings.Join(lines, "\n")
}
