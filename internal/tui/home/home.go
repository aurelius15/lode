// Package home is the connection picker (SPEC §6.3).
package home

import (
	"context"
	"fmt"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/tui/components/filterbar"
	"github.com/aurelius15/lode/internal/tui/keys"
	"github.com/aurelius15/lode/internal/tui/status"
	"github.com/aurelius15/lode/internal/tui/theme"
)

// CheckFunc checks one connection. It runs inside a tea.Cmd.
type CheckFunc = backend.CheckFunc

// OpenMsg asks the app to open a connection's workspace.
type OpenMsg struct{ Name string }

// ReloadMsg asks the app to reload the config file and re-check everything.
type ReloadMsg struct{}

// EditConfigMsg asks the app to open the config file in $EDITOR.
type EditConfigMsg struct{}

// CopyMsg asks the app to copy text to the clipboard.
type CopyMsg struct{ Text string }

// SecretsChangedMsg tells the app that a check read new values for these
// credential sources (backend.Result.SecretsChanged): workspaces opened
// with the old values must reconnect.
type SecretsChangedMsg struct{ Sources []string }

// checkResultMsg carries one check result. gen guards against results from
// a previous config.
type checkResultMsg struct {
	gen    int
	name   string
	result backend.Result
}

// SidePanelMinWidth is the terminal width below which the side panel
// auto-hides (SPEC §6.1).
const SidePanelMinWidth = 100

// SidePanelPct is the share of the width taken by the side panel.
const SidePanelPct = 40

type row struct {
	header bool
	kind   backend.Kind
	conn   *config.Connection
}

// Model is the home screen.
type Model struct {
	theme   *theme.Theme
	cfg     *config.Config
	checker CheckFunc

	rows     []row
	selected string // name of the highlighted connection
	offset   int    // first visible list row

	filter filterbar.Model
	sideOn bool

	statuses map[string]status.Status
	spinner  spinner.Model
	gen      int
	ctx      context.Context
	cancel   context.CancelFunc
	pending  int
	total    int
	started  time.Time

	message string
	msgErr  bool

	// add is the add-connection form; nil when closed.
	add *adder
	// addGen numbers the form's connection tests.
	addGen int

	width, height int
}

// New creates the home screen for cfg.
func New(t *theme.Theme, cfg *config.Config, checker CheckFunc) Model {
	sp := spinner.New(spinner.WithSpinner(spinner.MiniDot))
	sp.Style = t.Accent
	m := Model{
		theme:    t,
		checker:  checker,
		filter:   filterbar.New(t),
		sideOn:   true,
		statuses: map[string]status.Status{},
		spinner:  sp,
	}
	m.setConfig(cfg)
	return m
}

// SetConfig replaces the config (after a reload) and returns the command
// that re-checks every connection.
func (m *Model) SetConfig(cfg *config.Config) tea.Cmd {
	m.setConfig(cfg)
	return m.CheckAll()
}

func (m *Model) setConfig(cfg *config.Config) {
	m.cfg = cfg
	old := m.statuses
	m.statuses = map[string]status.Status{}
	for i := range cfg.Connections {
		c := &cfg.Connections[i]
		switch {
		case !c.Valid:
			m.statuses[c.Name] = status.Status{State: status.Invalid}
		default:
			m.statuses[c.Name] = old[c.Name]
		}
	}
	m.rebuild()
	if msg := fileProblemSummary(cfg); msg != "" {
		m.setMessage(msg, cfg.Count(config.SeverityError) > 0)
	}
}

// Config returns the current config.
func (m *Model) Config() *config.Config { return m.cfg }

// Status returns the check status of a connection.
func (m *Model) Status(name string) status.Status { return m.statuses[name] }

// Spinner returns the current spinner frame.
func (m *Model) Spinner() string { return m.spinner.View() }

// Filtering reports whether the filter input has focus.
func (m *Model) Filtering() bool { return m.filter.Focused() }

// Selected returns the highlighted connection, if any.
func (m *Model) Selected() *config.Connection {
	for _, r := range m.rows {
		if !r.header && r.conn.Name == m.selected {
			return r.conn
		}
	}
	return nil
}

// SetSize sets the screen size.
func (m *Model) SetSize(w, h int) {
	m.width, m.height = w, h
	m.filter.SetWidth(w / 2)
	m.ensureVisible()
}

// SetMessage sets the status-bar message.
func (m *Model) SetMessage(s string, isErr bool) { m.setMessage(s, isErr) }

func (m *Model) setMessage(s string, isErr bool) {
	m.message, m.msgErr = s, isErr
}

// Stop cancels in-flight checks.
func (m *Model) Stop() {
	if m.cancel != nil {
		m.cancel()
	}
}

