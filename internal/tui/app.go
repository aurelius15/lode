// Package tui is lode's terminal UI. The root model routes between the
// connection picker (home) and open workspaces, and draws overlays.
package tui

import (
	"fmt"
	"log/slog"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/handoff"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/home"
	"github.com/aurelius15/lode/internal/tui/kafkaws"
	"github.com/aurelius15/lode/internal/tui/keys"
	"github.com/aurelius15/lode/internal/tui/redisws"
	"github.com/aurelius15/lode/internal/tui/sqlws"
	"github.com/aurelius15/lode/internal/tui/theme"
	"github.com/aurelius15/lode/internal/tui/workspace"
)

// Minimum usable terminal size.
const (
	MinWidth  = 60
	MinHeight = 10
)

// closeTimeout bounds how long quitting waits for backends to close.
const closeTimeout = 2 * time.Second

// Options configures the app.
type Options struct {
	Config *config.Config
	// Checker runs connection checks.
	Checker home.CheckFunc
	// OpenSQL opens the backend of a SQL workspace, resolving its password
	// through the same caching resolver as Checker. Nil: SQL workspaces
	// report that no backend is available.
	OpenSQL sqlws.OpenFunc
	// OpenKafka opens the backend of a Kafka workspace, like OpenSQL.
	// Nil: Kafka workspaces report that no backend is available.
	OpenKafka kafkaws.OpenFunc
	// OpenRedis opens the backend of a Redis workspace, like OpenSQL.
	// Nil: Redis workspaces report that no backend is available.
	OpenRedis redisws.OpenFunc
	// Reload re-reads the config file. Defaults to config.Load.
	Reload func(path string) *config.Config
	// Editor returns the command that edits the config file. Nil disables
	// the `e` key.
	Editor func(path string) *exec.Cmd
	// Copy copies text to the clipboard. Nil disables `y`.
	Copy func(string) error
	// Open is a connection to open on start (`lode <name>`).
	Open string
	// Tab is the tab to open with Open (0-based).
	Tab int
	// Log receives debug events. Nil discards them.
	Log *slog.Logger
	// Theme overrides the default theme.
	Theme *theme.Theme
	// HomeDir is the user's home directory: ~ in export paths, the
	// default export directory ~/Downloads. "" leaves paths relative.
	HomeDir string
	// StateDir holds query and console history
	// (<StateDir>/history/<conn>.sql, <conn>.redis),
	// normally ~/.local/state/lode. "" keeps history in memory only.
	StateDir string
	// Now is the clock for default export file names; time.Now when nil.
	Now func() time.Time
	// Credentials resolves a connection's user name and password for
	// hand-offs (usql, redis-cli, kcat). Nil: hand-offs run as configured,
	// without a password.
	Credentials CredentialsFunc
	// Handoff is the system environment of hand-offs (PATH lookup,
	// temporary directory, environment); the zero value is the real one.
	Handoff handoff.Env
	// Exec hands the terminal to a hand-off tool; tea.Exec when nil.
	Exec ExecFunc
}

// Model is the root Bubble Tea model.
type Model struct {
	opts  Options
	theme *theme.Theme
	log   *slog.Logger

	home       home.Model
	workspaces map[string]*workspace.Model
	active     string // open workspace name; "" = home

	help          bool
	helpScroll    int
	width, height int

	// switcher is the ctrl+o overlay; nil when closed.
	switcher *switcher
	// recent lists the workspaces shown, most recent first.
	recent []string
	// pending holds hand-offs prepared but not started yet.
	pending *pendingLaunches

	// initCmd starts the first checks. It is built in New because Init has a
	// value receiver and cannot keep state changes.
	initCmd tea.Cmd
}

type editorDoneMsg struct{ err error }

// editorReadyMsg says the config file exists (or could not be created) and
// the editor may start.
type editorReadyMsg struct {
	path string
	err  error
}

// configLoadedMsg carries a config read from disk by a command (file I/O
// never runs in Update).
type configLoadedMsg struct {
	cfg  *config.Config
	note string
}

