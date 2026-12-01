package sqlws

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/aurelius15/lode/internal/backend/sqldb"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/keys"
	"github.com/aurelius15/lode/internal/tui/session"
	"github.com/aurelius15/lode/internal/tui/theme"
	"github.com/aurelius15/lode/internal/tui/workspace"
)

// infoMsg is the result of loading the Info tab.
type infoMsg struct {
	gen  int
	info *sqldb.ServerInfo
	err  error
}

// Info is the SQL Info tab (SPEC §6.4): a read-only, scrollable page of
// server, connections, databases and settings. It loads when shown and on
// r; it does not auto-refresh.
type Info struct {
	theme *theme.Theme
	conn  config.Connection
	sess  *Session
	log   *slog.Logger

	info *sqldb.ServerInfo // the last one loaded (kept when a reload fails)
	err  error             // the last load's error
	slot session.Slot
	top  int

	lines  []string // rendered for width
	width  int
	height int

	spin     spinner.Model
	spinning bool
	note     string
	noteErr  bool
}

var _ workspace.Tab = (*Info)(nil)

// infoWheel is how many lines a wheel step scrolls.
const infoWheel = 3

// NewInfo returns the Info tab.
func NewInfo(o Options, sess *Session) *Info {
	sp := spinner.New(spinner.WithSpinner(spinner.MiniDot))
	sp.Style = o.Theme.Accent
	log := o.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Info{theme: o.Theme, conn: o.Conn, sess: sess, log: log, spin: sp}
}

// Activate implements workspace.Tab: showing the tab reloads it.
func (p *Info) Activate() tea.Cmd {
	if p.slot.Busy {
		return nil
	}
	return p.withSpinner(p.load())
}

// Deactivate implements workspace.Tab.
func (p *Info) Deactivate() { p.slot.Interrupt() }

// Cancel implements workspace.Tab: ctrl+c stops loading.
func (p *Info) Cancel() bool {
	if p.slot.Stop() {
		p.note, p.noteErr = "cancelled — r retries", false
		return true
	}
	return false
}

// Capturing implements workspace.Tab.
func (p *Info) Capturing() bool { return false }

// Key implements workspace.Tab.
func (p *Info) Key(msg tea.KeyMsg) (tea.Cmd, bool) {
	p.note = ""
	page := max(p.height-3, 1)
	switch {
	case key.Matches(msg, keys.Refresh):
		if p.slot.Busy {
			return nil, true
		}
		return p.withSpinner(p.load()), true
	case key.Matches(msg, keys.Copy):
		if p.info == nil || p.info.Version == "" {
			return nil, true
		}
		return copyCmd(p.info.Version), true
	case key.Matches(msg, keys.Up):
		p.scroll(-1)
	case key.Matches(msg, keys.Down):
		p.scroll(1)
	case key.Matches(msg, keys.PageUp):
		p.scroll(-page)
	case key.Matches(msg, keys.PageDown):
		p.scroll(page)
	case key.Matches(msg, keys.Top):
		p.top = 0
	case key.Matches(msg, keys.Bottom):
		p.scroll(len(p.lines))
	default:
		return nil, false
	}
	return nil, true
}

func (p *Info) scroll(d int) {
	p.top = max(min(p.top+d, len(p.lines)-max(p.height-2, 1)), 0)
}

// Update implements workspace.Tab.
func (p *Info) Update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case spinner.TickMsg:
		if !p.slot.Busy {
			p.spinning = false
			return nil
		}
		var cmd tea.Cmd
		p.spin, cmd = p.spin.Update(msg)
		return cmd
	case infoMsg:
		if !p.slot.Finish(msg.gen) {
			return nil
		}
		p.err = msg.err
		p.width = 0 // re-render
		if msg.err != nil {
			p.log.Debug("sql info failed", "conn", p.conn.Name, "err", msg.err)
			return nil
		}
		p.info = msg.info
		return nil
	case tea.MouseMsg:
		if msg.Action != tea.MouseActionPress {
			return nil
		}
		switch msg.Button {
		case tea.MouseButtonWheelUp:
			p.scroll(-infoWheel)
		case tea.MouseButtonWheelDown:
			p.scroll(infoWheel)
		}
	}
	return nil
}

