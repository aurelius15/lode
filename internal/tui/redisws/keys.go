package redisws

import (
	"context"
	"errors"
	"fmt"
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
	"github.com/aurelius15/lode/internal/tui/components/confirm"
	"github.com/aurelius15/lode/internal/tui/components/splitlist"
	"github.com/aurelius15/lode/internal/tui/keys"
	"github.com/aurelius15/lode/internal/tui/session"
	"github.com/aurelius15/lode/internal/tui/theme"
	"github.com/aurelius15/lode/internal/tui/workspace"
)

// Keys tab keys (SPEC §6.5).
var (
	keyTree     = key.NewBinding(key.WithKeys("t"))
	keyTTL      = key.NewBinding(key.WithKeys("T"))
	keyDelete   = key.NewBinding(key.WithKeys("x"))
	keyDB       = key.NewBinding(key.WithKeys("D"))
	keyMore     = key.NewBinding(key.WithKeys("m"))
	keyExpand   = key.NewBinding(key.WithKeys("right"))
	keyCollapse = key.NewBinding(key.WithKeys("left"))
)

// Messages of the Keys tab's requests.
type (
	scanMsg struct {
		gen  int
		keys []string
		cur  redis.ScanCursor
		err  error
	}
	metaMsg struct {
		gen   int
		metas []redis.KeyMeta
		err   error
	}
	metaTick  struct{ seq int }
	valueTick struct{ seq int }
	valueMsg  struct {
		gen  int
		key  string
		v    redis.Value
		next redis.ValuePage
		err  error
	}
	viewPageMsg struct {
		gen  int
		key  string
		v    redis.Value
		next redis.ValuePage
		err  error
	}
	ttlDoneMsg struct {
		key string
		ttl time.Duration
		err error
	}
	deletedMsg struct {
		key string
		err error
	}
	dbSwitchedMsg struct {
		db  int
		err error
	}
)

type valueEntry struct {
	v    redis.Value
	next redis.ValuePage
	err  error
}

type dialogKind int

const (
	dlgNone dialogKind = iota
	dlgTTL
	dlgDelete
	dlgDB
)

// Row keys: keys and tree branches share the list.
const (
	keyRowPrefix    = "k\x00"
	branchRowPrefix = "b\x00"
)

// Keys is the Redis Keys tab (SPEC §6.5).
type Keys struct {
	theme    *theme.Theme
	opts     Options
	sess     *Session
	sh       *shared
	conn     config.Connection
	readOnly bool

	pattern  string
	keys     []string
	seen     map[string]bool
	labels   map[string]splitlist.Cell
	cur      redis.ScanCursor
	limit    int
	loaded   bool
	stopped  bool // ctrl+c stopped scanning; m continues
	dbGen    int
	scanSlot session.Slot

	meta     map[string]redis.KeyMeta
	metaSlot session.Slot
	metaSeq  int

	values  map[string]valueEntry
	valSlot session.Slot
	valSeq  int
	valKey  string

	tree bool
	open map[string]bool

	list splitlist.Model
	view *valueView

	dialog *confirm.Model
	dlg    dialogKind
	dlgKey string

	spin     spinner.Model
	spinning bool
	note     string
	noteErr  bool
	active   bool
	h        int
}

var (
	_ workspace.Tab     = (*Keys)(nil)
	_ workspace.Labeled = (*Keys)(nil)
)

// NewKeys returns the Keys tab.
func NewKeys(o Options, sess *Session, sh *shared) *Keys {
	t := o.Theme
	list := splitlist.New(t, []splitlist.Column{
		{Title: "key", Flex: true},
		{Title: "type", Max: 8},
		{Title: "TTL", Right: true},
		{Title: "size", Right: true},
	})
	list.SetExternalFilter(true)
	list.SetFilterHint("match pattern (glob), e.g. user:*")
	list.SetEmpty("connecting…")
	list.SetSize(120, 30) // until the first View; meta reads the rows on screen
	sp := spinner.New(spinner.WithSpinner(spinner.MiniDot))
	sp.Style = t.Accent
	return &Keys{
		theme:    t,
		opts:     o,
		sess:     sess,
		sh:       sh,
		conn:     o.Conn,
		readOnly: o.Conn.IsReadOnly(),
		pattern:  "*",
		seen:     map[string]bool{},
		labels:   map[string]splitlist.Cell{},
		limit:    o.ScanLimit,
		meta:     map[string]redis.KeyMeta{},
		values:   map[string]valueEntry{},
		open:     map[string]bool{},
		list:     list,
		spin:     sp,
		h:        30,
	}
}

// setNote sets the status-bar message, made safe for the terminal (notes
// quote key names, which may hold control bytes).
func (k *Keys) setNote(s string, isErr bool) { k.note, k.noteErr = decode.SingleLine(s), isErr }