type copyDoneMsg struct {
	text string
	done string // status message on success; "" for copiedMessage
	err  error
}

// New creates the app model.
func New(o Options) Model {
	t := o.Theme
	if t == nil {
		t = theme.New()
	}
	if o.Reload == nil {
		o.Reload = config.Load
	}
	log := o.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	m := Model{
		opts:       o,
		theme:      t,
		log:        log,
		home:       home.New(t, o.Config, o.Checker),
		workspaces: map[string]*workspace.Model{},
		pending:    newPendingLaunches(),
	}
	var show tea.Cmd
	if o.Open != "" {
		if c, ok := o.Config.Lookup(o.Open); ok && c.Valid {
			ws := m.newWorkspace(*c, o.Tab)
			m.workspaces[c.Name] = ws
			m.active = c.Name
			m.recent = []string{c.Name}
			show = ws.Show()
		}
	}
	m.initCmd = tea.Batch(m.home.CheckAll(), show)
	return m
}

// Init starts background checks.
func (m Model) Init() tea.Cmd {
	return m.initCmd
}

// Update implements tea.Model.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.home.SetSize(msg.Width, msg.Height)
		for _, ws := range m.workspaces {
			ws.SetSize(msg.Width, msg.Height)
		}
		return m, nil

	case tea.KeyMsg:
		return m.handleKey(msg)

	case tea.MouseMsg:
		if m.help || m.switcher != nil {
			return m, nil
		}
		if ws := m.current(); ws != nil {
			return m, ws.Update(msg)
		}
		return m, m.home.Update(msg)

	case workspace.Msg:
		// Results of a workspace's requests; dropped once it was closed.
		if ws := msg.Workspace(); m.workspaces[ws.Conn().Name] == ws {
			return m, ws.Update(msg)
		}
		return m, nil

	case home.OpenMsg:
		return m, m.open(msg.Name)

	case workspace.GoHomeMsg:
		m.goHome()
		return m, nil

	case home.ReloadMsg:
		return m, m.loadConfig("reloaded config")

	case home.AddedMsg:
		return m, m.loadConfig("added " + msg.Name)

	case configLoadedMsg:
		return m, m.reload(msg.cfg, msg.note)

	case home.SecretsChangedMsg:
		return m, m.resetForSecrets(msg.Sources)

	case home.EditConfigMsg:
		return m, m.editConfig()

	case editorReadyMsg:
		if msg.err != nil {
			m.home.SetMessage("cannot create config: "+msg.err.Error(), true)
			return m, nil
		}
		return m, tea.ExecProcess(m.opts.Editor(msg.path), func(err error) tea.Msg { return editorDoneMsg{err: err} })

	case editorDoneMsg:
		if msg.err != nil {
			m.home.SetMessage("editor: "+msg.err.Error(), true)
			return m, nil
		}
		return m, m.loadConfig("config saved")

	case workspace.HandoffMsg:
		return m, m.handoff(msg)

	case handoffFoundMsg:
		return m, m.handoffFound(msg)

	case handoffReadyMsg:
		return m, m.handoffReady(msg)

	case handoffDoneMsg:
		m.handoffDone(msg)
		return m, nil

	case home.CopyMsg:
		return m, m.copy(msg.Text, "")

	case workspace.CopyMsg:
		return m, m.copy(msg.Text, msg.Done)

	case copyDoneMsg:
		text, isErr := msg.done, false
		if text == "" {
			text = copiedMessage(msg.text)
		}
		if msg.err != nil {
			text, isErr = "copy failed: "+msg.err.Error(), true
		}
		if ws := m.current(); ws != nil {
			ws.SetMessage(text, isErr)
		} else {
			m.home.SetMessage(text, isErr)
		}
		return m, nil
	}
	// Check results, spinner ticks, cursor blinks.
	return m, m.home.Update(msg)
}

func (m *Model) copy(text, done string) tea.Cmd {
	if m.opts.Copy == nil {
		return nil
	}
	cp := m.opts.Copy
	return func() tea.Msg { return copyDoneMsg{text: text, done: done, err: cp(text)} }
}