func (p *Info) withSpinner(cmd tea.Cmd) tea.Cmd {
	if p.spinning || !p.slot.Busy {
		return cmd
	}
	p.spinning = true
	return tea.Batch(cmd, p.spin.Tick)
}

func (p *Info) load() tea.Cmd {
	ctx, gen := p.slot.Start()
	sess := p.sess
	return func() tea.Msg {
		msg := infoMsg{gen: gen}
		msg.err = sess.Do(ctx, func(ctx context.Context, db sqldb.SQL) error {
			var err error
			msg.info, err = db.Info(ctx)
			return err
		})
		return msg
	}
}

// View implements workspace.Tab.
func (p *Info) View(w, h int) string {
	cw := components.ContentWidth(w - 2)
	inner := max(h-2, 1)
	if p.width != cw {
		p.width = cw
		p.lines = p.render(cw)
	}
	p.height = h
	p.scroll(0) // clamp after a resize or reload
	end := min(p.top+inner, len(p.lines))
	title := "server info"
	if p.info != nil && p.info.ShortVersion != "" {
		title += " · " + string(p.conn.Type) + " " + decode.SingleLine(p.info.ShortVersion)
	}
	if len(p.lines) > inner {
		title += fmt.Sprintf(" · lines %d–%d of %d", p.top+1, end, len(p.lines))
	}
	return components.Frame(p.theme, h, components.Pane{Title: title, Lines: p.lines[p.top:end], Width: w - 2})
}

// Status implements workspace.Tab.
func (p *Info) Status() (string, bool) {
	switch {
	case p.slot.Busy:
		return fmt.Sprintf("%s loading server info… %s", p.spin.View(), p.slot.Elapsed().Round(100*time.Millisecond)), false
	case p.note != "":
		return p.note, p.noteErr
	case p.err != nil && p.info != nil:
		return "refresh failed: " + errText(p.err), true
	case p.err != nil:
		return "could not load server info: " + errText(p.err), true
	}
	return "", false
}

// Hints implements workspace.Tab.
func (p *Info) Hints() []components.Hint {
	return []components.Hint{{Key: "r", Desc: "refresh"}, {Key: "y", Desc: "copy version"}, {Key: "↑↓", Desc: "scroll"}}
}

// Help implements workspace.Tab.
func (p *Info) Help() []components.HelpSection {
	return []components.HelpSection{{Title: "Info", Keys: []components.Hint{
		{Key: "r", Desc: "refresh (also when the tab is shown)"},
		{Key: "y", Desc: "copy the version"},
		{Key: "↑↓ pgup pgdn g G", Desc: "scroll"},
		{Key: "esc", Desc: "back to connections"},
	}}}
}

// --- rendering ---

// infoLabel is the width of the labels in the server and connection
// sections.
const infoLabel = 12

// usageBarWidth is the width of the connection usage bar.
const usageBarWidth = 20

func (p *Info) render(w int) []string {
	th := p.theme
	if p.info == nil {
		switch {
		case p.err != nil:
			lines := []string{}
			for _, l := range components.Wrap("could not load server info: "+errText(p.err)+" — r retries", w) {
				lines = append(lines, th.Error.Render(l))
			}
			return lines
		default:
			return []string{th.Dim.Render("loading…")}
		}
	}
	return infoLines(th, p.info, w)
}