// CheckAll checks every valid connection in parallel.
func (m *Model) CheckAll() tea.Cmd {
	m.Stop()
	m.gen++
	m.ctx, m.cancel = context.WithCancel(context.Background())
	m.pending, m.total = 0, 0
	var cmds []tea.Cmd
	for i := range m.cfg.Connections {
		c := m.cfg.Connections[i]
		if !c.Valid {
			continue
		}
		cmds = append(cmds, m.checkCmd(c))
	}
	if len(cmds) == 0 {
		return nil
	}
	m.started = time.Now()
	return tea.Batch(append(cmds, m.spinner.Tick)...)
}

// checkOne re-checks a single connection.
func (m *Model) checkOne(c *config.Connection) tea.Cmd {
	if !c.Valid {
		m.setMessage(c.Name+" has config errors — press e to edit the config", true)
		return nil
	}
	if m.ctx == nil {
		m.ctx, m.cancel = context.WithCancel(context.Background())
	}
	if m.pending == 0 {
		m.total = 0
		m.started = time.Now()
		return tea.Batch(m.checkCmd(*c), m.spinner.Tick)
	}
	return m.checkCmd(*c)
}

func (m *Model) checkCmd(c config.Connection) tea.Cmd {
	m.pending++
	m.total++
	st := m.statuses[c.Name]
	st.State = status.Checking
	m.statuses[c.Name] = st
	gen, ctx, check := m.gen, m.ctx, m.checker
	return func() tea.Msg {
		return checkResultMsg{gen: gen, name: c.Name, result: check(ctx, &c)}
	}
}

// Update handles messages for the home screen.
func (m *Model) Update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case checkResultMsg:
		// The new secret is cached even when the result is stale (a
		// reload superseded it), so its change is reported either way.
		changed := secretsChanged(msg.result)
		if msg.gen != m.gen {
			return changed
		}
		m.pending = max(m.pending-1, 0)
		st := status.Status{State: status.Failed, Result: msg.result}
		if msg.result.OK {
			st.State = status.OK
		}
		m.statuses[msg.name] = st
		if m.pending == 0 {
			m.setMessage(m.summary(), false)
		}
		return changed
	case spinner.TickMsg:
		if m.pending == 0 {
			return nil
		}
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return cmd
	case addTestedMsg:
		m.addTested(msg)
		return secretsChanged(msg.result)
	case addSavedMsg:
		return m.addSaved(msg)
	case tea.KeyMsg:
		return m.handleKey(msg)
	case tea.MouseMsg:
		return m.handleMouse(msg)
	}
	if m.add != nil {
		// Cursor blinks of the form's inputs.
		_, cmd := m.add.form.Update(msg)
		return cmd
	}
	return nil
}

// secretsChanged reports the credential sources a check read new values
// for, if any.
func secretsChanged(r backend.Result) tea.Cmd {
	if len(r.SecretsChanged) == 0 {
		return nil
	}
	srcs := r.SecretsChanged
	return func() tea.Msg { return SecretsChangedMsg{Sources: srcs} }
}

func (m *Model) summary() string {
	ok, failed := 0, 0
	for i := range m.cfg.Connections {
		switch m.statuses[m.cfg.Connections[i].Name].State {
		case status.OK:
			ok++
		case status.Failed:
			failed++
		}
	}
	s := fmt.Sprintf("checked %d · %d ok", ok+failed, ok)
	if failed > 0 {
		s += fmt.Sprintf(" · %d failed", failed)
	}
	return s
}

func (m *Model) handleKey(msg tea.KeyMsg) tea.Cmd {
	if m.add != nil {
		return m.addKey(msg)
	}
	if m.filter.Focused() {
		res, cmd := m.filter.Update(msg)
		switch res {
		case filterbar.Move:
			if msg.Type == tea.KeyUp {
				m.move(-1)
			} else {
				m.move(1)
			}
		case filterbar.Changed, filterbar.Cleared:
			m.rebuild()
		}
		return cmd
	}

	switch {
	case key.Matches(msg, keys.Up):
		m.move(-1)
	case key.Matches(msg, keys.Down):
		m.move(1)
	case key.Matches(msg, keys.PageUp):
		m.move(-max(m.listHeight()-1, 1))
	case key.Matches(msg, keys.PageDown):
		m.move(max(m.listHeight()-1, 1))
	case key.Matches(msg, keys.Top):
		m.move(-len(m.rows))
	case key.Matches(msg, keys.Bottom):
		m.move(len(m.rows))
	case key.Matches(msg, keys.Filter):
		return m.filter.Focus()
	case key.Matches(msg, keys.Esc):
		if m.filter.Value() != "" {
			m.filter.Clear()
			m.rebuild()
		}
	case key.Matches(msg, keys.Enter):
		c := m.Selected()
		if c == nil {
			return nil
		}
		if !c.Valid {
			m.setMessage(c.Name+" has config errors — press e to edit the config", true)
			return nil
		}
		name := c.Name
		return func() tea.Msg { return OpenMsg{Name: name} }
	case key.Matches(msg, keys.Check):
		if c := m.Selected(); c != nil {
			return m.checkOne(c)
		}
	case key.Matches(msg, keys.Refresh):
		return func() tea.Msg { return ReloadMsg{} }
	case key.Matches(msg, keys.EditConfig):
		return func() tea.Msg { return EditConfigMsg{} }
	case key.Matches(msg, keys.Add):
		return m.openAdd()
	case key.Matches(msg, keys.Copy):
		if c := m.Selected(); c != nil {
			name := c.Name
			return func() tea.Msg { return CopyMsg{Text: name} }
		}
	case key.Matches(msg, keys.Side):
		m.sideOn = !m.sideOn
	}
	return nil
}