// HeaderLabel implements workspace.Labeled: db0 or cluster.
func (k *Keys) HeaderLabel() string { return k.sh.label() }

// --- workspace.Tab ---

// Activate implements workspace.Tab: the first activation (and one after
// a DB switch elsewhere) scans; later ones resume interrupted requests.
func (k *Keys) Activate() tea.Cmd {
	k.active = true
	if k.dbGen != k.sh.gen || !k.loaded && !k.scanSlot.Busy && !k.stopped {
		if k.dbGen != k.sh.gen {
			k.setNote("switched to "+k.sh.label(), false)
		}
		return k.restart()
	}
	var cmds []tea.Cmd
	if k.scanSlot.Interrupted {
		cmds = append(cmds, k.scan())
	}
	k.valSlot.Interrupted, k.metaSlot.Interrupted = false, false
	cmds = append(cmds, k.scheduleMeta(), k.scheduleValue())
	if k.view != nil && k.view.slot.Interrupted {
		cmds = append(cmds, k.loadViewPage())
	}
	return k.withSpinner(tea.Batch(cmds...))
}

// Deactivate implements workspace.Tab.
func (k *Keys) Deactivate() {
	k.active = false
	k.scanSlot.Interrupt()
	k.metaSlot.Interrupt()
	k.valSlot.Interrupt()
	if k.view != nil {
		k.view.slot.Interrupt()
	}
}

// Cancel implements workspace.Tab: ctrl+c stops scanning and the loads
// of the visible view.
func (k *Keys) Cancel() bool {
	if k.view != nil {
		if k.view.slot.Stop() {
			k.view.err = errors.New("cancelled")
			return true
		}
		return false
	}
	cancelled := false
	if k.scanSlot.Stop() {
		cancelled, k.stopped = true, true
		if !k.loaded {
			k.list.SetEmpty("cancelled — r scans again")
		}
		k.setNote(fmt.Sprintf("scan stopped at %s keys — m continues, r starts over", commas(int64(len(k.keys)))), false)
	}
	if k.valSlot.Stop() && k.valKey != "" {
		cancelled = true
		k.values[k.valKey] = valueEntry{err: errCancelled}
	}
	k.metaSlot.Stop()
	return cancelled
}

// Capturing implements workspace.Tab.
func (k *Keys) Capturing() bool { return k.dialog != nil || k.list.Filtering() }

// Key implements workspace.Tab.
func (k *Keys) Key(msg tea.KeyMsg) (tea.Cmd, bool) {
	k.note = ""
	if k.dialog != nil {
		return k.dialogKey(msg), true
	}
	if k.view != nil {
		return k.viewKey(msg)
	}
	if !k.list.Filtering() {
		switch {
		case key.Matches(msg, keys.Enter), key.Matches(msg, keyExpand):
			return k.enter(key.Matches(msg, keyExpand)), true
		case key.Matches(msg, keyCollapse):
			k.collapse()
			return k.afterMove(""), true
		case key.Matches(msg, keyTree):
			return k.toggleTree(), true
		case key.Matches(msg, keyTTL):
			return k.openTTL(), true
		case key.Matches(msg, keyDelete):
			return k.openDelete(), true
		case key.Matches(msg, keyDB):
			return k.openDB(), true
		case key.Matches(msg, keyMore):
			return k.more(), true
		case key.Matches(msg, keys.Refresh):
			return k.restart(), true
		case key.Matches(msg, keys.Copy):
			if name, ok := k.selectedKey(); ok {
				return copyCmd(name), true
			}
			if p, ok := k.selectedBranch(); ok {
				return copyCmd(p), true
			}
			return nil, true
		}
	}
	prev := k.list.SelectedKey()
	cmd, ok := k.list.Update(msg)
	if !k.list.Filtering() {
		pat := strings.TrimSpace(k.list.FilterValue())
		if pat == "" {
			pat = "*"
		}
		if pat != k.pattern {
			k.pattern = pat
			return tea.Batch(cmd, k.restart()), true
		}
	}
	return tea.Batch(cmd, k.afterMove(prev)), ok
}

