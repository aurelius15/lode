package redisws

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/aurelius15/lode/internal/backend/redis"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/keys"
	"github.com/aurelius15/lode/internal/tui/session"
	"github.com/aurelius15/lode/internal/tui/theme"
	"github.com/aurelius15/lode/internal/tui/workspace"
)

// keyBigKeys opens the big keys view (SPEC §6.5).
var keyBigKeys = key.NewBinding(key.WithKeys("b"))

// infoMsg is the result of loading the Info tab.
type infoMsg struct {
	gen   int
	info  *redis.ServerInfo
	nodes []redis.Node
	err   error
}

// Info is the Redis Info tab (SPEC §6.5): a read-only, scrollable page of
// one server's INFO (in cluster mode the selected node's, n cycles) and the
// cluster topology, plus the big keys view (b). It loads when shown and
// on r; it does not auto-refresh.
type Info struct {
	theme   *theme.Theme
	conn    config.Connection
	sess    *Session
	sh      *shared
	log     *slog.Logger
	cluster bool

	node  string // the node asked for ("" = the first master)
	nodes []redis.Node
	info  *redis.ServerInfo // the last one loaded (kept when a reload fails)
	err   error             // the last load's error
	slot  session.Slot
	top   int

	lines  []string // rendered for width and DB
	width  int
	db     int
	height int

	big    *bigKeysView // nil when closed
	bigGen int

	spin     spinner.Model
	spinning bool
	note     string
	noteErr  bool
	active   bool
}

var _ workspace.Tab = (*Info)(nil)

// infoWheel is how many lines a wheel step scrolls.
const infoWheel = 3

// NewInfo returns the Info tab.
func NewInfo(o Options, sess *Session, sh *shared) *Info {
	sp := spinner.New(spinner.WithSpinner(spinner.MiniDot))
	sp.Style = o.Theme.Accent
	return &Info{theme: o.Theme, conn: o.Conn, sess: sess, sh: sh, log: o.Log, cluster: o.Conn.IsCluster(), spin: sp}
}

func (p *Info) setNote(s string, isErr bool) { p.note, p.noteErr = decode.SingleLine(s), isErr }

// Activate implements workspace.Tab: showing the tab reloads the page.
func (p *Info) Activate() tea.Cmd {
	p.active = true
	if p.slot.Busy {
		return nil
	}
	return p.withSpinner(p.load())
}

// Deactivate implements workspace.Tab: it stops loading and a running big
// keys scan (it keeps what it found), so nothing reads in the background.
func (p *Info) Deactivate() {
	p.active = false
	p.slot.Interrupt()
	if p.big != nil && p.big.running {
		p.stopBigKeys("stopped when the tab was hidden")
	}
}

// Cancel implements workspace.Tab: ctrl+c stops a big keys scan (keeping
// what it found) or the page's load.
func (p *Info) Cancel() bool {
	if p.big != nil && p.big.running {
		p.stopBigKeys("stopped early")
		return true
	}
	if p.slot.Stop() {
		p.setNote("cancelled — r retries", false)
		return true
	}
	return false
}

// Capturing implements workspace.Tab: the big keys filter takes plain
// keys.
func (p *Info) Capturing() bool { return p.big != nil && p.big.list.Filtering() }

