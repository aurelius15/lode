package tui

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/theme"
)

// switcher is the ctrl+o quick-switch overlay (SPEC §6.2): a fuzzy filter
// over the valid connections. Open workspaces stay alive, so switching
// keeps their state (SPEC §6.3).
type switcher struct {
	query   string
	sel     int // index into matches
	top     int // first match shown
	matches []switchEntry
}

// switchEntry is one connection in the overlay.
type switchEntry struct {
	conn    config.Connection
	open    bool  // a workspace is open
	current bool  // the workspace on screen
	hits    []int // matched rune positions in the name
	score   int
	order   int
}

// switchRows caps the rows of the overlay.
const switchRows = 12

// openSwitcher shows the overlay with every connection.
func (m *Model) openSwitcher() {
	m.switcher = &switcher{}
	m.filterSwitcher()
}

// switchOrder is the order without a query: workspaces shown most
// recently first (so ctrl+o enter goes back to the previous one), then the
// other connections in config order, the one on screen last.
func (m *Model) switchOrder() []switchEntry {
	cfg := m.home.Config()
	var out []switchEntry
	seen := map[string]bool{}
	add := func(c config.Connection) {
		if seen[c.Name] || !c.Valid {
			return
		}
		seen[c.Name] = true
		_, open := m.workspaces[c.Name]
		out = append(out, switchEntry{conn: c, open: open, current: c.Name == m.active})
	}
	for _, name := range m.recent {
		if c, ok := cfg.Lookup(name); ok && name != m.active {
			add(*c)
		}
	}
	for _, c := range cfg.Connections {
		if c.Name != m.active {
			add(c)
		}
	}
	if c, ok := cfg.Lookup(m.active); ok {
		add(*c)
	}
	for i := range out {
		out[i].order = i
	}
	return out
}

// filterSwitcher recomputes the matches for the query.
func (m *Model) filterSwitcher() {
	s := m.switcher
	all := m.switchOrder()
	q := strings.ToLower(strings.Join(strings.Fields(s.query), ""))
	s.matches = s.matches[:0]
	for _, e := range all {
		if q == "" {
			s.matches = append(s.matches, e)
			continue
		}
		// Positions refer to the name as it is drawn.
		if score, hits, ok := fuzzy(q, decode.SingleLine(e.conn.Name)); ok {
			e.score, e.hits = score+1000, hits // name matches first
			s.matches = append(s.matches, e)
			continue
		}
		// The type and env match too ("redis", "prod"), without highlight.
		extra := string(e.conn.Type) + " " + string(e.conn.Env)
		if e.conn.IsCluster() {
			extra += " cluster"
		}
		if score, _, ok := fuzzy(q, extra); ok {
			e.score = score
			s.matches = append(s.matches, e)
		}
	}
	if q != "" {
		slices.SortStableFunc(s.matches, func(a, b switchEntry) int {
			if a.score != b.score {
				return b.score - a.score
			}
			return a.order - b.order
		})
	}
	s.sel, s.top = 0, 0
}

// fuzzy matches q (lower-case, no spaces) as a subsequence of s, case-
// insensitively. Consecutive matches and matches at the start of a word
// score higher; it returns the matched rune positions.
func fuzzy(q, s string) (int, []int, bool) {
	if q == "" {
		return 0, nil, true
	}
	qr := []rune(q)
	// Lower-case rune by rune so positions stay those of s.
	sr := []rune(s)
	for i, r := range sr {
		sr[i] = unicode.ToLower(r)
	}
	hits := make([]int, 0, len(qr))
	score, qi, prev := 0, 0, -2
	for i, r := range sr {
		if qi == len(qr) {
			break
		}
		if r != qr[qi] {
			continue
		}
		score++
		if i == prev+1 {
			score += 5
		}
		if i == 0 || !unicode.IsLetter(sr[i-1]) && !unicode.IsDigit(sr[i-1]) {
			score += 3
		}
		hits = append(hits, i)
		prev = i
		qi++
	}
	if qi < len(qr) {
		return 0, nil, false
	}
	return score - hits[0], hits, true
}

// switcherKey handles a key while the overlay is open.
func (m *Model) switcherKey(msg tea.KeyMsg) tea.Cmd {
	s := m.switcher
	switch msg.Type {
	case tea.KeyEsc, tea.KeyCtrlO, tea.KeyCtrlC:
		m.switcher = nil
	case tea.KeyEnter:
		if s.sel >= len(s.matches) {
			return nil
		}
		name := s.matches[s.sel].conn.Name
		m.switcher = nil
		return m.switchTo(name)
	case tea.KeyUp, tea.KeyCtrlP, tea.KeyShiftTab:
		m.moveSwitcher(-1)
	case tea.KeyDown, tea.KeyCtrlN, tea.KeyTab:
		m.moveSwitcher(1)
	case tea.KeyPgUp:
		m.moveSwitcher(-switchRows)
	case tea.KeyPgDown:
		m.moveSwitcher(switchRows)
	case tea.KeyBackspace:
		if r := []rune(s.query); len(r) > 0 {
			s.query = string(r[:len(r)-1])
			m.filterSwitcher()
		}
	case tea.KeyCtrlU:
		s.query = ""
		m.filterSwitcher()
	case tea.KeyRunes, tea.KeySpace:
		s.query += decode.SingleLine(string(msg.Runes))
		m.filterSwitcher()
	}
	return nil
}