// Update implements workspace.Tab.
func (k *Keys) Update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case spinner.TickMsg:
		if !k.busy() {
			k.spinning = false
			return nil
		}
		var cmd tea.Cmd
		k.spin, cmd = k.spin.Update(msg)
		return cmd
	case scanMsg:
		return k.onScan(msg)
	case metaTick:
		if msg.seq != k.metaSeq {
			return nil
		}
		return k.loadMeta()
	case metaMsg:
		return k.onMeta(msg)
	case valueTick:
		if msg.seq != k.valSeq {
			return nil
		}
		return k.withSpinner(k.loadValue())
	case valueMsg:
		if !k.valSlot.Finish(msg.gen) {
			return nil
		}
		k.values[msg.key] = valueEntry{v: msg.v, next: msg.next, err: msg.err}
		if errors.Is(msg.err, redis.ErrNoKey) {
			m := k.meta[msg.key]
			m.Key, m.Type = msg.key, "none"
			k.meta[msg.key] = m
			k.rebuild()
		}
		return nil
	case viewPageMsg:
		return k.onViewPage(msg)
	case ttlDoneMsg:
		return k.onTTL(msg)
	case deletedMsg:
		return k.onDeleted(msg)
	case dbSwitchedMsg:
		if msg.err != nil {
			k.setNote("cannot switch to db"+strconv.Itoa(msg.db)+": "+errText(msg.err), true)
			return nil
		}
		k.sh.setDB(msg.db)
		cmd := k.restart()
		k.setNote("switched to "+k.sh.label(), false)
		return cmd
	case tea.MouseMsg:
		if k.dialog != nil {
			return nil
		}
		if k.view != nil {
			k.view.handle(msg)
			return k.viewMore()
		}
		prev := k.list.SelectedKey()
		cmd, _ := k.list.Update(msg)
		return tea.Batch(cmd, k.afterMove(prev))
	}
	if k.dialog != nil {
		_, cmd := k.dialog.Update(msg)
		return cmd
	}
	cmd, _ := k.list.Update(msg) // filter cursor blinks
	return cmd
}

// View implements workspace.Tab.
func (k *Keys) View(w, h int) string {
	k.h = h
	var base string
	if k.view != nil {
		base = k.view.render(w, h)
	} else {
		k.list.SetSize(w, h)
		base = k.list.View(k.title(), k.side)
	}
	if k.dialog != nil {
		return k.dialog.Over(base, w, h)
	}
	return base
}

// Status implements workspace.Tab.
func (k *Keys) Status() (string, bool) {
	if k.note != "" {
		return k.note, k.noteErr
	}
	if k.scanSlot.Busy {
		what := "scanning"
		if !k.loaded && len(k.keys) == 0 {
			what = "connecting"
		}
		return fmt.Sprintf("%s %s %s… %s · %s keys", k.spin.View(), what, decode.SingleLine(k.pattern),
			k.scanSlot.Elapsed().Round(100*time.Millisecond), commas(int64(len(k.keys)))), false
	}
	if k.view != nil && k.view.slot.Busy {
		return k.spin.View() + " loading…", false
	}
	if !k.loaded {
		return "", false
	}
	s := fmt.Sprintf("match %s · %s keys scanned", decode.SingleLine(k.pattern), commas(int64(len(k.keys))))
	switch {
	case k.cur.Done():
		s += " · complete"
	case k.capped():
		s += " · m scans more"
	case k.stopped:
		s += " · stopped, m continues"
	}
	return s, false
}

// Hints implements workspace.Tab.
func (k *Keys) Hints() []components.Hint {
	switch {
	case k.dialog != nil:
		return []components.Hint{{Key: "enter", Desc: "confirm"}, {Key: "esc", Desc: "cancel"}}
	case k.view != nil:
		return []components.Hint{{Key: "↑↓", Desc: "scroll"}, {Key: "y", Desc: "copy value"}, {Key: "esc", Desc: "back"}}
	case k.list.Filtering():
		return []components.Hint{{Key: "enter", Desc: "scan"}, {Key: "esc", Desc: "match all"}}
	}
	hs := []components.Hint{{Key: "enter", Desc: "value"}, {Key: "t", Desc: "tree/flat"}}
	if !k.readOnly {
		hs = append(hs, components.Hint{Key: "T", Desc: "TTL"}, components.Hint{Key: "x", Desc: "delete"})
	}
	if !k.sh.cluster {
		hs = append(hs, components.Hint{Key: "D", Desc: "db"})
	}
	if k.capped() || k.stopped && !k.cur.Done() {
		hs = append(hs, components.Hint{Key: "m", Desc: "scan more"})
	}
	return append(hs, components.Hint{Key: "/", Desc: "match"}, components.Hint{Key: "y", Desc: "copy key"}, components.Hint{Key: "u", Desc: "redis-cli"})
}

// Handoff implements workspace.Handoffer: `u` opens redis-cli on the
// connection and the selected database (SPEC §6.7).
func (k *Keys) Handoff() workspace.HandoffMsg { return workspace.HandoffMsg{DB: k.sh.db} }

