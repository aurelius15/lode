package components

import (
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/aurelius15/lode/internal/tui/theme"
)

func helpSections(sizes ...int) []HelpSection {
	var out []HelpSection
	for i, n := range sizes {
		s := HelpSection{Title: fmt.Sprintf("section %d", i)}
		for j := range n {
			s.Keys = append(s.Keys, Hint{Key: fmt.Sprintf("k%d", j), Desc: fmt.Sprintf("does thing %d of section %d", j, i)})
		}
		out = append(out, s)
	}
	return out
}

func boxSize(box string) (w, h int) {
	return lipgloss.Width(box), len(strings.Split(box, "\n"))
}

// Part A of M4: the help overlay fits 80×24 (columns, then scrolling).
func TestHelpBoxFits(t *testing.T) {
	th := theme.New()
	// Fits in one column: unchanged single column, no scrolling.
	box, maxScroll := HelpBox(th, "title", helpSections(3, 4), 76, 24, 0)
	if _, h := boxSize(box); h != 2+2+4+1+5+2 || maxScroll != 0 {
		t.Fatalf("single column: height %d, maxScroll %d\n%s", h, maxScroll, box)
	}
	// Too tall for one column: two columns side by side.
	box, maxScroll = HelpBox(th, "title", helpSections(6, 12, 5), 120, 24, 0)
	w, h := boxSize(box)
	if h > 24 || w > 120 || maxScroll != 0 {
		t.Fatalf("columns: %dx%d, maxScroll %d\n%s", w, h, maxScroll, box)
	}
	plain := ansi.Strip(box)
	if !strings.Contains(plain, "SECTION 0") || !strings.Contains(plain, "SECTION 2") || !strings.Contains(plain, "esc or ? to close") {
		t.Fatalf("missing content:\n%s", plain)
	}
	// Too tall and too wide for columns: scrolls, within the size.
	box, maxScroll = HelpBox(th, "title", helpSections(10, 12, 9), 60, 20, 0)
	if w, h := boxSize(box); w > 60 || h != 20 || maxScroll == 0 {
		t.Fatalf("scroll: %dx%d, maxScroll %d\n%s", w, h, maxScroll, box)
	}
	if !strings.Contains(ansi.Strip(box), "↑↓ scroll (1–14 of") {
		t.Fatalf("no scroll footer:\n%s", ansi.Strip(box))
	}
	end, again := HelpBox(th, "title", helpSections(10, 12, 9), 60, 20, 1000)
	if again != maxScroll || !strings.Contains(ansi.Strip(end), "does thing 8 of section 2") {
		t.Fatalf("scrolled to the end:\n%s", ansi.Strip(end))
	}
}
