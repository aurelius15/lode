// Package workspace is the shell shared by every connection workspace: the
// env-coloured header with tabs, the active tab's body and the status bar
// (SPEC §6.1). Kind-specific packages (sqlws, later redisws / kafkaws)
// provide the tabs.
package workspace

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/handoff"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/keys"
	"github.com/aurelius15/lode/internal/tui/status"
	"github.com/aurelius15/lode/internal/tui/theme"
)

// GoHomeMsg asks the app to return to the connection picker.
type GoHomeMsg struct{}

// CopyMsg asks the app to copy text to the clipboard. Done, when set, is
// the status message once copied (an export: "copied 120 rows as CSV");
// otherwise the message quotes or counts the text.
type CopyMsg struct {
	Text string
	Done string
}

// SwitchTabMsg, returned by a tab's command, shows another tab of the same
// workspace (Topics → Messages).
type SwitchTabMsg struct{ Tab int }

// TabMsg, returned by a tab's command, hands Msg to another tab of the
// same workspace as if that tab's own command had returned it (Messages
// tells Topics that a record was produced); the commands it returns are
// routed back to that tab.
type TabMsg struct {
	Tab int
	Msg tea.Msg
}

// HandoffMsg asks the app to hand the terminal to an external tool on the
// workspace's connection (SPEC §6.7): usql (SQL) or redis-cli (Redis) for
// `u`, kcat for `k` on the Kafka Topics and Messages tabs. Like CopyMsg it
// goes to the app.
type HandoffMsg struct {
	// Conn is the connection's name; the app fills it in when "".
	Conn string
	// DB is the Redis database to open (standalone mode).
	DB int
	// Kcat is the topic and start position for kcat (Kafka only).
	Kcat *handoff.KcatSpec
}

// Handoffer is implemented by a tab that knows how to open the
// workspace's `u` tool (usql, redis-cli). The workspace asks the first
// one when a tab does not use `u` itself.
type Handoffer interface {
	Handoff() HandoffMsg
}

// Tab is the content of one workspace tab.
//
// Commands returned by a tab run like any Bubble Tea command, and their
// messages are routed back to the same tab (see Msg), so several open
// workspaces never see each other's results. CopyMsg, GoHomeMsg and
// HandoffMsg go to the app. Tabs must not use tea.Sequence (its message
// cannot be routed).
type Tab interface {
	// Key handles a key press and reports whether it used it; unused esc
	// takes the user home.
	Key(msg tea.KeyMsg) (tea.Cmd, bool)
	// Update handles everything else: results of the tab's own commands,
	// and mouse events with coordinates relative to the tab body.
	Update(msg tea.Msg) tea.Cmd
	// View renders the body: height lines of exactly width cells.
	View(width, height int) string
	// Status is the status-bar message (left side).
	Status() (text string, isErr bool)
	// Hints are the key hints for the status bar (right side).
	Hints() []components.Hint
	// Help is the tab's part of the help overlay for its current view.
	Help() []components.HelpSection
	// Capturing reports whether a text input has focus; plain keys then go
	// to the tab, not to the global bindings (SPEC §6.2 focus rule).
	Capturing() bool
	// Activate is called when the tab becomes visible; it may start or
	// resume loading.
	Activate() tea.Cmd
	// Deactivate is called when the tab is hidden; it cancels in-flight
	// requests (SPEC §8).
	Deactivate()
	// Cancel cancels the running user operation (ctrl+c) and reports
	// whether there was one.
	Cancel() bool
}

// Labeled is implemented by tabs that add a label to the header after the
// connection type (the Redis workspace's "db0" or "cluster"); the first
// tab with a non-empty label wins.
type Labeled interface {
	HeaderLabel() string
}

// Closer releases a workspace's resources (backend connections). It may
// block briefly, so it runs in a tea.Cmd.
type Closer func() error