// Key implements workspace.Tab.
func (p *Info) Key(msg tea.KeyMsg) (tea.Cmd, bool) {
	p.note = ""
	if p.big != nil {
		return p.bigKey(msg)
	}
	page := max(p.height-3, 1)
	switch {
	case key.Matches(msg, keys.Refresh):
		if p.slot.Busy {
			return nil, true
		}
		return p.withSpinner(p.load()), true
	case key.Matches(msg, keyBigKeys):
		return p.startBigKeys(), true
	case p.cluster && key.Matches(msg, keyNode):
		return p.nextNode(), true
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

// nextNode shows the next node's INFO (cluster mode).
func (p *Info) nextNode() tea.Cmd {
	if len(p.nodes) == 0 {
		p.setNote("the cluster's nodes are not known yet — r refreshes", false)
		return nil
	}
	i := slices.IndexFunc(p.nodes, func(n redis.Node) bool { return n.Addr == p.node })
	p.node = p.nodes[(i+1)%len(p.nodes)].Addr
	p.top = 0
	if p.slot.Busy {
		p.slot.Stop()
	}
	return p.withSpinner(p.load())
}

// Update implements workspace.Tab.
func (p *Info) Update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case spinner.TickMsg:
		if !p.busy() {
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
		if msg.nodes != nil {
			p.nodes = msg.nodes
		}
		if msg.err != nil {
			p.log.Debug("redis info failed", "conn", p.conn.Name, "action", "info")
			return nil
		}
		p.info = msg.info
		p.node = msg.info.Node
		return nil
	case bigKeysProgressMsg:
		return p.onBigKeysProgress(msg)
	case bigKeysDoneMsg:
		p.onBigKeysDone(msg)
		return nil
	case tea.MouseMsg:
		if p.big != nil {
			cmd, _ := p.big.list.Update(msg)
			return cmd
		}
		if msg.Action != tea.MouseActionPress {
			return nil
		}
		switch msg.Button {
		case tea.MouseButtonWheelUp:
			p.scroll(-infoWheel)
		case tea.MouseButtonWheelDown:
			p.scroll(infoWheel)
		}
		return nil
	}
	if p.big != nil {
		cmd, _ := p.big.list.Update(msg) // cursor blinks
		return cmd
	}
	return nil
}

func (p *Info) busy() bool { return p.slot.Busy || p.big != nil && p.big.running }

func (p *Info) withSpinner(cmd tea.Cmd) tea.Cmd {
	if p.spinning || !p.busy() {
		return cmd
	}
	p.spinning = true
	return tea.Batch(cmd, p.spin.Tick)
}

func (p *Info) load() tea.Cmd {
	ctx, gen := p.slot.Start()
	sess, node, cluster := p.sess, p.node, p.cluster
	return func() tea.Msg {
		msg := infoMsg{gen: gen}
		msg.err = sess.Do(ctx, func(ctx context.Context, b redis.Redis) error {
			if cluster {
				nodes, err := b.Nodes(ctx)
				if err != nil {
					return err
				}
				msg.nodes = nodes
			}
			var err error
			msg.info, err = b.Info(ctx, node)
			return err
		})
		return msg
	}
}

// View implements workspace.Tab.
func (p *Info) View(w, h int) string {
	if p.big != nil {
		return p.bigView(w, h)
	}
	cw := components.ContentWidth(w - 2)
	inner := max(h-2, 1)
	if p.width != cw || p.db != p.sh.db {
		p.width, p.db = cw, p.sh.db
		p.lines = p.render(cw)
	}
	p.height = h
	p.scroll(0) // clamp after a resize or reload
	end := min(p.top+inner, len(p.lines))
	title := "server info"
	if p.info != nil {
		if p.info.Node != "" {
			title += " · " + decode.SingleLine(p.info.Node)
		}
		if v := p.info.Version; v != "" {
			if !strings.HasPrefix(v, "valkey ") {
				v = "redis " + v
			}
			title += " · " + decode.SingleLine(v)
		}
	}
	if len(p.lines) > inner {
		title += fmt.Sprintf(" · lines %d–%d of %d", p.top+1, end, len(p.lines))
	}
	return components.Frame(p.theme, h, components.Pane{Title: title, Lines: p.lines[p.top:end], Width: w - 2})
}

// Status implements workspace.Tab.
func (p *Info) Status() (string, bool) {
	if p.big != nil {
		return p.bigStatus()
	}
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
	if p.big != nil {
		return p.bigHints()
	}
	hs := []components.Hint{{Key: "r", Desc: "refresh"}, {Key: "b", Desc: "big keys"}}
	if p.cluster {
		hs = append(hs, components.Hint{Key: "n", Desc: "node"})
	}
	return append(hs, components.Hint{Key: "y", Desc: "copy version"}, components.Hint{Key: "↑↓", Desc: "scroll"})
}

// Help implements workspace.Tab.
func (p *Info) Help() []components.HelpSection {
	if p.big != nil {
		return bigKeysHelp()
	}
	ks := []components.Hint{
		{Key: "r", Desc: "refresh (also when the tab is shown)"},
		{Key: "b", Desc: "big keys: sample keys with MEMORY USAGE"},
	}
	if p.cluster {
		ks = append(ks, components.Hint{Key: "n", Desc: "next node"})
	}
	ks = append(ks,
		components.Hint{Key: "y", Desc: "copy the version"},
		components.Hint{Key: "↑↓ pgup pgdn g G", Desc: "scroll"},
		components.Hint{Key: "esc", Desc: "back to connections"},
	)
	return []components.HelpSection{{Title: "Info", Keys: ks}}
}

// --- rendering ---

// infoLabel is the width of the labels.
const infoLabel = 15

// usageBarWidth is the width of the memory usage bar.
const usageBarWidth = 20

func (p *Info) render(w int) []string {
	th := p.theme
	if p.info == nil {
		if p.err != nil {
			var lines []string
			for _, l := range components.Wrap("could not load server info: "+errText(p.err)+" — r retries", w) {
				lines = append(lines, th.Error.Render(l))
			}
			return lines
		}
		return []string{th.Dim.Render("loading…")}
	}
	return infoLines(th, p.info, w, p.sh.db, p.cluster)
}

// infoLines renders the sections of a server's info; db is the
// workspace's database (highlighted in the keyspace).
func infoLines(th *theme.Theme, in *redis.ServerInfo, w, db int, cluster bool) []string {
	var lines []string
	section := func(title string) {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, th.Group.Render(title))
	}
	kv := func(label, value string) {
		vw := max(w-infoLabel, 1)
		for i, part := range components.Wrap(decode.SingleLine(value), vw) {
			if i == 0 {
				lines = append(lines, th.Dim.Render(components.PadRight(label, infoLabel))+part)
			} else {
				lines = append(lines, strings.Repeat(" ", infoLabel)+part)
			}
		}
	}
	indent := func(s string) { lines = append(lines, strings.Repeat(" ", infoLabel)+s) }

	section("SERVER")
	kv("version", in.Version)
	mode := orDash(in.Mode)
	if cluster && len(in.Topology) > 0 {
		masters, replicas := 0, 0
		for _, n := range in.Topology {
			if n.Role == redis.RoleMaster {
				masters++
			} else {
				replicas++
			}
		}
		mode += fmt.Sprintf(" · %s · %s", plural(int64(masters), "master", "masters"), plural(int64(replicas), "replica", "replicas"))
	}
	kv("mode", mode)
	if in.Node != "" {
		kv("node", in.Node)
	}
	switch in.Role {
	case redis.RoleReplica:
		role := "replica"
		if in.Primary != "" {
			role += " of " + in.Primary
		}
		if in.PrimaryLink != "" {
			role += " · link " + in.PrimaryLink
		}
		kv("role", role)
	default:
		role := orDash(in.Role)
		if len(in.Replicas) == 0 {
			role += " · no replicas"
		} else {
			role += " · " + plural(int64(len(in.Replicas)), "replica", "replicas")
		}
		kv("role", role)
		for _, r := range in.Replicas {
			s := decode.SingleLine(orDash(r.Addr)) + "  " + decode.SingleLine(r.State)
			if r.Offset >= 0 {
				s += " · offset " + commas(r.Offset)
			}
			if r.Lag >= 0 {
				s += fmt.Sprintf(" · lag %ds", r.Lag)
			}
			indent(components.Fit(s, max(w-infoLabel, 1)))
		}
	}
	kv("uptime", secondsText(in.Uptime))

	if cluster {
		section("CLUSTER")
		if in.TopologyErr != nil {
			lines = append(lines, failLines(th, in.TopologyErr, w)...)
		} else {
			lines = append(lines, topologyLines(th, in, w)...)
		}
	}

	section("MEMORY")
	kv("used", orDash(in.UsedMemoryHuman))
	if in.MaxMemory > 0 {
		kv("max", components.HumanBytes(in.MaxMemory)+" · policy "+orDash(in.MaxMemoryPolicy))
		lines = append(lines, th.Dim.Render(components.PadRight("usage", infoLabel))+memUsage(th, in.UsedMemory, in.MaxMemory))
	} else {
		kv("max", "no limit · policy "+orDash(in.MaxMemoryPolicy))
	}
	if in.Fragmentation >= 0 {
		kv("fragmentation", strconv.FormatFloat(in.Fragmentation, 'f', 2, 64))
	}

	section("THROUGHPUT")
	kv("ops/s", count(in.OpsPerSec))
	kv("clients", count(in.ConnectedClients)+" connected · "+count(in.BlockedClients)+" blocked")
	kv("hit ratio", hitRatio(in.Hits, in.Misses))
	kv("evicted", count(in.Evicted)+" keys")
	kv("expired", count(in.Expired)+" keys")

	section("KEYSPACE")
	if len(in.Keyspace) == 0 {
		lines = append(lines, th.Dim.Render("no keys"))
	}
	for _, d := range in.Keyspace {
		s := plural(d.Keys, "key", "keys") + " · " + commas(d.Expires) + " with a TTL"
		if d.AvgTTL > 0 {
			s += " · avg TTL " + secondsText(d.AvgTTL)
		}
		name := "db" + strconv.Itoa(d.DB)
		if d.DB == db {
			lines = append(lines, th.Accent.Render(components.PadRight("▸ "+name, infoLabel))+s)
			continue
		}
		lines = append(lines, th.Dim.Render(components.PadRight("  "+name, infoLabel))+s)
	}

	section("PERSISTENCE")
	rdb := "last save " + components.Unknown
	if !in.RDBLastSave.IsZero() {
		rdb = "last save " + in.RDBLastSave.Local().Format(time.DateTime)
	}
	if in.RDBStatus != "" {
		rdb += " · " + in.RDBStatus
	}
	if in.RDBChanges >= 0 {
		rdb += " · " + plural(in.RDBChanges, "change", "changes") + " since"
	}
	if in.RDBSaving {
		rdb += " · saving now"
	}
	kv("RDB", rdb)
	aof := "off"
	if in.AOFEnabled {
		aof = "on"
		if in.AOFStatus != "" {
			aof += " · " + in.AOFStatus
		}
		if in.AOFRewriting {
			aof += " · rewriting"
		}
	}
	kv("AOF", aof)
	return lines
}

