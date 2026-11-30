// Package tui is lode's terminal UI. The root model routes between the
// connection picker (home) and open workspaces, and draws overlays.
package tui

import (
	"fmt"
	"log/slog"
	"os/exec"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/home"
	"github.com/aurelius15/lode/internal/tui/keys"
	"github.com/aurelius15/lode/internal/tui/theme"
	"github.com/aurelius15/lode/internal/tui/workspace"
)

// Minimum usable terminal size.
const (
	MinWidth  = 60
	MinHeight = 10
)

// Options configures the app.
type Options struct {
	Config *config.Config
	// Checker runs connection checks.
	Checker home.CheckFunc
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
	width, height int

	// initCmd starts the first checks. It is built in New because Init has a
	// value receiver and cannot keep state changes.
	initCmd tea.Cmd
}

type editorDoneMsg struct{ err error }

type copyDoneMsg struct {
	text string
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
	}
	if o.Open != "" {
		if c, ok := o.Config.Lookup(o.Open); ok && c.Valid {
			m.workspaces[c.Name] = workspace.New(t, *c, o.Tab)
			m.active = c.Name
		}
	}
	m.initCmd = m.home.CheckAll()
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
		if m.help {
			return m, nil
		}
		if ws := m.current(); ws != nil {
			return m, ws.Update(msg)
		}
		return m, m.home.Update(msg)

	case home.OpenMsg:
		return m, m.open(msg.Name)

	case workspace.GoHomeMsg:
		m.active = ""
		return m, nil

	case home.ReloadMsg:
		return m, m.reload("reloaded config")

	case home.EditConfigMsg:
		return m, m.editConfig()

	case editorDoneMsg:
		if msg.err != nil {
			m.home.SetMessage("editor: "+msg.err.Error(), true)
			return m, nil
		}
		return m, m.reload("config saved")

	case home.CopyMsg:
		if m.opts.Copy == nil {
			return m, nil
		}
		text, cp := msg.Text, m.opts.Copy
		return m, func() tea.Msg { return copyDoneMsg{text: text, err: cp(text)} }

	case copyDoneMsg:
		if msg.err != nil {
			m.home.SetMessage("copy failed: "+msg.err.Error(), true)
		} else {
			m.home.SetMessage(fmt.Sprintf("copied %q", msg.text), false)
		}
		return m, nil
	}
	// Check results, spinner ticks, cursor blinks.
	return m, m.home.Update(msg)
}

func (m Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	// ctrl+c: nothing cancellable runs in M1 (background checks are not a
	// user operation), so it always quits.
	if key.Matches(msg, keys.Cancel) {
		return m.quit()
	}
	if m.help {
		if key.Matches(msg, keys.Help, keys.Esc, keys.Quit) {
			m.help = false
		}
		return m, nil
	}
	ws := m.current()
	// Focus rule: while the filter has focus, plain keys go to it.
	if ws == nil && m.home.Filtering() {
		return m, m.home.Update(msg)
	}
	switch {
	case key.Matches(msg, keys.Quit):
		return m.quit()
	case key.Matches(msg, keys.Help):
		m.help = true
		return m, nil
	case key.Matches(msg, keys.Home):
		m.active = ""
		return m, nil
	}
	if ws != nil {
		return m, ws.Update(msg)
	}
	return m, m.home.Update(msg)
}

func (m Model) quit() (tea.Model, tea.Cmd) {
	m.home.Stop()
	return m, tea.Quit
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
	if _, ok := m.workspaces[name]; !ok {
		ws := workspace.New(m.theme, *c, 0)
		ws.SetSize(m.width, m.height)
		m.workspaces[name] = ws
	}
	m.active = name
	m.log.Debug("open workspace", "conn", name)
	return nil
}

func (m *Model) reload(msg string) tea.Cmd {
	cfg := m.opts.Reload(m.home.Config().Path)
	cmd := m.home.SetConfig(cfg)
	for name, ws := range m.workspaces {
		c, ok := cfg.Lookup(name)
		if !ok || !c.Valid || c.Type != ws.Conn().Type {
			delete(m.workspaces, name)
			if m.active == name {
				m.active = ""
			}
			continue
		}
		ws.SetConn(*c)
	}
	if len(cfg.FileProblems()) == 0 {
		m.home.SetMessage(msg, false)
	}
	m.log.Debug("config reloaded", "path", cfg.Path, "connections", len(cfg.Connections), "problems", len(cfg.Problems))
	return cmd
}

func (m *Model) editConfig() tea.Cmd {
	if m.opts.Editor == nil {
		return nil
	}
	path := m.home.Config().Path
	if _, err := config.EnsureFile(path); err != nil {
		m.home.SetMessage("cannot create config: "+err.Error(), true)
		return nil
	}
	return tea.ExecProcess(m.opts.Editor(path), func(err error) tea.Msg { return editorDoneMsg{err: err} })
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
	var sections []components.HelpSection
	title := "lode · connections"
	if ws := m.current(); ws != nil {
		st := m.home.Status(m.active)
		ws.SetStatus(st, m.home.Spinner())
		base = ws.View()
		sections = ws.HelpSections()
		title = "lode · " + m.active
	} else {
		base = m.home.View()
		sections = home.HelpSections()
	}
	if m.help {
		box := components.HelpBox(m.theme, title, sections, m.width-4)
		return components.Overlay(base, box, m.width, m.height)
	}
	return base
}

// ActiveWorkspace returns the open workspace name ("" on the home screen).
func (m Model) ActiveWorkspace() string { return m.active }

// Workspace returns an open workspace.
func (m Model) Workspace(name string) *workspace.Model { return m.workspaces[name] }

// HelpOpen reports whether the help overlay is shown.
func (m Model) HelpOpen() bool { return m.help }

// Home returns the home screen model.
func (m Model) Home() *home.Model { return &m.home }
