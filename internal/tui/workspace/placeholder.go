package workspace

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/theme"
)

// Placeholder is a tab that is not built yet.
type Placeholder struct {
	theme *theme.Theme
	name  string
	note  string
}

// NewPlaceholder returns a placeholder tab titled name saying note
// ("coming in M3").
func NewPlaceholder(t *theme.Theme, name, note string) *Placeholder {
	return &Placeholder{theme: t, name: name, note: note}
}

// milestones says which milestone builds each tab (SPEC §10).
var milestones = map[backend.Kind][]string{
	backend.KindSQL:   {"M2", "M3", "M7", "M7"},
	backend.KindRedis: {"M6", "M6", "M7", "M7"},
	backend.KindKafka: {"M4", "M4", "M5", "M7"},
}

// Placeholders returns placeholder tabs for every tab of kind k.
func Placeholders(t *theme.Theme, k backend.Kind) []Tab {
	names := k.Tabs()
	tabs := make([]Tab, len(names))
	for i, n := range names {
		tabs[i] = NewPlaceholder(t, n, "coming in "+milestones[k][i])
	}
	return tabs
}

// Key implements Tab.
func (p *Placeholder) Key(tea.KeyMsg) (tea.Cmd, bool) { return nil, false }

// Update implements Tab.
func (p *Placeholder) Update(tea.Msg) tea.Cmd { return nil }

// View implements Tab.
func (p *Placeholder) View(width, height int) string {
	inner := height - 2
	w := width - 2
	cw := components.ContentWidth(w)
	msg := []string{p.theme.Title.Render(p.name), "", p.theme.Dim.Render(p.note)}
	lines := make([]string, 0, inner)
	for range max((inner-len(msg))/2, 0) {
		lines = append(lines, "")
	}
	for _, l := range msg {
		lines = append(lines, strings.Repeat(" ", max((cw-lipgloss.Width(l))/2, 0))+l)
	}
	return components.Frame(p.theme, height, components.Pane{Title: p.name, Lines: lines, Width: w})
}

// Status implements Tab.
func (p *Placeholder) Status() (string, bool) { return "", false }

// Hints implements Tab.
func (p *Placeholder) Hints() []components.Hint {
	return []components.Hint{{Key: "1-4", Desc: "tabs"}, {Key: "h", Desc: "home"}, {Key: "q", Desc: "quit"}}
}

// Help implements Tab.
func (p *Placeholder) Help() []components.HelpSection { return nil }

// Capturing implements Tab.
func (p *Placeholder) Capturing() bool { return false }

// Activate implements Tab.
func (p *Placeholder) Activate() tea.Cmd { return nil }

// Deactivate implements Tab.
func (p *Placeholder) Deactivate() {}

// Cancel implements Tab.
func (p *Placeholder) Cancel() bool { return false }