// copiedMessage confirms a copy, summarising long or multi-line text.
func copiedMessage(text string) string {
	q := fmt.Sprintf("%q", text)
	if n := len([]rune(text)); n > 60 || len(q) > 70 {
		return fmt.Sprintf("copied %d characters", n)
	}
	return "copied " + q
}

func (m Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	// The quick switcher takes every key while open; ctrl+o opens it from
	// anywhere, also while a text input has focus (SPEC §6.2).
	if m.switcher != nil {
		return m, m.switcherKey(msg)
	}
	if key.Matches(msg, keys.Switch) {
		m.help = false
		m.openSwitcher()
		return m, nil
	}
	// ctrl+c cancels the visible view's running load; with nothing to
	// cancel it quits (SPEC §6.2). Home-screen checks are background work,
	// not a user operation.
	if key.Matches(msg, keys.Cancel) {
		if ws := m.current(); ws != nil && !m.help && ws.Cancel() {
			return m, nil
		}
		if m.current() == nil && !m.help && m.home.Cancel() {
			return m, nil
		}
		return m.quit()
	}
	if m.help {
		switch {
		case key.Matches(msg, keys.Help, keys.Esc, keys.Quit):
			m.help = false
		case key.Matches(msg, keys.Down):
			m.scrollHelp(1)
		case key.Matches(msg, keys.Up):
			m.scrollHelp(-1)
		case key.Matches(msg, keys.PageDown):
			m.scrollHelp(max(m.height/2, 1))
		case key.Matches(msg, keys.PageUp):
			m.scrollHelp(-max(m.height/2, 1))
		case key.Matches(msg, keys.Top):
			m.helpScroll = 0
		case key.Matches(msg, keys.Bottom):
			m.scrollHelp(1 << 20)
		}
		return m, nil
	}
	ws := m.current()
	// Focus rule: while a text input has focus, plain keys go to it.
	if ws == nil && m.home.Capturing() {
		return m, m.home.Update(msg)
	}
	if ws != nil && ws.Capturing() {
		return m, ws.Update(msg)
	}
	switch {
	case key.Matches(msg, keys.Quit):
		return m.quit()
	case key.Matches(msg, keys.Help):
		m.help, m.helpScroll = true, 0
		return m, nil
	case key.Matches(msg, keys.Home):
		m.goHome()
		return m, nil
	}
	if ws != nil {
		return m, ws.Update(msg)
	}
	return m, m.home.Update(msg)
}

// quit stops background work and closes every backend (waiting at most
// closeTimeout) before the program exits.
func (m Model) quit() (tea.Model, tea.Cmd) {
	m.home.Stop()
	m.pending.closeAll()
	var closers []workspace.Closer
	for _, ws := range m.workspaces {
		if c := ws.Closer(); c != nil {
			closers = append(closers, c)
		}
	}
	if len(closers) == 0 {
		return m, tea.Quit
	}
	return m, func() tea.Msg {
		closeAll(closers, closeTimeout)
		return tea.QuitMsg{}
	}
}

// closeAll runs the closers in parallel and waits at most d for them.
func closeAll(closers []workspace.Closer, d time.Duration) {
	var wg sync.WaitGroup
	for _, c := range closers {
		wg.Go(func() { _ = c() })
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(d):
	}
}

func (m *Model) goHome() {
	if ws := m.current(); ws != nil {
		ws.Hide()
	}
	m.active = ""
}

func (m *Model) current() *workspace.Model {
	if m.active == "" {
		return nil
	}
	return m.workspaces[m.active]
}

func (m *Model) open(name string) tea.Cmd {
	c, ok := m.home.Config().Lookup(name)
	if !ok || !c.Valid {
		return nil
	}
	ws, ok := m.workspaces[name]
	if !ok {
		ws = m.newWorkspace(*c, 0)
		m.workspaces[name] = ws
	}
	m.active = name
	m.touchRecent(name)
	m.log.Debug("open workspace", "conn", name)
	return ws.Show()
}

