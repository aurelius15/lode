package home

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/keys"
	"github.com/aurelius15/lode/internal/tui/status"
)

// sideKeyWidth is the width of the key column in the side panel.
const sideKeyWidth = 10

// View renders the whole home screen.
func (m *Model) View() string {
	if m.width <= 0 || m.height <= 0 {
		return ""
	}
	header := m.header()
	frameH := max(m.height-2, 2)
	lw, rw := m.paneWidths()
	panes := []components.Pane{{Title: "Connections", Lines: m.listLines(components.ContentWidth(lw)), Width: lw}}
	if m.sideVisible() {
		title, lines := m.sideLines(components.ContentWidth(rw), frameH-2)
		panes = append(panes, components.Pane{Title: title, Lines: lines, Width: rw})
	}
	frame := components.Frame(m.theme, frameH, panes...)
	base := header + "\n" + frame + "\n" + m.statusBar()
	if m.add != nil {
		return m.add.form.Over(base, m.width, m.height)
	}
	return base
}

func (m *Model) paneWidths() (left, right int) {
	if !m.sideVisible() {
		return m.width - 2, 0
	}
	return components.SplitWidths(m.width, SidePanelPct)
}

func (m *Model) header() string {
	t := m.theme
	st := t.Header(config.EnvNone)
	left := st.Bold(true).Render(" lode")
	n := len(m.cfg.Connections)
	parts := []string{plural(n, "connection")}
	if e := m.cfg.Count(config.SeverityError); e > 0 {
		parts = append(parts, plural(e, "config error"))
	}
	if w := m.cfg.Count(config.SeverityWarning); w > 0 {
		parts = append(parts, plural(w, "config warning"))
	}
	right := st.Render(strings.Join(parts, " · ") + " ")
	return components.Bar(st, m.width, left, right)
}

func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// listLines renders the filter row and the visible list rows.
func (m *Model) listLines(w int) []string {
	t := m.theme
	lines := []string{m.filter.View()}

	if len(m.rows) == 0 {
		switch {
		case m.filter.Value() != "":
			lines = append(lines, t.Dim.Render(fmt.Sprintf("no connections match %q", m.filter.Value())))
		case len(m.cfg.Connections) == 0:
			lines = append(lines, t.Dim.Render("no connections — press a to add one or e to edit the config"))
		}
		return lines
	}

	nameW := 12
	typeW := 8
	for _, r := range m.rows {
		if r.header {
			continue
		}
		nameW = max(nameW, lipgloss.Width(r.conn.Name))
		typeW = max(typeW, lipgloss.Width(typeLabel(r.conn)))
	}
	nameW = min(nameW, max(w/2, 12))

	end := min(m.offset+m.listHeight(), len(m.rows))
	for _, r := range m.rows[m.offset:end] {
		if r.header {
			lines = append(lines, t.Group.Render(r.kind.String()))
			continue
		}
		lines = append(lines, m.connLine(r.conn, w, nameW, typeW))
	}
	return lines
}

func (m *Model) connLine(c *config.Connection, w, nameW, typeW int) string {
	t := m.theme
	sel := c.Name == m.selected
	cursor := "  "
	if sel {
		cursor = "▸ "
	}
	st := m.statuses[c.Name]
	glyph, dotSt := st.Glyph(t, m.spinner.View())

	env := strings.ToUpper(string(c.Env))
	envCol := components.PadRight(env, 6)
	ro := ""
	if c.IsReadOnly() {
		ro = "RO"
	}
	if !c.Valid {
		ro = "invalid"
	}

	name := components.Fit(c.Name, nameW)
	typ := components.PadRight(typeLabel(c), typeW)
	if sel {
		// Render the selected row as one highlighted block; each piece
		// carries the background so inner resets do not break it.
		s := t.Selected
		rest := " " + name + "  " + typ + "  " + envCol + ro
		return s.Render(cursor) + dotSt.Inherit(s).Render(glyph) + s.Render(components.Fit(rest, max(w-3, 0)))
	}
	line := cursor + dotSt.Render(glyph) + " " + t.Text.Render(name) + "  " + t.Dim.Render(typ) + "  " +
		t.EnvBadge(c.Env).Render(envCol) + roStyle(m, c).Render(ro)
	return line
}