// infoLines renders the sections of a server's info.
func infoLines(th *theme.Theme, in *sqldb.ServerInfo, w int) []string {
	var lines []string
	section := func(title string) {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, th.Group.Render(title))
	}
	kv := func(label string, lw int, value string) {
		vw := max(w-lw, 1)
		for i, part := range components.Wrap(decode.SingleLine(value), vw) {
			if i == 0 {
				lines = append(lines, th.Dim.Render(components.PadRight(label, lw))+part)
			} else {
				lines = append(lines, strings.Repeat(" ", lw)+part)
			}
		}
	}
	fail := func(what string, err error) {
		if err == nil {
			return
		}
		text := "could not read"
		if what != "" {
			text += " " + what
		}
		for _, l := range components.Wrap(text+": "+errText(err), w) {
			lines = append(lines, th.Error.Render(l))
		}
	}

	section("SERVER")
	if in.ServerErr == nil {
		kv("version", infoLabel, in.Version)
		kv("uptime", infoLabel, humanDuration(in.Uptime))
	}
	fail("", in.ServerErr)
	if in.RoleErr == nil {
		role := in.Role
		switch {
		case in.Replicas == 1:
			role += " · 1 replica"
		case in.Replicas > 1:
			role += fmt.Sprintf(" · %d replicas", in.Replicas)
		case in.Replicas == 0:
			role += " · no replicas"
		}
		kv("role", infoLabel, role)
	}
	fail("the role", in.RoleErr)

	section("CONNECTIONS")
	if in.ConnectionsErr == nil {
		lines = append(lines, th.Dim.Render(components.PadRight("current", infoLabel))+usage(th, in.Connections, in.MaxConnections))
	}
	fail("", in.ConnectionsErr)

	title := "DATABASES"
	switch {
	case in.DatabaseCount > len(in.Databases):
		title += fmt.Sprintf(" · largest %d of %d", len(in.Databases), in.DatabaseCount)
	case len(in.Databases) > 0:
		title += fmt.Sprintf(" · %d", len(in.Databases))
	}
	if in.SizesApprox && len(in.Databases) > 0 {
		title += " · sizes ≈"
	}
	section(title)
	if in.DatabasesErr == nil {
		lines = append(lines, databaseLines(th, in, w)...)
	}
	fail("", in.DatabasesErr)

	section("SETTINGS")
	if in.SettingsErr == nil {
		lw := 0
		for _, s := range in.Settings {
			lw = max(lw, lipgloss.Width(decode.SingleLine(s.Name))+2)
		}
		for _, s := range in.Settings {
			kv(decode.SingleLine(s.Name), lw, s.Value)
		}
	}
	fail("", in.SettingsErr)
	return lines
}

// usage renders "42 of 100  ████████░░░░░░░░░░░░  42%".
func usage(th *theme.Theme, cur, limit int64) string {
	text := fmt.Sprintf("%s of %s", count(cur), count(limit))
	if cur < 0 || limit <= 0 {
		return text
	}
	frac := min(float64(cur)/float64(limit), 1)
	filled := int(frac*usageBarWidth + 0.5)
	if cur > 0 && filled == 0 {
		filled = 1
	}
	st := th.Accent
	switch {
	case frac >= 0.9:
		st = th.Error
	case frac >= 0.75:
		st = th.Warn
	}
	bar := st.Render(strings.Repeat("█", filled)) + th.Dim.Render(strings.Repeat("░", usageBarWidth-filled))
	return fmt.Sprintf("%s  %s  %d%%", text, bar, int(frac*100+0.5))
}

func count(n int64) string {
	if n < 0 {
		return components.Unknown
	}
	return strconv.FormatInt(n, 10)
}

// databaseLines lists database names and sizes, sizes aligned right.
func databaseLines(th *theme.Theme, in *sqldb.ServerInfo, w int) []string {
	if len(in.Databases) == 0 {
		return []string{th.Dim.Render("no databases visible to this user")}
	}
	nameW, sizeW := 0, 0
	sizes := make([]string, len(in.Databases))
	for i, d := range in.Databases {
		nameW = max(nameW, lipgloss.Width(decode.SingleLine(d.Name)))
		sizes[i] = components.HumanBytes(d.Size)
		sizeW = max(sizeW, lipgloss.Width(sizes[i]))
	}
	nameW = min(nameW, max(w-sizeW-2, 4))
	lines := make([]string, 0, len(in.Databases)+1)
	for i, d := range in.Databases {
		lines = append(lines, components.Fit(decode.SingleLine(d.Name), nameW)+"  "+components.Align(sizes[i], sizeW, true))
	}
	if in.SizesApprox {
		lines = append(lines, th.Dim.Render("≈ sizes from cached table statistics (information_schema.TABLES)"))
	}
	return lines
}