// newWorkspace builds the workspace and its tabs for c.
func (m *Model) newWorkspace(c config.Connection, tab int) *workspace.Model {
	tabs, closer := m.content(c)
	ws := workspace.New(m.theme, c, tab, tabs, closer)
	ws.SetSize(m.width, m.height)
	return ws
}

// content returns the tabs of a connection's workspace: real tabs where a
// milestone built them, placeholders elsewhere.
func (m *Model) content(c config.Connection) ([]workspace.Tab, workspace.Closer) {
	k := backend.KindOf(c.Type)
	if k == backend.KindKafka {
		var exportDir string
		if m.opts.HomeDir != "" {
			exportDir = filepath.Join(m.opts.HomeDir, "Downloads")
		}
		return kafkaws.New(kafkaws.Options{
			Theme:      m.theme,
			Conn:       c,
			Open:       m.opts.OpenKafka,
			Timeout:    m.home.Config().Defaults.Timeout,
			BufferSize: m.home.Config().Defaults.KafkaBuffer,
			Refresh:    m.home.Config().Defaults.Refresh,
			ExportDir:  exportDir,
			Home:       m.opts.HomeDir,
			Now:        m.opts.Now,
			Log:        m.log,
		})
	}
	if k == backend.KindRedis {
		o := redisws.Options{
			Theme:     m.theme,
			Conn:      c,
			Open:      m.opts.OpenRedis,
			Timeout:   m.home.Config().Defaults.Timeout,
			ScanLimit: m.home.Config().Defaults.RedisScanLimit,
			Separator: m.home.Config().Defaults.RedisSeparator,
			Log:       m.log,
			Now:       m.opts.Now,
			Refresh:   m.home.Config().Defaults.Refresh,
		}
		if m.opts.StateDir != "" {
			o.HistoryDir = filepath.Join(m.opts.StateDir, "history")
		}
		return redisws.New(o)
	}
	if k == backend.KindSQL {
		q := sqlws.QueryOptions{
			RowLimit: m.home.Config().Defaults.QueryRowLimit,
			Home:     m.opts.HomeDir,
			Now:      m.opts.Now,
		}
		if m.opts.StateDir != "" {
			q.HistoryDir = filepath.Join(m.opts.StateDir, "history")
		}
		return sqlws.New(sqlws.Options{
			Theme:   m.theme,
			Conn:    c,
			Open:    m.opts.OpenSQL,
			Timeout: m.home.Config().Defaults.Timeout,
			Query:   q,
			Refresh: m.home.Config().Defaults.Refresh,
			Log:     m.log,
		})
	}
	return workspace.Placeholders(m.theme, k), nil
}

// sameConn reports whether two configs of a connection are the same for
// its backend (the position in the file and mcp:, which only lode mcp
// reads, aside).
func sameConn(a, b config.Connection) bool {
	a.Index, a.Line, b.Index, b.Line = 0, 0, 0, 0
	a.MCP, b.MCP = false, false
	return reflect.DeepEqual(a, b)
}

// loadConfig reads the config file in a command; reload applies it.
func (m *Model) loadConfig(note string) tea.Cmd {
	load, path := m.opts.Reload, m.home.Config().Path
	return func() tea.Msg { return configLoadedMsg{cfg: load(path), note: note} }
}

func (m *Model) reload(cfg *config.Config, msg string) tea.Cmd {
	old := m.home.Config().Defaults
	cmds := []tea.Cmd{m.home.SetConfig(cfg)}
	for name, ws := range m.workspaces {
		c, ok := cfg.Lookup(name)
		switch {
		case !ok || !c.Valid || c.Type != ws.Conn().Type:
			// Removed, broken or another kind: close it.
			cmds = append(cmds, ws.Close())
			delete(m.workspaces, name)
			if m.active == name {
				m.active = ""
			}
		case !sameConn(ws.Conn(), *c) || cfg.Defaults.Timeout != old.Timeout || cfg.Defaults.Refresh != old.Refresh ||
			c.Type.IsSQL() && cfg.Defaults.QueryRowLimit != old.QueryRowLimit ||
			c.Type == config.TypeKafka && cfg.Defaults.KafkaBuffer != old.KafkaBuffer ||
			c.Type == config.TypeRedis && (cfg.Defaults.RedisScanLimit != old.RedisScanLimit || cfg.Defaults.RedisSeparator != old.RedisSeparator):
			// Changed (URL, password source, env, request timeout, row
			// limit, …): fresh tabs that reconnect lazily; the old backend
			// is closed.
			tabs, closer := m.content(*c)
			cmds = append(cmds, ws.Reset(*c, tabs, closer))
			m.log.Debug("workspace reset after config change", "conn", name)
		default:
			ws.SetConn(*c)
		}
	}
	if len(cfg.FileProblems()) == 0 {
		m.home.SetMessage(msg, false)
	}
	m.log.Debug("config reloaded", "path", cfg.Path, "connections", len(cfg.Connections), "problems", len(cfg.Problems))
	return tea.Batch(cmds...)
}