// Model is one open workspace. It is kept alive while the app runs so tab
// state survives switching connections.
type Model struct {
	theme   *theme.Theme
	conn    config.Connection
	tabs    []Tab
	names   []string
	active  int
	visible bool
	closer  Closer

	status status.Status
	spin   string
	zones  []components.Zone
	tabsX  int

	message string
	msgErr  bool

	width, height int
}

// New creates a workspace for c showing tab (0-based). tabs must match
// the kind's tab names; close releases the tabs' resources (may be nil).
func New(t *theme.Theme, c config.Connection, tab int, tabs []Tab, close Closer) *Model {
	k := backend.KindOf(c.Type)
	m := &Model{theme: t, conn: c, names: k.Tabs(), tabs: tabs, closer: close}
	if len(m.tabs) != len(m.names) {
		panic(fmt.Sprintf("workspace: %d tabs for %d names", len(m.tabs), len(m.names)))
	}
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

// SetConn updates the connection after a config reload that did not change
// anything the backend depends on.
func (m *Model) SetConn(c config.Connection) { m.conn = c }

// Reset replaces the connection and the tabs after a config change that
// affects the backend. It returns the command that closes the old
// resources and, when the workspace is visible, activates the new tab.
func (m *Model) Reset(c config.Connection, tabs []Tab, close Closer) tea.Cmd {
	visible := m.visible
	old := m.shutdown() // hides the workspace
	m.conn, m.tabs, m.closer = c, tabs, close
	m.message = ""
	if visible {
		return tea.Batch(old, m.Show())
	}
	return old
}

// Active returns the active tab index.
func (m *Model) Active() int { return m.active }

// Tabs returns the tab names.
func (m *Model) Tabs() []string { return m.names }

// Tab returns the tab at index i.
func (m *Model) Tab(i int) Tab { return m.tabs[i] }

// SetSize sets the screen size.
func (m *Model) SetSize(w, h int) { m.width, m.height = w, h }

// SetStatus sets the connection's check status shown in the header.
func (m *Model) SetStatus(s status.Status, spin string) { m.status, m.spin = s, spin }

// SetMessage shows a transient status-bar message until the next key.
func (m *Model) SetMessage(s string, isErr bool) { m.message, m.msgErr = s, isErr }

// Show is called when the workspace becomes visible.
func (m *Model) Show() tea.Cmd {
	if m.visible {
		return nil
	}
	m.visible = true
	return m.wrap(m.active, m.tabs[m.active].Activate())
}

// Hide is called when the user leaves the workspace (home screen).
func (m *Model) Hide() {
	if !m.visible {
		return
	}
	m.visible = false
	m.tabs[m.active].Deactivate()
}

// Capturing reports whether the active tab has a focused text input.
func (m *Model) Capturing() bool { return m.tabs[m.active].Capturing() }

// Cancel cancels the active tab's running operation (ctrl+c).
func (m *Model) Cancel() bool { return m.tabs[m.active].Cancel() }

// Close hides the workspace and returns the command that releases its
// resources; nil when there is nothing to release.
func (m *Model) Close() tea.Cmd { return m.shutdown() }

// Closer hides the workspace and returns its resource release function
// (for quitting, where it runs before the program exits).
func (m *Model) Closer() Closer {
	m.Hide()
	for _, t := range m.tabs {
		t.Deactivate()
	}
	c := m.closer
	m.closer = nil
	return c
}

func (m *Model) shutdown() tea.Cmd {
	c := m.Closer()
	if c == nil {
		return nil
	}
	return func() tea.Msg {
		_ = c()
		return nil
	}
}

// Msg carries a message produced by a tab's command back to that tab.
type Msg struct {
	ws  *Model
	tab int
	// t is the tab instance that issued the command; after Reset the
	// index belongs to a new tab and the message is dropped.
	t   Tab
	msg tea.Msg
}

// Workspace returns the workspace the message belongs to.
func (m Msg) Workspace() *Model { return m.ws }

// wrap routes the messages of cmd back to tab i.
func (m *Model) wrap(i int, cmd tea.Cmd) tea.Cmd {
	if cmd == nil {
		return nil
	}
	// Read the tab here, in Update; the command runs in another goroutine.
	return m.wrapTab(i, m.tabs[i], cmd)
}

func (m *Model) wrapTab(i int, t Tab, cmd tea.Cmd) tea.Cmd {
	if cmd == nil {
		return nil
	}
	return func() tea.Msg {
		switch msg := cmd().(type) {
		case nil:
			return nil
		case tea.BatchMsg:
			out := make(tea.BatchMsg, 0, len(msg))
			for _, c := range msg {
				if w := m.wrapTab(i, t, c); w != nil {
					out = append(out, w)
				}
			}
			return out
		case CopyMsg, GoHomeMsg:
			return msg
		case HandoffMsg:
			if msg.Conn == "" {
				msg.Conn = m.conn.Name
			}
			return msg
		default:
			return Msg{ws: m, tab: i, t: t, msg: msg}
		}
	}
}

// Update handles keys, mouse events and routed messages.
func (m *Model) Update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		return m.handleKey(msg)
	case tea.MouseMsg:
		return m.handleMouse(msg)
	case Msg:
		if msg.ws != m || msg.tab < 0 || msg.tab >= len(m.tabs) || m.tabs[msg.tab] != msg.t {
			return nil
		}
		if sw, ok := msg.msg.(SwitchTabMsg); ok {
			if sw.Tab < 0 || sw.Tab >= len(m.tabs) || !m.visible {
				return nil
			}
			return m.switchTo(sw.Tab)
		}
		if tm, ok := msg.msg.(TabMsg); ok {
			if tm.Tab < 0 || tm.Tab >= len(m.tabs) {
				return nil
			}
			return m.wrap(tm.Tab, m.tabs[tm.Tab].Update(tm.Msg))
		}
		return m.wrap(msg.tab, m.tabs[msg.tab].Update(msg.msg))
	}
	return nil
}