// topologyLines lists the cluster's nodes: address, role, slots (or a
// replica's master) and health; the node shown is marked.
func topologyLines(th *theme.Theme, in *redis.ServerInfo, w int) []string {
	if len(in.Topology) == 0 {
		return []string{th.Dim.Render("no nodes reported")}
	}
	addrW, whereW := 0, 0
	where := make([]string, len(in.Topology))
	for i, n := range in.Topology {
		addrW = max(addrW, lipgloss.Width(decode.SingleLine(n.Addr)))
		where[i] = slotsText(n.Slots)
		if n.Role == redis.RoleReplica {
			where[i] = "→ " + n.Primary
		}
		where[i] = decode.SingleLine(where[i])
		whereW = max(whereW, lipgloss.Width(where[i]))
	}
	var lines []string
	for i, n := range in.Topology {
		mark := "  "
		if n.Addr == in.Node {
			mark = "▸ "
		}
		health := decode.SingleLine(orDash(n.Health))
		if health != "online" {
			health = th.Warn.Render(health)
		} else {
			health = th.Dim.Render(health)
		}
		line := mark + components.PadRight(decode.SingleLine(n.Addr), addrW) + "  " +
			components.PadRight(n.Role, 7) + "  " + components.PadRight(where[i], whereW) + "  " + health
		if n.Addr == in.Node {
			line = th.Accent.Render(mark) + line[len(mark):]
		}
		lines = append(lines, components.Fit(line, w))
	}
	return lines
}