// Help implements workspace.Tab.
func (k *Keys) Help() []components.HelpSection {
	if k.view != nil {
		return []components.HelpSection{{Title: "Value", Keys: []components.Hint{
			{Key: "↑↓ pgup pgdn g G", Desc: "scroll (more pages load at the end)"},
			{Key: "y", Desc: "copy the value (loaded items)"},
			{Key: "esc", Desc: "back to the keys"},
		}}}
	}
	ks := []components.Hint{
		{Key: "enter", Desc: "full value (tree: open branch)"},
		{Key: "/", Desc: "SCAN MATCH pattern (glob; esc: *)"},
		{Key: "t", Desc: "tree view by " + strconv.Quote(k.opts.Separator) + " / flat list"},
		{Key: "→ ←", Desc: "tree: open / close branch"},
	}
	if !k.readOnly {
		ks = append(ks,
			components.Hint{Key: "T", Desc: "set or remove the TTL"},
			components.Hint{Key: "x", Desc: "delete the key (UNLINK)"},
		)
	}
	if !k.sh.cluster {
		ks = append(ks, components.Hint{Key: "D", Desc: "switch database (0–15)"})
	}
	ks = append(ks,
		components.Hint{Key: "m", Desc: "scan more at the key limit"},
		components.Hint{Key: "< > / S", Desc: "sort column / direction (flat)"},
		components.Hint{Key: "↑↓ pgup pgdn g G", Desc: "move (more keys load at the end)"},
		components.Hint{Key: "v", Desc: "toggle side panel"},
		components.Hint{Key: "y", Desc: "copy key name"},
		components.Hint{Key: "r", Desc: "scan again"},
		components.Hint{Key: "esc", Desc: "back to connections"},
	)
	return []components.HelpSection{{Title: "Keys", Keys: ks}}
}

// --- scanning ---

func (k *Keys) busy() bool {
	return k.scanSlot.Busy || k.valSlot.Busy || k.view != nil && k.view.slot.Busy
}

func (k *Keys) withSpinner(cmd tea.Cmd) tea.Cmd {
	if k.spinning || !k.busy() {
		return cmd
	}
	k.spinning = true
	return tea.Batch(cmd, k.spin.Tick)
}

// capped reports whether the key limit stopped the scan.
func (k *Keys) capped() bool { return len(k.keys) >= k.limit && !k.cur.Done() }

// restart drops what was loaded and scans from the start.
func (k *Keys) restart() tea.Cmd {
	k.scanSlot.Stop()
	k.metaSlot.Stop()
	k.valSlot.Stop()
	k.keys, k.seen = nil, map[string]bool{}
	k.meta = map[string]redis.KeyMeta{}
	k.values = map[string]valueEntry{}
	k.cur = redis.ScanCursor{}
	k.limit = k.opts.ScanLimit
	k.loaded, k.stopped = false, false
	k.dbGen = k.sh.gen
	k.view = nil
	k.list.SetEmpty("scanning…")
	k.rebuild()
	return k.withSpinner(k.scan())
}

// more raises the key limit (at the cap) or resumes a stopped scan.
func (k *Keys) more() tea.Cmd {
	switch {
	case k.cur.Done() && k.loaded:
		k.setNote("the scan is complete", false)
		return nil
	case k.capped():
		k.limit += k.opts.ScanLimit
	}
	k.stopped = false
	return k.withSpinner(k.scan())
}

func (k *Keys) scan() tea.Cmd {
	want := min(scanCount, k.limit-len(k.keys))
	if want <= 0 || k.cur.Done() || k.scanSlot.Busy {
		return nil
	}
	ctx, gen := k.scanSlot.Start()
	sess, cur, pattern := k.sess, k.cur, k.pattern
	return func() tea.Msg {
		msg := scanMsg{gen: gen}
		msg.err = sess.Do(ctx, func(ctx context.Context, b redis.Redis) error {
			start := time.Now()
			c := cur
			for len(msg.keys) < want && !c.Done() {
				ks, next, err := b.Scan(ctx, c, pattern, scanCount)
				if err != nil {
					return err
				}
				msg.keys = append(msg.keys, ks...)
				c = next
				if time.Since(start) > ScanBudget {
					break
				}
			}
			msg.cur = c
			return nil
		})
		return msg
	}
}

func (k *Keys) onScan(msg scanMsg) tea.Cmd {
	if !k.scanSlot.Finish(msg.gen) {
		return nil
	}
	if msg.err != nil {
		k.setNote(errText(msg.err), true)
		if !k.loaded {
			k.list.SetEmpty("could not scan — r retries")
		}
		k.stopped = true
		return nil
	}
	prev := k.list.SelectedKey()
	k.loaded = true
	k.cur = msg.cur
	// Every key of the batch is kept, even past the limit: the cursor is
	// beyond them, so dropping them would lose them for "scan more".
	for _, name := range msg.keys {
		if !k.seen[name] {
			k.seen[name] = true
			k.keys = append(k.keys, name)
		}
	}
	if len(k.keys) == 0 && k.cur.Done() {
		k.list.SetEmpty("no keys match " + k.pattern)
	}
	k.rebuild()
	if k.capped() {
		k.setNote(fmt.Sprintf("loaded %s keys (redis_scan_limit) — m scans %s more", commas(int64(len(k.keys))), commas(int64(k.opts.ScanLimit))), false)
	}
	cmds := []tea.Cmd{k.maybeMore(), k.scheduleMeta()}
	if sel := k.list.SelectedKey(); sel != prev || !k.hasValue(sel) {
		cmds = append(cmds, k.scheduleValue())
	}
	return tea.Batch(cmds...)
}