// resetForSecrets resets the open workspaces whose connection uses one of
// srcs: a check read new values for them, and the workspaces' backends
// hold the old ones. Like a config change, the reset gives fresh tabs that
// reconnect lazily with the new value.
func (m *Model) resetForSecrets(srcs []string) tea.Cmd {
	var cmds []tea.Cmd
	for name, ws := range m.workspaces {
		c := ws.Conn()
		if !slices.ContainsFunc(backend.SecretSources(&c), func(s string) bool { return slices.Contains(srcs, s) }) {
			continue
		}
		tabs, closer := m.content(c)
		cmds = append(cmds, ws.Reset(c, tabs, closer))
		m.log.Debug("workspace reset after secret change", "conn", name)
	}
	return tea.Batch(cmds...)
}

func (m *Model) editConfig() tea.Cmd {
	if m.opts.Editor == nil {
		return nil
	}
	path := m.home.Config().Path
	return func() tea.Msg {
		_, err := config.EnsureFile(path)
		return editorReadyMsg{path: path, err: err}
	}
}

// helpContent returns the help overlay's title and sections for the
// current screen.
func (m *Model) helpContent() (string, []components.HelpSection) {
	if ws := m.current(); ws != nil {
		return "lode · " + m.active, ws.HelpSections()
	}
	return "lode · connections", home.HelpSections()
}

// helpBox renders the help overlay for the terminal size.
func (m *Model) helpBox() (string, int) {
	title, sections := m.helpContent()
	return components.HelpBox(m.theme, title, sections, m.width-4, m.height, m.helpScroll)
}

// scrollHelp scrolls the help overlay by d rows, within its content.
func (m *Model) scrollHelp(d int) {
	_, maxScroll := m.helpBox()
	m.helpScroll = min(max(m.helpScroll+d, 0), maxScroll)
}

// View implements tea.Model.
func (m Model) View() string {
	if m.width <= 0 || m.height <= 0 {
		return ""
	}
	if m.width < MinWidth || m.height < MinHeight {
		return fmt.Sprintf("terminal too small (%d×%d); lode needs at least %d×%d", m.width, m.height, MinWidth, MinHeight)
	}
	var base string
	if ws := m.current(); ws != nil {
		st := m.home.Status(m.active)
		ws.SetStatus(st, m.home.Spinner())
		base = ws.View()
	} else {
		base = m.home.View()
	}
	switch {
	case m.switcher != nil:
		return components.Overlay(base, m.switcherBox(), m.width, m.height)
	case m.help:
		box, _ := m.helpBox()
		return components.Overlay(base, box, m.width, m.height)
	}
	return base
}

// SwitcherOpen reports whether the ctrl+o overlay is shown.
func (m Model) SwitcherOpen() bool { return m.switcher != nil }

// ActiveWorkspace returns the open workspace name ("" on the home screen).
func (m Model) ActiveWorkspace() string { return m.active }

// Workspace returns an open workspace.
func (m Model) Workspace(name string) *workspace.Model { return m.workspaces[name] }

// HelpOpen reports whether the help overlay is shown.
func (m Model) HelpOpen() bool { return m.help }

// Home returns the home screen model.
func (m Model) Home() *home.Model { return &m.home }