func (m *Model) moveSwitcher(d int) {
	s := m.switcher
	if len(s.matches) == 0 {
		return
	}
	s.sel = min(max(s.sel+d, 0), len(s.matches)-1)
}

// switchTo shows the workspace of name, hiding the one on screen; a
// workspace already open keeps its state.
func (m *Model) switchTo(name string) tea.Cmd {
	if c, ok := m.home.Config().Lookup(name); !ok || !c.Valid {
		return nil // removed or broken by a reload meanwhile
	}
	if cur := m.current(); cur != nil {
		if cur.Conn().Name == name {
			return nil
		}
		cur.Hide()
	}
	m.log.Debug("switch connection", "conn", name)
	return m.open(name)
}

// touchRecent moves name to the front of the recently shown workspaces.
func (m *Model) touchRecent(name string) {
	m.recent = slices.DeleteFunc(m.recent, func(n string) bool { return n == name })
	m.recent = slices.Insert(m.recent, 0, name)
}

// switcherBox renders the overlay for the terminal size.
func (m *Model) switcherBox() string {
	t := m.theme
	s := m.switcher
	// The help box style adds a border and one column of padding.
	inner := min(64, m.width-8)
	rows := min(switchRows, max(m.height-10, 3))
	if s.sel < s.top {
		s.top = s.sel
	}
	if s.sel >= s.top+rows {
		s.top = s.sel - rows + 1
	}
	lines := []string{
		components.Fit(t.Title.Render("switch connection"), inner),
		components.Fit(t.Key.Render("> ")+s.query+t.Accent.Render("▌"), inner),
		"",
	}
	if len(s.matches) == 0 {
		lines = append(lines, components.Fit(t.Dim.Render("no connection matches"), inner))
	}
	nameW := 0
	for _, e := range s.matches {
		nameW = max(nameW, lipgloss.Width(decode.SingleLine(e.conn.Name)))
	}
	nameW = min(nameW, max(inner-30, 8))
	for i := s.top; i < min(len(s.matches), s.top+rows); i++ {
		lines = append(lines, m.switchRow(t, s.matches[i], i == s.sel, nameW, inner))
	}
	footer := "enter open · esc close"
	if len(s.matches) > rows {
		footer = fmt.Sprintf("↑↓ %d–%d of %d · %s", s.top+1, min(len(s.matches), s.top+rows), len(s.matches), footer)
	}
	lines = append(lines, "", components.Fit(t.Dim.Render(footer), inner))
	for i, l := range lines {
		lines[i] = components.PadRight(l, inner)
	}
	return t.HelpBox.Render(strings.Join(lines, "\n"))
}

// switchRow is "▸ ● orders-prod   postgres  PROD  RO  open".
func (m *Model) switchRow(t *theme.Theme, e switchEntry, selected bool, nameW, w int) string {
	c := e.conn
	glyph, _ := m.home.Status(c.Name).Glyph(t, m.home.Spinner())
	name := decode.SingleLine(c.Name)
	var b strings.Builder
	for i, r := range []rune(name) {
		if slices.Contains(e.hits, i) {
			b.WriteString(t.Accent.Render(string(r)))
		} else {
			b.WriteRune(r)
		}
	}
	shown := b.String()
	if lipgloss.Width(name) > nameW {
		shown = components.Fit(name, nameW)
	}
	typ := string(c.Type)
	if c.IsCluster() {
		typ += " ⎈"
	}
	parts := []string{components.PadRight(shown, nameW), components.PadRight(typ, 10)}
	env := ""
	if c.Env != config.EnvNone {
		env = t.EnvBadge(c.Env).Render(strings.ToUpper(string(c.Env)))
	}
	parts = append(parts, components.PadRight(env, 5))
	ro := ""
	if c.IsReadOnly() {
		ro = "RO"
	}
	parts = append(parts, components.PadRight(ro, 2))
	switch {
	case e.current:
		parts = append(parts, t.Dim.Render("current"))
	case e.open:
		parts = append(parts, t.OK.Render("open"))
	}
	cursor := "  "
	if selected {
		cursor = t.Accent.Render("▸ ")
	}
	line := components.Fit(cursor+glyph+" "+strings.Join(parts, "  "), w)
	if selected {
		line = t.Selected.Render(components.PadRight(line, w))
	}
	return line
}