func roStyle(m *Model, c *config.Connection) lipgloss.Style {
	if !c.Valid {
		return m.theme.Warn
	}
	return m.theme.Dim
}

func typeLabel(c *config.Connection) string {
	if c.Type == "" {
		return "?"
	}
	if c.IsCluster() {
		return string(c.Type) + " ⎈"
	}
	return string(c.Type)
}

// sideLines renders the side panel for the highlighted connection.
func (m *Model) sideLines(w, h int) (string, []string) {
	t := m.theme
	c := m.Selected()
	var lines []string
	kv := func(k, v string) {
		first := true
		for _, l := range components.Wrap(v, max(w-sideKeyWidth, 1)) {
			key := ""
			if first {
				key = k
			}
			lines = append(lines, t.Dim.Render(components.PadRight(key, sideKeyWidth))+l)
			first = false
		}
	}
	title := "config"
	if c != nil {
		title = c.Name
		m.connDetails(c, w, kv, &lines)
	}

	if fp := m.cfg.FileProblems(); len(fp) > 0 {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, t.Group.Render("CONFIG FILE"))
		for _, p := range fp {
			lines = append(lines, problemLines(m, p, w)...)
		}
	}

	hints := []components.Hint{{Key: "enter", Desc: "open"}, {Key: "c", Desc: "check"}, {Key: "e", Desc: "edit config"}}
	if c == nil {
		hints = []components.Hint{{Key: "a", Desc: "add"}, {Key: "e", Desc: "edit config"}, {Key: "r", Desc: "reload"}}
	}
	hint := components.Hints(t, hints)
	if len(lines) > h-1 {
		lines = lines[:max(h-1, 0)]
	}
	for len(lines) < h-1 {
		lines = append(lines, "")
	}
	lines = append(lines, hint)
	return title, lines
}

func (m *Model) connDetails(c *config.Connection, w int, kv func(k, v string), lines *[]string) {
	t := m.theme
	typ := string(c.Type)
	if c.IsCluster() {
		typ += " (cluster)"
	}
	if typ == "" {
		typ = "?"
	}
	kv("type", typ)
	switch c.Type {
	case config.TypeKafka:
		if len(c.Brokers) > 0 {
			kv("brokers", strings.Join(c.Brokers, ", "))
		}
		kv("tls", yesNo(c.TLS))
		kv("sasl", saslLabel(c))
	default:
		if h := c.Host(); h != "" {
			kv("host", h)
		}
		if c.Type == config.TypeRedis {
			if !c.IsCluster() {
				kv("db", c.Database())
			}
			if u := c.ParsedURL(); u != nil {
				kv("tls", yesNo(strings.EqualFold(u.Scheme, "rediss")))
			}
		} else if db := c.Database(); db != "" {
			kv("database", db)
		}
		if u := c.UserSource(); u != "" {
			kv("user", u)
		}
	}
	kv("env", envLabel(c))
	kv("status", m.statusLabel(c))
	if st := m.statuses[c.Name]; st.State == status.Failed && st.Result.Err != nil {
		for _, l := range components.Wrap(st.Result.Err.Error(), max(w-sideKeyWidth, 1)) {
			*lines = append(*lines, strings.Repeat(" ", sideKeyWidth)+t.Error.Render(l))
		}
	}
	src := c.PasswordSource()
	if c.Type != config.TypeKafka || src != "" {
		pw := secret.Describe(src)
		if src == "" && c.URLHasPassword() {
			pw = "plain text in url (hidden)"
		}
		kv("password", pw)
	}
	if probs := m.cfg.ProblemsFor(c.Name); len(probs) > 0 {
		*lines = append(*lines, "")
		for _, p := range probs {
			*lines = append(*lines, problemLines(m, p, w)...)
		}
	}
}

func problemLines(m *Model, p config.Problem, w int) []string {
	st := m.theme.Warn
	prefix := "⚠ "
	if p.Severity == config.SeverityError {
		st = m.theme.Error
		prefix = "✕ "
	}
	msg := p.Msg
	if p.Line > 0 {
		msg = fmt.Sprintf("%s (line %d)", msg, p.Line)
	}
	var out []string
	for i, l := range components.Wrap(msg, max(w-2, 1)) {
		if i == 0 {
			out = append(out, st.Render(prefix+l))
		} else {
			out = append(out, st.Render("  "+l))
		}
	}
	return out
}