// maybeMore scans the next page when the selection nears the end of the
// loaded rows (SPEC §6.5: page by page as the user scrolls).
func (k *Keys) maybeMore() tea.Cmd {
	if !k.active || k.scanSlot.Busy || !k.loaded || k.stopped || k.cur.Done() || len(k.keys) >= k.limit {
		return nil
	}
	pos, total := k.list.Position()
	if total-pos <= 2*k.list.PageSize() {
		return k.withSpinner(k.scan())
	}
	return nil
}

// afterMove follows a selection move: next scan page, meta of the rows on
// screen, the side panel.
func (k *Keys) afterMove(prev string) tea.Cmd {
	cmds := []tea.Cmd{k.maybeMore(), k.scheduleMeta()}
	if k.list.SelectedKey() != prev {
		cmds = append(cmds, k.scheduleValue())
	}
	return tea.Batch(cmds...)
}

// --- rows ---

func (k *Keys) rebuild() {
	var rows []splitlist.Row
	if k.tree {
		for _, r := range buildTree(k.keys, k.opts.Separator).rows(k.open) {
			indent := strings.Repeat("  ", r.depth)
			if r.branch {
				glyph := "+ "
				if r.open {
					glyph = "− "
				}
				text := decode.SingleLine(indent + glyph + r.label + "  (" + commas(int64(r.count)) + ")")
				rows = append(rows, splitlist.Row{Key: branchRowPrefix + r.prefix, Cells: []splitlist.Cell{
					{Text: text, Width: lipgloss.Width(text)},
				}})
				continue
			}
			text := decode.SingleLine(indent + "  " + r.label)
			rows = append(rows, k.keyRow(r.key, splitlist.Cell{Text: text, Width: lipgloss.Width(text)}))
		}
	} else {
		for _, name := range k.keys {
			rows = append(rows, k.keyRow(name, k.label(name)))
		}
	}
	k.list.SetRows(rows)
}

// label is a key's cell, made safe once per key.
func (k *Keys) label(name string) splitlist.Cell {
	if c, ok := k.labels[name]; ok {
		return c
	}
	text := decode.SingleLine(name)
	c := splitlist.Cell{Text: text, Sort: name, Width: lipgloss.Width(text)}
	if len(k.labels) > 4*max(k.limit, 1) {
		k.labels = map[string]splitlist.Cell{}
	}
	k.labels[name] = c
	return c
}

func cell(text string, sortKey any, dim bool) splitlist.Cell {
	text = decode.SingleLine(text)
	return splitlist.Cell{Text: text, Sort: sortKey, Dim: dim, Width: lipgloss.Width(text)}
}

func (k *Keys) keyRow(name string, label splitlist.Cell) splitlist.Row {
	m, ok := k.meta[name]
	cells := []splitlist.Cell{label}
	switch {
	case !ok:
	case m.Gone():
		cells[0].Dim = true
		cells = append(cells, cell("gone", nil, true))
	case m.Err != nil:
		cells = append(cells, cell("?", nil, true))
	default:
		ttl := cell(ttlText(m.TTL), int64(m.TTL), m.TTL < 0)
		if m.TTL < 0 {
			ttl.Sort = nil
		}
		size := cell(components.HumanBytes(m.Size), m.Size, m.Size < 0)
		if m.Size < 0 {
			size.Sort = nil
		}
		cells = append(cells, cell(typeText(m.Type), typeText(m.Type), false), ttl, size)
	}
	return splitlist.Row{Key: keyRowPrefix + name, Cells: cells}
}

func (k *Keys) selectedKey() (string, bool) {
	return strings.CutPrefix(k.list.SelectedKey(), keyRowPrefix)
}

func (k *Keys) selectedBranch() (string, bool) {
	return strings.CutPrefix(k.list.SelectedKey(), branchRowPrefix)
}

func (k *Keys) title() string {
	if !k.loaded && len(k.keys) == 0 {
		return "keys · match " + decode.SingleLine(k.pattern)
	}
	t := fmt.Sprintf("keys · match %s · %s scanned", decode.SingleLine(k.pattern), commas(int64(len(k.keys))))
	switch {
	case k.capped():
		t += " · limit"
	case !k.cur.Done():
		t += " · more"
	}
	if k.tree {
		t += " · tree"
	}
	return t
}

// --- tree ---

func (k *Keys) toggleTree() tea.Cmd {
	sel, isKey := k.selectedKey()
	k.tree = !k.tree
	k.list.SetSortable(!k.tree)
	if k.tree && isKey {
		// Open the branches down to the selected key.
		p := ""
		for {
			seg, rest, ok := strings.Cut(strings.TrimPrefix(sel, p), k.opts.Separator)
			if !ok || rest == "" && seg == "" {
				break
			}
			p += seg + k.opts.Separator
			k.open[p] = true
		}
	}
	k.rebuild()
	if isKey {
		k.list.Select(keyRowPrefix + sel)
	}
	return k.afterMove("")
}

