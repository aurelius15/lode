// Package workspace is the shell shared by every connection workspace: the
// env-coloured header with tabs, the tab body and the status bar (SPEC §6.1).
//
// In M1 every tab is a placeholder; M2+ plug real tabs in per kind.
package workspace

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/keys"
	"github.com/aurelius15/lode/internal/tui/status"
	"github.com/aurelius15/lode/internal/tui/theme"
)

// GoHomeMsg asks the app to return to the connection picker.
type GoHomeMsg struct{}

// Model is one open workspace. It is kept alive while the app runs so tab
// state survives switching connections.
type Model struct {
	theme  *theme.Theme
	conn   config.Connection
	kind   backend.Kind
	tabs   []string
	active int

	status status.Status
	spin   string
	zones  []components.Zone
	tabsX  int

	width, height int
}

// New creates a workspace for c, opening tab (0-based).
func New(t *theme.Theme, c config.Connection, tab int) *Model {
	k := backend.KindOf(c.Type)
	m := &Model{theme: t, conn: c, kind: k, tabs: k.Tabs()}
	if tab >= 0 && tab < len(m.tabs) {
		m.active = tab
	}
	return m
}

// TabIndex resolves a tab given by name (case-insensitive) or number
// (1-based) for kind k. It returns -1 when unknown.
func TabIndex(k backend.Kind, s string) int {
	s = strings.TrimSpace(s)
	for i, n := range k.Tabs() {
		if strings.EqualFold(n, s) || s == fmt.Sprint(i+1) {
			return i
		}
	}
	return -1
}

// Conn returns the workspace's connection.
func (m *Model) Conn() config.Connection { return m.conn }

// SetConn updates the connection after a config reload.
func (m *Model) SetConn(c config.Connection) { m.conn = c }

// Active returns the active tab index.
func (m *Model) Active() int { return m.active }

// Tabs returns the tab names.
func (m *Model) Tabs() []string { return m.tabs }

// SetSize sets the screen size.
func (m *Model) SetSize(w, h int) { m.width, m.height = w, h }

// SetStatus sets the connection's check status shown in the header.
func (m *Model) SetStatus(s status.Status, spin string) { m.status, m.spin = s, spin }

// Update handles keys and mouse events.
func (m *Model) Update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		switch {
		case keys.TabIndex(msg.String()) >= 0:
			if i := keys.TabIndex(msg.String()); i < len(m.tabs) {
				m.active = i
			}
		case key.Matches(msg, keys.NextTab):
			m.active = (m.active + 1) % len(m.tabs)
		case key.Matches(msg, keys.PrevTab):
			m.active = (m.active + len(m.tabs) - 1) % len(m.tabs)
		case key.Matches(msg, keys.Esc), key.Matches(msg, keys.Home):
			return func() tea.Msg { return GoHomeMsg{} }
		}
	case tea.MouseMsg:
		if msg.Button == tea.MouseButtonLeft && msg.Action == tea.MouseActionPress && msg.Y == 0 {
			for i, z := range m.zones {
				if z.Contains(msg.X - m.tabsX) {
					m.active = i
				}
			}
		}
	}
	return nil
}

// View renders the workspace.
func (m *Model) View() string {
	if m.width <= 0 || m.height <= 0 {
		return ""
	}
	header := m.header()
	frameH := max(m.height-2, 2)
	inner := frameH - 2
	w := m.width - 2
	cw := components.ContentWidth(w)
	tab := m.tabs[m.active]
	msg := []string{
		m.theme.Title.Render(tab),
		"",
		m.theme.Dim.Render("coming in M2+"),
	}
	lines := make([]string, 0, inner)
	top := max((inner-len(msg))/2, 0)
	for range top {
		lines = append(lines, "")
	}
	for _, l := range msg {
		pad := max((cw-lipgloss.Width(l))/2, 0)
		lines = append(lines, strings.Repeat(" ", pad)+l)
	}
	frame := components.Frame(m.theme, frameH, components.Pane{Title: tab, Lines: lines, Width: w})
	return header + "\n" + frame + "\n" + m.statusBar()
}

func (m *Model) header() string {
	t := m.theme
	st := t.Header(m.conn.Env)
	glyph, _ := m.status.Glyph(t, m.spin)
	parts := []string{" " + glyph + " " + st.Bold(true).Render(m.conn.Name)}
	typ := string(m.conn.Type)
	if m.conn.IsCluster() {
		typ += " ⎈"
	}
	if v := m.status.Result.Version; v != "" && m.status.State == status.OK {
		typ += " " + v
	}
	parts = append(parts, typ)
	if m.conn.Env != config.EnvNone {
		parts = append(parts, st.Bold(true).Render(strings.ToUpper(string(m.conn.Env))))
	}
	if m.conn.IsReadOnly() {
		parts = append(parts, st.Inherit(t.ReadOnly).Render(" READ-ONLY "))
	}
	left := st.Render(strings.Join(parts, st.Render("  ")))
	tabs, zones := components.Tabs(t, st, m.tabs, m.active)
	m.zones = zones
	m.tabsX = max(m.width-lipgloss.Width(tabs), 0)
	return components.Bar(st, m.width, left, tabs)
}

func (m *Model) statusBar() string {
	t := m.theme
	left := ""
	if m.status.State == status.Failed && m.status.Result.Err != nil {
		left = " " + t.Error.Render("check failed: "+m.status.Result.Err.Error())
	}
	hints := components.Hints(t, []components.Hint{
		{Key: "1-4", Desc: "tabs"}, {Key: "h", Desc: "home"}, {Key: "?", Desc: "help"}, {Key: "q", Desc: "quit"},
	})
	return components.Bar(t.StatusBar, m.width, left, hints+" ")
}

// HelpSections returns the help overlay content for a workspace.
func (m *Model) HelpSections() []components.HelpSection {
	tabKeys := make([]components.Hint, 0, len(m.tabs)+1)
	for i, n := range m.tabs {
		tabKeys = append(tabKeys, components.Hint{Key: fmt.Sprint(i + 1), Desc: n})
	}
	tabKeys = append(tabKeys, components.Hint{Key: "tab / shift+tab", Desc: "next / previous tab"})
	return []components.HelpSection{
		{Title: "Tabs", Keys: tabKeys},
		{Title: "General", Keys: []components.Hint{
			{Key: "h / esc", Desc: "back to connections"},
			{Key: "?", Desc: "toggle help"},
			{Key: "q / ctrl+c", Desc: "quit"},
		}},
	}
}