// Layout constants: header line, top border and filter row precede the
// list; the bottom border and status bar follow it.
const (
	listTop      = 3
	chromeHeight = 5 // header, top border, filter row, bottom border, status bar
	listLeftEdge = 1
)

func (m *Model) handleMouse(msg tea.MouseMsg) tea.Cmd {
	if m.add != nil {
		return nil
	}
	switch {
	case msg.Button == tea.MouseButtonWheelUp && msg.Action == tea.MouseActionPress:
		m.move(-1)
	case msg.Button == tea.MouseButtonWheelDown && msg.Action == tea.MouseActionPress:
		m.move(1)
	case msg.Button == tea.MouseButtonLeft && msg.Action == tea.MouseActionPress:
		lw, _ := m.paneWidths()
		if msg.X < listLeftEdge || msg.X > lw {
			return nil
		}
		idx := m.offset + msg.Y - listTop
		if msg.Y < listTop || idx < 0 || idx >= len(m.rows) || idx >= m.offset+m.listHeight() {
			return nil
		}
		if r := m.rows[idx]; !r.header {
			m.selected = r.conn.Name
		}
	}
	return nil
}

// rebuild recomputes the visible rows from the config and the filter.
func (m *Model) rebuild() {
	q := m.filter.Query()
	m.rows = m.rows[:0]
	for _, k := range backend.Kinds {
		var group []row
		for i := range m.cfg.Connections {
			c := &m.cfg.Connections[i]
			if backend.KindOf(c.Type) != k || !matches(c, q) {
				continue
			}
			group = append(group, row{kind: k, conn: c})
		}
		if len(group) == 0 {
			continue
		}
		m.rows = append(m.rows, row{header: true, kind: k})
		m.rows = append(m.rows, group...)
	}
	if m.selectedIndex() < 0 {
		m.selected = ""
		for _, r := range m.rows {
			if !r.header {
				m.selected = r.conn.Name
				break
			}
		}
	}
	m.ensureVisible()
}

func matches(c *config.Connection, q string) bool {
	return filterbar.Matches(q, c.Name, string(c.Type), string(c.Env))
}

func (m *Model) selectedIndex() int {
	for i, r := range m.rows {
		if !r.header && r.conn.Name == m.selected {
			return i
		}
	}
	return -1
}

// move moves the selection by delta connections, skipping group headers.
func (m *Model) move(delta int) {
	var idxs []int
	for i, r := range m.rows {
		if !r.header {
			idxs = append(idxs, i)
		}
	}
	if len(idxs) == 0 {
		return
	}
	cur := 0
	for j, i := range idxs {
		if m.rows[i].conn.Name == m.selected {
			cur = j
		}
	}
	cur = min(max(cur+delta, 0), len(idxs)-1)
	m.selected = m.rows[idxs[cur]].conn.Name
	m.ensureVisible()
}

func (m *Model) listHeight() int {
	return max(m.height-chromeHeight, 1)
}

func (m *Model) ensureVisible() {
	h := m.listHeight()
	idx := m.selectedIndex()
	if idx < 0 {
		m.offset = 0
		return
	}
	// Show the group header together with the first connection of a group.
	top := idx
	if idx > 0 && m.rows[idx-1].header {
		top = idx - 1
	}
	if top < m.offset {
		m.offset = top
	}
	if idx >= m.offset+h {
		m.offset = idx - h + 1
	}
	m.offset = min(m.offset, max(len(m.rows)-h, 0))
	m.offset = max(m.offset, 0)
}

// sideVisible reports whether the side panel is shown.
func (m *Model) sideVisible() bool {
	return m.sideOn && m.width >= SidePanelMinWidth
}

func fileProblemSummary(cfg *config.Config) string {
	probs := cfg.FileProblems()
	if len(probs) == 0 {
		return ""
	}
	s := "config: " + probs[0].Msg
	if len(probs) > 1 {
		s += fmt.Sprintf(" (+%d more)", len(probs)-1)
	}
	return s
}