func (k *Keys) enter(expandOnly bool) tea.Cmd {
	if p, ok := k.selectedBranch(); ok {
		k.open[p] = !k.open[p] || expandOnly
		k.rebuild()
		return k.afterMove("")
	}
	if expandOnly {
		return nil
	}
	name, ok := k.selectedKey()
	if !ok {
		return nil
	}
	var meta *redis.KeyMeta
	if m, ok := k.meta[name]; ok {
		meta = &m
	}
	vv := newValueView(k.theme, name, meta)
	if e, ok := k.values[name]; ok && e.err == nil {
		vv.add(e.v, e.next)
	}
	k.view = vv
	return k.viewMore()
}

// collapse closes the selected open branch, or the branch holding the
// selection (and selects it).
func (k *Keys) collapse() {
	if !k.tree {
		return
	}
	sel := k.list.SelectedKey()
	if p, ok := strings.CutPrefix(sel, branchRowPrefix); ok && k.open[p] {
		k.open[p] = false
		k.rebuild()
		return
	}
	name := strings.TrimPrefix(strings.TrimPrefix(sel, branchRowPrefix), keyRowPrefix)
	parent := ""
	for p, open := range k.open {
		if open && p != name && strings.HasPrefix(name, p) && len(p) > len(parent) {
			parent = p
		}
	}
	if parent == "" {
		return
	}
	k.open[parent] = false
	k.rebuild()
	k.list.Select(branchRowPrefix + parent)
}

// --- meta (TYPE, PTTL, MEMORY USAGE of the rows on screen) ---

func (k *Keys) scheduleMeta() tea.Cmd {
	k.metaSeq++
	seq := k.metaSeq
	return tea.Tick(MetaDelay, func(time.Time) tea.Msg { return metaTick{seq: seq} })
}

func (k *Keys) loadMeta() tea.Cmd {
	if !k.active {
		return nil
	}
	var need []string
	for _, rk := range k.list.Visible() {
		if name, ok := strings.CutPrefix(rk, keyRowPrefix); ok {
			if _, ok := k.meta[name]; !ok {
				need = append(need, name)
			}
		}
	}
	if len(need) == 0 {
		return nil
	}
	ctx, gen := k.metaSlot.Start()
	sess := k.sess
	return func() tea.Msg {
		msg := metaMsg{gen: gen}
		msg.err = sess.Do(ctx, func(ctx context.Context, b redis.Redis) error {
			var err error
			msg.metas, err = b.Meta(ctx, need)
			return err
		})
		return msg
	}
}

func (k *Keys) onMeta(msg metaMsg) tea.Cmd {
	if !k.metaSlot.Finish(msg.gen) {
		return nil
	}
	if msg.err != nil {
		k.setNote("cannot read key types: "+errText(msg.err), true)
		return nil
	}
	for _, m := range msg.metas {
		k.meta[m.Key] = m
	}
	k.rebuild()
	// The view may have moved meanwhile.
	return k.scheduleMeta()
}

// --- side panel ---

func (k *Keys) hasValue(rowKey string) bool {
	name, ok := strings.CutPrefix(rowKey, keyRowPrefix)
	if !ok {
		return true
	}
	_, ok = k.values[name]
	return ok
}

func (k *Keys) scheduleValue() tea.Cmd {
	k.valSeq++
	seq := k.valSeq
	return tea.Tick(DetailDelay, func(time.Time) tea.Msg { return valueTick{seq: seq} })
}

func (k *Keys) loadValue() tea.Cmd {
	name, ok := k.selectedKey()
	if !ok || !k.active || !k.list.SideVisible() || k.view != nil {
		return nil
	}
	if e, ok := k.values[name]; ok && e.err == nil {
		return nil
	}
	page := redis.ValuePage{}
	if m, ok := k.meta[name]; ok && m.Err == nil && !m.Gone() {
		page.Type = m.Type
	}
	if page.Type == redis.TypeStream {
		page.Count = redis.StreamPreview
	}
	ctx, gen := k.valSlot.Start()
	k.valKey = name
	sess := k.sess
	return func() tea.Msg {
		msg := valueMsg{gen: gen, key: name}
		msg.err = sess.Do(ctx, func(ctx context.Context, b redis.Redis) error {
			var err error
			msg.v, msg.next, err = b.Value(ctx, name, page)
			return err
		})
		return msg
	}
}