func (m *Model) statusLabel(c *config.Connection) string {
	t := m.theme
	st := m.statuses[c.Name]
	dot := st.Dot(t, m.spinner.View())
	switch st.State {
	case status.OK:
		parts := []string{dot + " ok"}
		if st.Result.Version != "" {
			parts = append(parts, st.Result.Version)
		}
		parts = append(parts, st.Result.LatencyString())
		return strings.Join(parts, "  ")
	case status.Failed:
		return dot + " " + t.Fail.Render("failed")
	case status.Checking:
		return dot + " checking…"
	case status.Invalid:
		return dot + " " + t.Warn.Render("invalid config")
	default:
		return dot + " not checked"
	}
}

func envLabel(c *config.Connection) string {
	env := string(c.Env)
	if env == "" {
		env = "none"
	}
	if c.IsReadOnly() {
		return env + " (read-only)"
	}
	return env
}

func saslLabel(c *config.Connection) string {
	mech := c.SASLMechanism()
	if c.SASL == nil {
		return mech
	}
	switch mech {
	case config.SASLAWSMSKIAM:
		var parts []string
		if c.SASL.Profile != "" {
			parts = append(parts, "profile "+c.SASL.Profile)
		}
		if c.SASL.Region != "" {
			parts = append(parts, c.SASL.Region)
		}
		if len(parts) > 0 {
			return mech + " (" + strings.Join(parts, ", ") + ")"
		}
	case config.SASLPlain, config.SASLScramSHA256, config.SASLScramSHA512:
		if c.SASL.Username != "" {
			return mech + " (" + c.SASL.Username + ")"
		}
	}
	return mech
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func (m *Model) statusBar() string {
	t := m.theme
	var left string
	switch {
	case m.pending > 0:
		done := m.total - m.pending
		left = fmt.Sprintf(" %s checking %d/%d · %s", m.spinner.View(), done, m.total,
			time.Since(m.started).Round(100*time.Millisecond))
	case m.message != "" && m.msgErr:
		left = " " + t.Error.Render(m.message)
	case m.message != "":
		left = " " + m.message
	}
	var hints []components.Hint
	switch {
	case m.add != nil:
		hints = []components.Hint{{Key: "ctrl+s", Desc: "save"}, {Key: "ctrl+t", Desc: "test"}, {Key: "esc", Desc: "close"}}
	case m.filter.Focused():
		hints = []components.Hint{{Key: "enter", Desc: "apply"}, {Key: "esc", Desc: "clear"}, {Key: "↑↓", Desc: "move"}}
	default:
		hints = []components.Hint{
			{Key: "/", Desc: "filter"}, {Key: "a", Desc: "add"}, {Key: "c", Desc: "check"}, {Key: "r", Desc: "reload"},
			{Key: "?", Desc: "help"}, {Key: "q", Desc: "quit"},
		}
	}
	return components.Bar(t.StatusBar, m.width, left, components.Hints(t, hints)+" ")
}

// HelpSections returns the help overlay content for the home screen.
func HelpSections() []components.HelpSection {
	return []components.HelpSection{
		{Title: "Navigation", Keys: []components.Hint{
			{Key: "↑↓ / j k", Desc: "move"},
			{Key: "pgup / pgdn", Desc: "page"},
			{Key: "g / G", Desc: "top / bottom"},
			{Key: "click / wheel", Desc: "select / scroll"},
		}},
		{Title: "Connections", Keys: []components.Hint{
			{Key: "enter", Desc: "open workspace"},
			{Key: "/", Desc: "filter (esc clears)"},
			{Key: "a", Desc: "add a connection"},
			{Key: "c", Desc: "check highlighted connection"},
			{Key: "r", Desc: "reload config and check all"},
			{Key: "e", Desc: "edit config in $EDITOR"},
			{Key: "y", Desc: "copy name"},
			{Key: "v", Desc: "toggle side panel"},
		}},
		{Title: "General", Keys: []components.Hint{
			components.HintFor(keys.Switch),
			{Key: "?", Desc: "toggle help"},
			{Key: "q / ctrl+c", Desc: "quit"},
		}},
	}
}
