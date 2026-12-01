package tui

import (
	"context"
	"errors"
	"fmt"
	"sync"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/handoff"
	"github.com/aurelius15/lode/internal/secret"
	"github.com/aurelius15/lode/internal/tui/workspace"
)

// SecretFunc resolves a connection's password source for a hand-off,
// through the same caching resolver as the backends. It runs in a
// tea.Cmd and may wait for a keychain prompt.
type SecretFunc func(ctx context.Context, c config.Connection) (secret.Value, error)

// ExecFunc hands the terminal to an external command; tea.Exec in the
// program, a recorder in tests.
type ExecFunc func(c tea.ExecCommand, fn tea.ExecCallback) tea.Cmd

// Messages of a hand-off (SPEC §6.7).
type (
	// handoffReadyMsg carries a prepared launch, or why there is none.
	handoffReadyMsg struct {
		conn   string
		tool   string
		launch *handoff.Launch
		err    error
	}
	// handoffDoneMsg says the tool exited.
	handoffDoneMsg struct {
		conn string
		tool string
		err  error
	}
)

// pendingLaunches are launches prepared (their temporary files written)
// but not handed the terminal yet. Quitting removes their files; a launch
// prepared after that is removed at once. Shared by the Model's copies.
type pendingLaunches struct {
	mu     sync.Mutex
	closed bool
	set    map[*handoff.Launch]struct{}
}

func newPendingLaunches() *pendingLaunches {
	return &pendingLaunches{set: map[*handoff.Launch]struct{}{}}
}

// add registers l; false when lode is quitting (the caller cleans up).
func (p *pendingLaunches) add(l *handoff.Launch) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	p.set[l] = struct{}{}
	return true
}

// remove forgets l (it was started or dropped).
func (p *pendingLaunches) remove(l *handoff.Launch) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.set, l)
}

// closeAll removes the temporary files of every pending launch and makes
// later ones clean up at once.
func (p *pendingLaunches) closeAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	for l := range p.set {
		_ = l.Cleanup()
	}
	clear(p.set)
}

// errQuitting is returned for a hand-off prepared while lode quits.
var errQuitting = errors.New("lode is quitting")

// handoffTool names the tool a hand-off request opens.
func handoffTool(c config.Connection, msg workspace.HandoffMsg) string {
	switch backend.KindOf(c.Type) {
	case backend.KindSQL:
		return handoff.ToolUsql
	case backend.KindRedis:
		return handoff.ToolRedisCLI
	default:
		if msg.Kcat == nil {
			return ""
		}
		return handoff.ToolKcat
	}
}

// handoff prepares a hand-off in a command: it checks that the tool is
// installed (before any password prompt), resolves the password and
// writes the tool's temporary files. Nothing blocks in Update.
func (m *Model) handoff(msg workspace.HandoffMsg) tea.Cmd {
	ws := m.workspaces[msg.Conn]
	if ws == nil || ws != m.current() {
		return nil
	}
	c := ws.Conn()
	tool := handoffTool(c, msg)
	if tool == "" {
		return nil
	}
	m.log.Debug("handoff requested", "conn", c.Name, "tool", tool)
	ws.SetMessage("starting "+tool+"…", false)
	env, resolve, pending := m.opts.Handoff, m.opts.Secret, m.pending
	return func() tea.Msg {
		out := handoffReadyMsg{conn: c.Name, tool: tool}
		if out.err = handoff.Installed(env, c.Type); out.err != nil {
			return out
		}
		var pw secret.Value
		if resolve != nil && c.PasswordSource() != "" {
			p, err := resolve(context.Background(), c)
			if err != nil {
				out.err = fmt.Errorf("password: %w", err)
				return out
			}
			pw = p
		}
		switch backend.KindOf(c.Type) {
		case backend.KindSQL:
			out.launch, out.err = handoff.Usql(env, &c, pw)
		case backend.KindRedis:
			out.launch, out.err = handoff.RedisCLI(env, &c, pw, msg.DB)
		default:
			out.launch, out.err = handoff.Kcat(env, &c, pw, *msg.Kcat)
		}
		if out.launch != nil {
			out.tool = out.launch.Tool
			if !pending.add(out.launch) {
				_ = out.launch.Cleanup()
				out.launch, out.err = nil, errQuitting
			}
		}
		return out
	}
}

// handoffReady starts a prepared tool, or reports why it cannot start.
// A launch for a workspace that is no longer shown is dropped (its
// temporary files removed).
func (m *Model) handoffReady(msg handoffReadyMsg) tea.Cmd {
	ws := m.workspaces[msg.conn]
	if msg.err != nil {
		m.log.Debug("handoff failed", "conn", msg.conn, "tool", msg.tool, "err", msg.err)
		if ws != nil {
			ws.SetMessage(msg.err.Error(), true)
		}
		return nil
	}
	l := msg.launch
	m.pending.remove(l)
	if ws == nil || ws != m.current() || m.switcher != nil {
		_ = l.Cleanup()
		if ws != nil {
			ws.SetMessage(msg.tool+" not started: the workspace was left", false)
		}
		return nil
	}
	m.log.Debug("handoff", "conn", msg.conn, "launch", l)
	exec := m.opts.Exec
	if exec == nil {
		exec = tea.Exec
	}
	conn, tool := msg.conn, l.Tool
	return exec(l, func(err error) tea.Msg {
		// tea.Exec skips Run when it cannot release the terminal; nothing
		// else would remove the temporary files then.
		_ = l.Cleanup()
		return handoffDoneMsg{conn: conn, tool: tool, err: err}
	})
}

// handoffDone reports how the tool ended.
func (m *Model) handoffDone(msg handoffDoneMsg) {
	m.log.Debug("handoff done", "conn", msg.conn, "tool", msg.tool, "err", msg.err)
	ws := m.workspaces[msg.conn]
	if ws == nil {
		return
	}
	if msg.err != nil {
		ws.SetMessage(msg.tool+": "+msg.err.Error(), true)
		return
	}
	ws.SetMessage("back from "+msg.tool, false)
}