func (k *Keys) side(w, h int) (string, []string) {
	th := k.theme
	if p, ok := k.selectedBranch(); ok {
		n := 0
		for _, name := range k.keys {
			if strings.HasPrefix(name, p) {
				n++
			}
		}
		return decode.SingleLine(p), []string{
			plural(int64(n), "key", "keys") + " loaded under " + decode.SingleLine(p),
			th.Dim.Render("enter / → opens, ← closes the branch"),
		}
	}
	name, ok := k.selectedKey()
	if !ok {
		return "key", nil
	}
	title := decode.SingleLine(name)
	var meta *redis.KeyMeta
	if m, ok := k.meta[name]; ok {
		meta = &m
	}
	e, ok := k.values[name]
	switch {
	case !ok:
		return title, []string{th.Dim.Render("loading…")}
	case e.err != nil:
		var lines []string
		if e.v.Type != "" && e.v.Type != "none" {
			lines = append(lines, typeText(e.v.Type))
		}
		for _, l := range components.Wrap(errText(e.err), w) {
			lines = append(lines, th.Error.Render(l))
		}
		return title, lines
	}
	lines := []string{valueSummary(e.v, meta)}
	body := valueLines(th, e.v, e.v.Items, w, false)
	shown := int64(len(e.v.Items))
	more := ""
	switch e.v.Type {
	case redis.TypeString, redis.TypeJSON:
	default:
		if e.v.Total > shown {
			more = fmt.Sprintf("%s of %s shown · enter shows all", commas(shown), commas(e.v.Total))
		}
	}
	room := h - 1
	if more != "" {
		room--
	}
	if len(body) > room {
		cut := len(body) - room + 1
		body = append(body[:max(room-1, 0)], th.Dim.Render(fmt.Sprintf("… %d more lines · enter shows all", cut)))
		more = ""
	}
	lines = append(lines, body...)
	if more != "" {
		lines = append(lines, th.Dim.Render(more))
	}
	return title, lines
}

// --- value view ---

func (k *Keys) viewKey(msg tea.KeyMsg) (tea.Cmd, bool) {
	vv := k.view
	switch {
	case key.Matches(msg, keys.Esc):
		vv.slot.Stop()
		k.view = nil
		return k.afterMove(""), true
	case key.Matches(msg, keys.Copy):
		if s, ok := valueText(k.theme, vv.first, vv.items); ok {
			return copyCmd(s), true
		}
		k.setNote("nothing to copy yet", false)
		return nil, true
	}
	vv.handle(msg)
	return k.viewMore(), true
}

// viewMore loads the next page when the value view nears its end.
func (k *Keys) viewMore() tea.Cmd {
	vv := k.view
	if vv == nil || vv.slot.Busy {
		return nil
	}
	if vv.first.Type == "" && vv.err == nil || vv.wantsMore(k.h) {
		return k.withSpinner(k.loadViewPage())
	}
	return nil
}

func (k *Keys) loadViewPage() tea.Cmd {
	vv := k.view
	page := vv.next
	if vv.first.Type == "" {
		page = redis.ValuePage{}
		if vv.meta != nil && vv.meta.Err == nil && !vv.meta.Gone() {
			page.Type = vv.meta.Type
		}
	}
	page.Count = redis.DefaultPage
	ctx, gen := vv.slot.Start()
	sess, name := k.sess, vv.key
	return func() tea.Msg {
		msg := viewPageMsg{gen: gen, key: name}
		msg.err = sess.Do(ctx, func(ctx context.Context, b redis.Redis) error {
			var err error
			msg.v, msg.next, err = b.Value(ctx, name, page)
			return err
		})
		return msg
	}
}

func (k *Keys) onViewPage(msg viewPageMsg) tea.Cmd {
	vv := k.view
	if vv == nil || vv.key != msg.key || !vv.slot.Finish(msg.gen) {
		return nil
	}
	if msg.err != nil {
		vv.err = msg.err
		// Before the first page the error replaces "loading…"; later it
		// is a line below what is loaded.
		vv.dirty = vv.dirty || vv.first.Type == ""
		return nil
	}
	vv.add(msg.v, msg.next)
	return k.viewMore()
}

// --- TTL, delete, DB ---

func (k *Keys) openTTL() tea.Cmd {
	if k.readOnly {
		k.setNote(readOnlyNote("setting TTLs"), true)
		return nil
	}
	name, ok := k.selectedKey()
	if !ok {
		return nil
	}
	cur := ""
	if m, ok := k.meta[name]; ok && m.TTL >= 0 {
		cur = ttlText(m.TTL)
	}
	d := confirm.New(k.theme, confirm.Options{
		Kind:  confirm.Input,
		Title: "TTL of " + name,
		Body:  []string{"30s, 15m, 2h, 1d or seconds; 0 removes the TTL (PERSIST)"},
		Verb:  "set",
		Value: cur,
	})
	k.dialog, k.dlg, k.dlgKey = &d, dlgTTL, name
	return d.Focus()
}