func (m *Model) handleKey(msg tea.KeyMsg) tea.Cmd {
	m.message = ""
	tab := m.tabs[m.active]
	if !tab.Capturing() {
		switch {
		case keys.TabIndex(msg.String()) >= 0:
			if i := keys.TabIndex(msg.String()); i < len(m.tabs) {
				return m.switchTo(i)
			}
			return nil
		case key.Matches(msg, keys.NextTab):
			return m.switchTo((m.active + 1) % len(m.tabs))
		case key.Matches(msg, keys.PrevTab):
			return m.switchTo((m.active + len(m.tabs) - 1) % len(m.tabs))
		}
	}
	cmd, ok := tab.Key(msg)
	if !ok && key.Matches(msg, keys.Esc) {
		return func() tea.Msg { return GoHomeMsg{} }
	}
	if !ok && key.Matches(msg, keys.Handoff) {
		if h := m.handoffer(); h != nil {
			hm := h.Handoff()
			hm.Conn = m.conn.Name
			return func() tea.Msg { return hm }
		}
	}
	return m.wrap(m.active, cmd)
}

// handoffer returns the first tab that opens the workspace's `u` tool.
func (m *Model) handoffer() Handoffer {
	for _, t := range m.tabs {
		if h, ok := t.(Handoffer); ok {
			return h
		}
	}
	return nil
}

// HandoffTool names the workspace's `u` tool ("usql", "redis-cli"), ""
// when it has none.
func (m *Model) HandoffTool() string {
	if m.handoffer() == nil {
		return ""
	}
	switch backend.KindOf(m.conn.Type) {
	case backend.KindSQL:
		return "usql"
	case backend.KindRedis:
		return "redis-cli (or valkey-cli)"
	}
	return ""
}

// Visible reports whether the workspace is shown.
func (m *Model) Visible() bool { return m.visible }

func (m *Model) switchTo(i int) tea.Cmd {
	if i == m.active {
		return nil
	}
	m.tabs[m.active].Deactivate()
	m.active = i
	return m.wrap(i, m.tabs[i].Activate())
}