// slotsText is "0-5460" or "0-99, 200-5460 (5,361 slots)".
func slotsText(rs []redis.SlotRange) string {
	if len(rs) == 0 {
		return "no slots"
	}
	parts := make([]string, len(rs))
	n := 0
	for i, r := range rs {
		n += r.To - r.From + 1
		if r.From == r.To {
			parts[i] = strconv.Itoa(r.From)
		} else {
			parts[i] = fmt.Sprintf("%d-%d", r.From, r.To)
		}
	}
	return strings.Join(parts, ", ") + " (" + commas(int64(n)) + " slots)"
}

func failLines(th *theme.Theme, err error, w int) []string {
	var lines []string
	for _, l := range components.Wrap("could not read: "+errText(err), w) {
		lines = append(lines, th.Error.Render(l))
	}
	return lines
}

// hitRatio is "99.6% · 5,185 hits · 21 misses".
func hitRatio(hits, misses int64) string {
	if hits < 0 || misses < 0 {
		return components.Unknown
	}
	if hits+misses == 0 {
		return components.Unknown + " · no reads yet"
	}
	r := float64(hits) / float64(hits+misses) * 100
	return fmt.Sprintf("%s%% · %s · %s", trimZero(strconv.FormatFloat(r, 'f', 1, 64)), plural(hits, "hit", "hits"), plural(misses, "miss", "misses"))
}

// memUsage renders "5.4 MB of 1 GB  ████░░░░░░░░░░░░░░░░  1%".
func memUsage(th *theme.Theme, used, limit int64) string {
	text := components.HumanBytes(used) + " of " + components.HumanBytes(limit)
	if used < 0 || limit <= 0 {
		return text
	}
	frac := min(float64(used)/float64(limit), 1)
	filled := int(frac*usageBarWidth + 0.5)
	if used > 0 && filled == 0 {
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
	return commas(n)
}