func (k *Keys) openDelete() tea.Cmd {
	if k.readOnly {
		k.setNote(readOnlyNote("deleting keys"), true)
		return nil
	}
	name, ok := k.selectedKey()
	if !ok {
		return nil
	}
	o := confirm.Options{
		Kind:   confirm.YesNo,
		Title:  "Delete " + name + "?",
		Body:   []string{"UNLINK removes the key and its value; this cannot be undone."},
		Verb:   "delete",
		Danger: true,
	}
	if k.conn.Env == config.EnvProd {
		o.Kind, o.Expect = confirm.Typed, name
	}
	d := confirm.New(k.theme, o)
	k.dialog, k.dlg, k.dlgKey = &d, dlgDelete, name
	return d.Focus()
}

func (k *Keys) openDB() tea.Cmd {
	if k.sh.cluster {
		k.setNote("cluster mode has only DB 0", false)
		return nil
	}
	d := confirm.New(k.theme, confirm.Options{
		Kind:  confirm.Input,
		Title: "Switch database",
		Body:  []string{"database number, 0–15 (the Console follows)"},
		Verb:  "switch",
		Value: strconv.Itoa(k.sh.db),
	})
	k.dialog, k.dlg = &d, dlgDB
	return d.Focus()
}

func (k *Keys) dialogKey(msg tea.KeyMsg) tea.Cmd {
	res, cmd := k.dialog.Update(msg)
	switch res {
	case confirm.Cancelled:
		k.dialog, k.dlg = nil, dlgNone
		return nil
	case confirm.Confirmed:
		value, kind, name := k.dialog.Value(), k.dlg, k.dlgKey
		k.dialog, k.dlg = nil, dlgNone
		switch kind {
		case dlgTTL:
			ttl, err := redis.ParseTTL(value)
			if err != nil {
				k.setNote(err.Error(), true)
				return nil
			}
			return k.act(func(ctx context.Context, b redis.Redis) tea.Msg {
				return ttlDoneMsg{key: name, ttl: ttl, err: b.SetTTL(ctx, name, ttl)}
			}, func(err error) tea.Msg { return ttlDoneMsg{key: name, err: err} })
		case dlgDelete:
			return k.act(func(ctx context.Context, b redis.Redis) tea.Msg {
				return deletedMsg{key: name, err: b.Delete(ctx, name)}
			}, func(err error) tea.Msg { return deletedMsg{key: name, err: err} })
		case dlgDB:
			db, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil || db < 0 || db > 15 {
				k.setNote("the database must be a number from 0 to 15", true)
				return nil
			}
			return k.act(func(ctx context.Context, b redis.Redis) tea.Msg {
				return dbSwitchedMsg{db: db, err: b.SelectDB(ctx, db)}
			}, func(err error) tea.Msg { return dbSwitchedMsg{db: db, err: err} })
		}
	}
	return cmd
}

// act runs a key change on the backend; fail builds the message when the
// backend cannot be reached.
func (k *Keys) act(fn func(ctx context.Context, b redis.Redis) tea.Msg, fail func(error) tea.Msg) tea.Cmd {
	sess := k.sess
	return func() tea.Msg {
		var out tea.Msg
		err := sess.Do(context.Background(), func(ctx context.Context, b redis.Redis) error {
			out = fn(ctx, b)
			return nil
		})
		if err != nil {
			return fail(err)
		}
		return out
	}
}

func (k *Keys) onTTL(msg ttlDoneMsg) tea.Cmd {
	if msg.err != nil {
		k.setNote("cannot set the TTL of "+msg.key+": "+errText(msg.err), true)
		return nil
	}
	if msg.ttl == 0 {
		k.setNote("removed the TTL of "+msg.key, false)
	} else {
		k.setNote("TTL of "+msg.key+" set to "+ttlText(msg.ttl), false)
	}
	delete(k.meta, msg.key)
	delete(k.values, msg.key)
	k.rebuild()
	return tea.Batch(k.scheduleMeta(), k.scheduleValue())
}

func (k *Keys) onDeleted(msg deletedMsg) tea.Cmd {
	if msg.err != nil && !errors.Is(msg.err, redis.ErrNoKey) {
		k.setNote("cannot delete "+msg.key+": "+errText(msg.err), true)
		return nil
	}
	if msg.err != nil {
		k.setNote(msg.key+" was already gone", false)
	} else {
		k.setNote("deleted "+msg.key, false)
	}
	pos, _ := k.list.Position()
	for i, name := range k.keys {
		if name == msg.key {
			k.keys = append(k.keys[:i:i], k.keys[i+1:]...)
			break
		}
	}
	delete(k.meta, msg.key)
	delete(k.values, msg.key)
	k.rebuild()
	// Keep the selection where the deleted row was.
	if _, total := k.list.Position(); total > 0 {
		k.list.Select(k.list.KeyAt(min(max(pos, 0), total-1)))
	}
	return k.afterMove("")
}