func (m *Model) handleMouse(msg tea.MouseMsg) tea.Cmd {
	if msg.Y == 0 {
		if msg.Button == tea.MouseButtonLeft && msg.Action == tea.MouseActionPress {
			for i, z := range m.zones {
				if z.Contains(msg.X - m.tabsX) {
					return m.switchTo(i)
				}
			}
		}
		return nil
	}
	if msg.Y >= m.height-1 {
		return nil // status bar
	}
	msg.Y--
	return m.wrap(m.active, m.tabs[m.active].Update(msg))
}

// View renders the workspace.
func (m *Model) View() string {
	if m.width <= 0 || m.height <= 0 {
		return ""
	}
	body := m.tabs[m.active].View(m.width, max(m.height-2, 2))
	return m.header() + "\n" + body + "\n" + m.statusBar()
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
	for _, tab := range m.tabs {
		if l, ok := tab.(Labeled); ok {
			if s := l.HeaderLabel(); s != "" {
				parts = append(parts, s)
				break
			}
		}
	}
	if m.conn.Env != config.EnvNone {
		parts = append(parts, st.Bold(true).Render(strings.ToUpper(string(m.conn.Env))))
	}
	if m.conn.IsReadOnly() {
		parts = append(parts, st.Inherit(t.ReadOnly).Render(" READ-ONLY "))
	}
	left := st.Render(strings.Join(parts, st.Render("  ")))
	tabs, zones := components.Tabs(t, st, m.names, m.active)
	m.zones = zones
	m.tabsX = max(m.width-lipgloss.Width(tabs), 0)
	return components.Bar(st, m.width, left, tabs)
}

func (m *Model) statusBar() string {
	t := m.theme
	tab := m.tabs[m.active]
	left := ""
	text, isErr := tab.Status()
	switch {
	case m.message != "":
		text, isErr = m.message, m.msgErr
	case text == "" && m.status.State == status.Failed && m.status.Result.Err != nil:
		text, isErr = "check failed: "+m.status.Result.Err.Error(), true
	}
	if text != "" {
		if isErr {
			left = " " + t.Error.Render(text)
		} else {
			left = " " + text
		}
	}
	hints := tab.Hints()
	help := !tab.Capturing() // while a text input has focus, ? is text
	render := func() string {
		hs := hints
		if help {
			hs = append(hs[:len(hs):len(hs)], components.Hint{Key: "?", Desc: "help"})
		}
		return components.Hints(t, hs) + " "
	}
	right := render()
	// A status message wins over the last hints (they are in the help).
	for len(hints) > 0 && left != "" && lipgloss.Width(left)+lipgloss.Width(right)+1 > m.width {
		hints = hints[:len(hints)-1]
		right = render()
	}
	return components.Bar(t.StatusBar, m.width, left, right)
}

// HelpSections returns the help overlay content for a workspace.
func (m *Model) HelpSections() []components.HelpSection {
	tabKeys := []components.Hint{
		{Key: fmt.Sprintf("1–%d", len(m.names)), Desc: strings.Join(m.names, " · ")},
		{Key: "tab / shift+tab", Desc: "next / previous tab"},
	}
	sections := []components.HelpSection{{Title: "Tabs", Keys: tabKeys}}
	sections = append(sections, m.tabs[m.active].Help()...)
	general := []components.Hint{}
	if tool := m.HandoffTool(); tool != "" {
		general = append(general, components.Hint{Key: "u", Desc: "open " + tool + " on this connection"})
	}
	general = append(general,
		components.Hint{Key: "ctrl+o", Desc: "switch connection"},
		components.Hint{Key: "h", Desc: "back to connections"},
		components.Hint{Key: "?", Desc: "toggle help"},
		components.Hint{Key: "q", Desc: "quit"},
		components.Hint{Key: "ctrl+c", Desc: "cancel loading; quit when idle"},
	)
	return append(sections, components.HelpSection{Title: "General", Keys: general})
}
