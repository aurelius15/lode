package redisws

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/backend/redis"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/history"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/components/confirm"
	"github.com/aurelius15/lode/internal/tui/keys"
	"github.com/aurelius15/lode/internal/tui/session"
	"github.com/aurelius15/lode/internal/tui/theme"
	"github.com/aurelius15/lode/internal/tui/workspace"
)

// maxReplyLines is how much of a reply the scrollback shows; the rest
// opens in the full-screen view.
const maxReplyLines = 20

// maxEntries caps the scrollback.
const maxEntries = 200

// maxSubLines caps the messages a subscription view keeps.
const maxSubLines = 1000

var (
	keyInput = key.NewBinding(key.WithKeys("i"))
	keyClear = key.NewBinding(key.WithKeys("ctrl+l"))
)

// Messages of the Console's requests.
type (
	execMsg struct {
		gen   int
		plan  redis.Plan
		ran   bool
		reply redis.Reply
		err   error
	}
	namesMsg struct {
		names []string
		err   error
	}
	historyLoadedMsg struct {
		entries []string
		err     error
	}
	historySavedMsg struct{ err error }
	subStartedMsg   struct {
		gen int
		ch  <-chan redis.PubSubMsg
		err error
	}
	subBatchMsg struct {
		gen    int
		ch     <-chan redis.PubSubMsg
		msgs   []redis.PubSubMsg
		closed bool
	}
)

// entry is one command in the scrollback.
type entry struct {
	args    []string // the parsed command (never shown)
	line    string   // as typed (redacted when it holds a secret)
	reply   []string
	isErr   bool
	dim     bool
	running bool
}

type subLine struct {
	at      time.Time
	channel string
	pattern string
	payload []byte
}

// subscription is a running SUBSCRIBE / PSUBSCRIBE / SSUBSCRIBE.
type subscription struct {
	gen      int
	kind     redis.SubKind
	channels []string
	cancel   func()
	started  bool
	lines    []subLine
	count    int
	entry    *entry
	// scroll is how many lines the view is above the newest (wheel).
	scroll int
}

type focusKind int

const (
	focusInput focusKind = iota
	focusScroll
)

// Console is the Redis Console tab (SPEC §6.5).
type Console struct {
	theme    *theme.Theme
	opts     Options
	sess     *Session
	sh       *shared
	conn     config.Connection
	readOnly bool

	input   textinput.Model
	focus   focusKind
	entries []*entry
	sel     int
	scroll  int // in input focus: lines above the bottom (wheel)

	hist        *history.Ring
	store       *history.Store
	histLoaded  bool
	histLoading bool

	names        []string
	namesLoading bool
	completeNext bool

	run      session.Slot
	runEntry *entry

	dialog       *confirm.Model
	confirmEntry *entry

	page   *textPage
	sub    *subscription
	subGen int

	spin     spinner.Model
	spinning bool
	note     string
	noteErr  bool
	active   bool
}

var (
	_ workspace.Tab     = (*Console)(nil)
	_ workspace.Labeled = (*Console)(nil)
)

// NewConsole returns the Console tab.
func NewConsole(o Options, sess *Session, sh *shared) *Console {
	t := o.Theme
	in := components.NewTextInput()
	in.Prompt = "> "
	in.PromptStyle = t.Accent
	in.Placeholder = "redis command, e.g. HGETALL user:1 — tab completes"
	in.PlaceholderStyle = t.Dim
	in.CharLimit = 64 * 1024
	sp := spinner.New(spinner.WithSpinner(spinner.MiniDot))
	sp.Style = t.Accent
	return &Console{
		theme:    t,
		opts:     o,
		sess:     sess,
		sh:       sh,
		conn:     o.Conn,
		readOnly: o.Conn.IsReadOnly(),
		input:    in,
		hist:     history.NewRing(history.DefaultMax),
		store:    history.NewStore(o.HistoryDir, "redis"),
		spin:     sp,
	}
}

// setNote sets the status-bar message, made safe for the terminal (it may
// quote command words).
func (c *Console) setNote(s string, isErr bool) { c.note, c.noteErr = decode.SingleLine(s), isErr }

// HeaderLabel implements workspace.Labeled.
func (c *Console) HeaderLabel() string { return c.sh.label() }

// --- workspace.Tab ---

// Activate implements workspace.Tab.
func (c *Console) Activate() tea.Cmd {
	c.active = true
	var cmds []tea.Cmd
	if !c.histLoaded && !c.histLoading {
		c.histLoading = true
		store, name := c.store, c.conn.Name
		cmds = append(cmds, func() tea.Msg {
			entries, err := store.Load(name)
			return historyLoadedMsg{entries: entries, err: err}
		})
	}
	if c.focus == focusInput && c.page == nil && c.sub == nil {
		cmds = append(cmds, c.input.Focus())
	}
	return tea.Batch(cmds...)
}

// Deactivate implements workspace.Tab: a subscription ends (nothing runs
// in the background); a running command finishes.
func (c *Console) Deactivate() {
	c.active = false
	if c.sub != nil {
		c.stopSub("left the tab")
	}
	c.input.Blur()
}

// Cancel implements workspace.Tab: ctrl+c ends a subscription or cancels
// the running command.
func (c *Console) Cancel() bool {
	if c.sub != nil {
		c.stopSub("ctrl+c")
		return true
	}
	if c.run.Stop() {
		if e := c.runEntry; e != nil {
			e.running, e.dim, e.reply = false, true, []string{"(cancelled)"}
		}
		c.setNote("cancelled", false)
		return true
	}
	return false
}

// Capturing implements workspace.Tab.
func (c *Console) Capturing() bool {
	return c.dialog != nil || c.page == nil && c.sub == nil && c.focus == focusInput
}

// Key implements workspace.Tab.
func (c *Console) Key(msg tea.KeyMsg) (tea.Cmd, bool) {
	c.note = ""
	switch {
	case c.dialog != nil:
		return c.dialogKey(msg), true
	case c.page != nil:
		switch {
		case key.Matches(msg, keys.Esc):
			c.page = nil
		case key.Matches(msg, keys.Copy):
			return copyCmd(c.page.copy), true
		default:
			c.page.text.Update(msg)
		}
		return nil, true
	case c.sub != nil:
		if key.Matches(msg, keys.Esc) {
			c.stopSub("esc")
			return c.focusInput(), true
		}
		return nil, false
	case c.focus == focusScroll:
		return c.scrollKey(msg)
	}
	return c.inputKey(msg)
}

func (c *Console) inputKey(msg tea.KeyMsg) (tea.Cmd, bool) {
	switch {
	case msg.Type == tea.KeyEnter:
		return c.submit(), true
	case msg.Type == tea.KeyUp:
		if s, ok := c.hist.Prev(c.input.Value()); ok {
			c.input.SetValue(s)
			c.input.CursorEnd()
		} else if c.hist.Len() == 0 {
			c.setNote("no history yet", false)
		}
		return nil, true
	case msg.Type == tea.KeyDown:
		if s, ok := c.hist.Next(); ok {
			c.input.SetValue(s)
			c.input.CursorEnd()
		}
		return nil, true
	case msg.Type == tea.KeyTab:
		return c.complete(), true
	case key.Matches(msg, keyClear):
		c.entries, c.scroll = nil, 0
		return nil, true
	case msg.Type == tea.KeyPgUp, msg.Type == tea.KeyPgDown:
		if len(c.entries) > 0 {
			c.focus, c.sel = focusScroll, len(c.entries)-1
			c.input.Blur()
			return c.scrollKey(msg)
		}
		return nil, true
	case key.Matches(msg, keys.Esc):
		if len(c.entries) == 0 {
			return nil, false
		}
		c.focus, c.sel = focusScroll, len(c.entries)-1
		c.input.Blur()
		return nil, true
	}
	var cmd tea.Cmd
	c.input, cmd = c.input.Update(msg)
	return cmd, true
}

func (c *Console) scrollKey(msg tea.KeyMsg) (tea.Cmd, bool) {
	n := len(c.entries)
	switch {
	case key.Matches(msg, keys.Esc):
		return nil, false
	case key.Matches(msg, keyInput):
		return c.focusInput(), true
	case key.Matches(msg, keyClear):
		c.entries = nil
		return c.focusInput(), true
	case n == 0:
		return nil, false
	case key.Matches(msg, keys.Up):
		c.sel = max(c.sel-1, 0)
	case key.Matches(msg, keys.Down):
		c.sel = min(c.sel+1, n-1)
	case key.Matches(msg, keys.PageUp):
		c.sel = max(c.sel-5, 0)
	case key.Matches(msg, keys.PageDown):
		c.sel = min(c.sel+5, n-1)
	case key.Matches(msg, keys.Top):
		c.sel = 0
	case key.Matches(msg, keys.Bottom):
		c.sel = n - 1
	case key.Matches(msg, keys.Enter):
		e := c.entries[c.sel]
		c.page = newTextPage("> "+e.line, e.reply, strings.Join(e.reply, "\n"))
	case key.Matches(msg, keys.Copy):
		return copyCmd(strings.Join(c.entries[c.sel].reply, "\n")), true
	default:
		return nil, false
	}
	return nil, true
}

func (c *Console) focusInput() tea.Cmd {
	c.focus, c.scroll = focusInput, 0
	return c.input.Focus()
}

// wheelLines is how many lines one wheel step scrolls.
const wheelLines = 3

// wheelStep is +1 for a wheel step up, -1 down, 0 for other mouse events.
func wheelStep(msg tea.MouseMsg) int {
	if msg.Action != tea.MouseActionPress {
		return 0
	}
	switch msg.Button {
	case tea.MouseButtonWheelUp:
		return 1
	case tea.MouseButtonWheelDown:
		return -1
	}
	return 0
}

// wheel scrolls the scrollback: by lines while the input has focus (the
// input stays; a new command returns to the bottom), by replies while one
// is selected, like ↑↓.
func (c *Console) wheel(msg tea.MouseMsg) {
	d := wheelStep(msg)
	if d == 0 || len(c.entries) == 0 {
		return
	}
	if c.focus == focusScroll {
		c.sel = min(max(c.sel-d, 0), len(c.entries)-1)
		return
	}
	c.scroll = max(c.scroll+d*wheelLines, 0) // the view caps it
}

// wheel scrolls back through the subscription's kept messages; new ones
// do not move a view scrolled up.
func (s *subscription) wheel(msg tea.MouseMsg) {
	if d := wheelStep(msg); d != 0 {
		s.scroll = min(max(s.scroll+d*wheelLines, 0), max(len(s.lines)-1, 0))
	}
}

// Update implements workspace.Tab.
func (c *Console) Update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case spinner.TickMsg:
		if !c.run.Busy && (c.sub == nil || c.sub.started) {
			c.spinning = false
			return nil
		}
		var cmd tea.Cmd
		c.spin, cmd = c.spin.Update(msg)
		return cmd
	case execMsg:
		return c.onExec(msg)
	case namesMsg:
		c.namesLoading = false
		if msg.err != nil {
			c.setNote("no completion: "+errText(msg.err), true)
			c.completeNext = false
			return nil
		}
		c.names = msg.names
		if c.completeNext {
			c.completeNext = false
			return c.complete()
		}
		return nil
	case historyLoadedMsg:
		c.histLoading = false
		if msg.err != nil {
			c.setNote("history not loaded, not saving it: "+errText(msg.err), true)
			return nil
		}
		c.histLoaded = true
		added := c.hist.Len() > 0
		c.hist.Load(msg.entries)
		if added {
			return c.saveHistory()
		}
		return nil
	case historySavedMsg:
		if msg.err != nil {
			c.setNote("cannot save history: "+errText(msg.err), true)
		}
		return nil
	case subStartedMsg:
		return c.onSubStarted(msg)
	case subBatchMsg:
		return c.onSubBatch(msg)
	case tea.MouseMsg:
		switch {
		case c.dialog != nil:
		case c.page != nil:
			c.page.text.Update(msg)
		case c.sub != nil:
			c.sub.wheel(msg)
		default:
			c.wheel(msg)
		}
		return nil
	}
	if c.dialog != nil {
		_, cmd := c.dialog.Update(msg)
		return cmd
	}
	var cmd tea.Cmd
	c.input, cmd = c.input.Update(msg) // cursor blink
	return cmd
}

// View implements workspace.Tab.
func (c *Console) View(w, h int) string {
	var base string
	switch {
	case c.page != nil:
		base = c.page.render(c.theme, w, h)
	case c.sub != nil:
		base = c.subView(w, h)
	default:
		base = c.scrollback(w, h)
	}
	if c.dialog != nil {
		return c.dialog.Over(base, w, h)
	}
	return base
}

// Status implements workspace.Tab.
func (c *Console) Status() (string, bool) {
	if c.note != "" {
		return c.note, c.noteErr
	}
	if c.run.Busy {
		return fmt.Sprintf("%s running… %s", c.spin.View(), c.run.Elapsed().Round(100*time.Millisecond)), false
	}
	if c.sub != nil && !c.sub.started {
		return c.spin.View() + " subscribing…", false
	}
	return "", false
}

// Hints implements workspace.Tab.
func (c *Console) Hints() []components.Hint {
	switch {
	case c.dialog != nil:
		return []components.Hint{{Key: "esc", Desc: "cancel"}}
	case c.page != nil:
		return []components.Hint{{Key: "↑↓", Desc: "scroll"}, {Key: "y", Desc: "copy"}, {Key: "esc", Desc: "back"}}
	case c.sub != nil:
		return []components.Hint{{Key: "esc", Desc: "unsubscribe"}}
	case c.focus == focusScroll:
		return []components.Hint{{Key: "↑↓", Desc: "select reply"}, {Key: "enter", Desc: "full reply"}, {Key: "y", Desc: "copy"}, {Key: "i", Desc: "input"}}
	}
	return []components.Hint{
		{Key: "enter", Desc: "run"}, {Key: "↑↓", Desc: "history"}, {Key: "tab", Desc: "complete"},
		{Key: "ctrl+l", Desc: "clear"}, {Key: "esc", Desc: "leave input"},
	}
}

// Help implements workspace.Tab.
func (c *Console) Help() []components.HelpSection {
	ks := []components.Hint{
		{Key: "enter", Desc: "run the command"},
		{Key: "↑↓", Desc: "history (saved per connection)"},
		{Key: "tab", Desc: "complete the command name"},
		{Key: "ctrl+l", Desc: "clear the scrollback"},
		{Key: "esc", Desc: "leave the input: ↑↓ select a reply,"},
		{Key: "", Desc: "enter shows it all, y copies, i returns"},
		{Key: "wheel", Desc: "scroll the scrollback / subscription"},
		{Key: "ctrl+c", Desc: "cancel the command / unsubscribe"},
	}
	notes := []components.Hint{
		{Key: "blocked", Desc: "MONITOR SHUTDOWN DEBUG KEYS, MULTI"},
		{Key: "confirm", Desc: "FLUSHDB FLUSHALL CONFIG SET CLIENT KILL …"},
	}
	if c.readOnly {
		notes = append(notes, components.Hint{Key: "read-only", Desc: "write / admin commands are refused"})
	}
	return []components.HelpSection{{Title: "Console", Keys: ks}, {Title: "Safety", Keys: notes}}
}

// --- running commands ---

func (c *Console) add(e *entry) {
	c.entries = append(c.entries, e)
	if over := len(c.entries) - maxEntries; over > 0 {
		c.entries = append([]*entry(nil), c.entries[over:]...)
	}
	c.scroll = 0
}

func (c *Console) submit() tea.Cmd {
	line := strings.TrimSpace(c.input.Value())
	if line == "" {
		return nil
	}
	if c.run.Busy {
		c.setNote("a command is still running — ctrl+c cancels it", false)
		return nil
	}
	c.input.SetValue("")
	args, err := redis.SplitArgs(line)
	if err != nil {
		shown := decode.SingleLine(line)
		if redis.Sensitive(strings.Fields(line)) {
			shown = redis.CommandName(strings.Fields(line)) + " …(redacted)"
		}
		c.add(&entry{line: shown, reply: []string{"(error) Invalid argument(s): " + err.Error()}, isErr: true})
		return nil
	}
	if len(args) == 0 {
		return nil
	}
	secret := redis.Sensitive(args)
	shown := decode.SingleLine(line)
	if secret {
		shown = redis.CommandName(args) + " …(redacted)"
	}
	c.hist.AddEntry(line, secret)
	c.opts.Log.Debug("redis console", "conn", c.conn.Name, "cmd", strings.ToUpper(args[0]), "args", len(args)-1)
	e := &entry{args: args, line: shown, running: true}
	c.add(e)
	return tea.Batch(c.saveHistory(), c.exec(args, e, true))
}

// exec checks (check) and runs args; the result fills e.
func (c *Console) exec(args []string, e *entry, check bool) tea.Cmd {
	ctx, gen := c.run.Start()
	c.runEntry = e
	sess := c.sess
	cmd := func() tea.Msg {
		msg := execMsg{gen: gen}
		msg.err = sess.Do(ctx, func(ctx context.Context, b redis.Redis) error {
			if check {
				p, err := b.Check(ctx, args)
				if err != nil {
					return err
				}
				msg.plan = p
				if p.Kind != redis.PlanRun && p.Kind != redis.PlanSelect {
					return nil
				}
			} else {
				msg.plan = redis.Plan{Kind: redis.PlanRun, Name: redis.CommandName(args)}
			}
			var err error
			msg.reply, err = b.Exec(ctx, args)
			msg.ran = true
			return err
		})
		return msg
	}
	if c.spinning {
		return cmd
	}
	c.spinning = true
	return tea.Batch(cmd, c.spin.Tick)
}

func (c *Console) onExec(msg execMsg) tea.Cmd {
	if !c.run.Finish(msg.gen) {
		return nil
	}
	e := c.runEntry
	if e == nil {
		return nil
	}
	e.running = false
	if msg.err != nil {
		text := errText(msg.err)
		if errors.Is(msg.err, redis.ErrReadOnly) {
			text = strings.TrimPrefix(text, redis.ErrReadOnly.Error()+": ")
			e.reply = []string{"(refused) " + text}
			c.setNote("refused: "+text, true)
		} else {
			e.reply = []string{"(error) " + text}
			c.setNote(text, true)
		}
		e.isErr = true
		return nil
	}
	p := msg.plan
	switch {
	case p.Kind == redis.PlanBlocked || p.Kind == redis.PlanReadOnly:
		e.reply, e.isErr = []string{"(refused) " + decode.SingleLine(p.Reason)}, true
		c.setNote("refused: "+p.Reason, true)
		return nil
	case p.Kind == redis.PlanConfirm && !msg.ran:
		return c.openConfirm(p, e)
	case p.Kind == redis.PlanSubscribe:
		return c.subscribe(p, e)
	}
	e.reply = formatReply(msg.reply)
	e.isErr = msg.reply.Kind == redis.ReplyError
	if p.Kind == redis.PlanSelect && msg.reply.Kind == redis.ReplyStatus {
		c.sh.setDB(p.DB)
	}
	return nil
}

func (c *Console) openConfirm(p redis.Plan, e *entry) tea.Cmd {
	o := confirm.Options{
		Kind:   confirm.YesNo,
		Title:  "Run " + p.Name + " on " + c.conn.Name + "?",
		Body:   []string{e.line, "This cannot be undone."},
		Verb:   "run",
		Danger: true,
	}
	if p.AllNodes {
		o.Body = append(o.Body, "Cluster: it runs on every master.")
	}
	if c.conn.Env == config.EnvProd {
		o.Kind, o.Expect = confirm.Typed, c.conn.Name
	}
	d := confirm.New(c.theme, o)
	c.dialog, c.confirmEntry = &d, e
	e.reply, e.dim = []string{"(waiting for confirmation)"}, true
	return d.Focus()
}

func (c *Console) dialogKey(msg tea.KeyMsg) tea.Cmd {
	res, cmd := c.dialog.Update(msg)
	switch res {
	case confirm.Cancelled:
		c.dialog = nil
		if e := c.confirmEntry; e != nil {
			e.reply = []string{"(cancelled)"}
		}
		return c.focusInput()
	case confirm.Confirmed:
		c.dialog = nil
		e := c.confirmEntry
		e.dim, e.running = false, true
		return tea.Batch(c.focusInput(), c.exec(e.args, e, false))
	}
	return cmd
}

// saveHistory writes the history file in a command, once it was read.
func (c *Console) saveHistory() tea.Cmd {
	if !c.histLoaded {
		return nil
	}
	store, name, version, entries := c.store, c.conn.Name, c.hist.Version(), c.hist.Persisted()
	return func() tea.Msg { return historySavedMsg{err: store.Save(name, version, entries)} }
}

// complete completes the command name (the first word) from COMMAND.
func (c *Console) complete() tea.Cmd {
	v := c.input.Value()
	if strings.ContainsAny(strings.TrimLeft(v, " "), " \t") {
		c.setNote("tab completes command names", false)
		return nil
	}
	if c.names == nil {
		c.completeNext = true
		if c.namesLoading {
			return nil
		}
		c.namesLoading = true
		sess := c.sess
		return func() tea.Msg {
			var msg namesMsg
			msg.err = sess.Do(context.Background(), func(ctx context.Context, b redis.Redis) error {
				var err error
				msg.names, err = b.Commands(ctx)
				return err
			})
			return msg
		}
	}
	prefix := strings.ToUpper(strings.TrimSpace(v))
	var matches []string
	for _, n := range c.names {
		if strings.HasPrefix(n, prefix) {
			matches = append(matches, n)
		}
	}
	switch len(matches) {
	case 0:
		c.setNote("no command starts with "+decode.SingleLine(prefix), false)
	case 1:
		c.input.SetValue(matches[0] + " ")
		c.input.CursorEnd()
	default:
		common := matches[0]
		for _, m := range matches[1:] {
			for !strings.HasPrefix(m, common) {
				common = common[:len(common)-1]
			}
		}
		if len(common) > len(prefix) {
			c.input.SetValue(common)
			c.input.CursorEnd()
		}
		shown := matches[:min(len(matches), 12)]
		note := strings.Join(shown, " ")
		if len(matches) > len(shown) {
			note += fmt.Sprintf(" … (%d)", len(matches))
		}
		c.setNote(note, false)
	}
	return nil
}

// --- subscriptions ---

func (c *Console) subscribe(p redis.Plan, e *entry) tea.Cmd {
	ctx, cancel := context.WithCancel(context.Background())
	stop := context.AfterFunc(c.sess.Context(), cancel)
	c.subGen++
	gen := c.subGen
	c.sub = &subscription{gen: gen, kind: p.Sub, channels: p.Channels, entry: e,
		cancel: func() { stop(); cancel() }}
	e.reply, e.dim = []string{"(subscribing…)"}, true
	c.input.Blur()
	sess, kind, channels := c.sess, p.Sub, p.Channels
	cmd := func() tea.Msg {
		b, err := sess.Backend(ctx)
		if err != nil {
			return subStartedMsg{gen: gen, err: err}
		}
		ch, err := b.Subscribe(ctx, kind, channels)
		return subStartedMsg{gen: gen, ch: ch, err: err}
	}
	if c.spinning {
		return cmd
	}
	c.spinning = true
	return tea.Batch(cmd, c.spin.Tick)
}

func (c *Console) onSubStarted(msg subStartedMsg) tea.Cmd {
	s := c.sub
	if s == nil || s.gen != msg.gen {
		return nil
	}
	if msg.err != nil {
		s.cancel()
		s.entry.reply, s.entry.isErr, s.entry.dim = []string{"(error) " + errText(msg.err)}, true, false
		c.sub = nil
		c.setNote(errText(msg.err), true)
		return c.focusInput()
	}
	s.started = true
	s.entry.reply = []string{"(subscribed to " + decode.SingleLine(strings.Join(s.channels, ", ")) + ")"}
	return waitBatch(msg.ch, msg.gen)
}

// waitBatch waits for the next message, then collects what arrives within
// BatchWindow (at most 500) so a busy channel cannot flood the UI. The
// next wait is issued only after the UI took the batch.
func waitBatch(ch <-chan redis.PubSubMsg, gen int) tea.Cmd {
	return func() tea.Msg {
		m, ok := <-ch
		if !ok {
			return subBatchMsg{gen: gen, closed: true}
		}
		out := subBatchMsg{gen: gen, ch: ch, msgs: []redis.PubSubMsg{m}}
		var deadline <-chan time.Time
		if BatchWindow > 0 {
			t := time.NewTimer(BatchWindow)
			defer t.Stop()
			deadline = t.C
		}
		for len(out.msgs) < 500 {
			if deadline == nil {
				select {
				case m, ok := <-ch:
					if !ok {
						out.closed = true
						return out
					}
					out.msgs = append(out.msgs, m)
				default:
					return out
				}
				continue
			}
			select {
			case m, ok := <-ch:
				if !ok {
					out.closed = true
					return out
				}
				out.msgs = append(out.msgs, m)
			case <-deadline:
				return out
			}
		}
		return out
	}
}

func (c *Console) onSubBatch(msg subBatchMsg) tea.Cmd {
	s := c.sub
	if s == nil || s.gen != msg.gen {
		return nil
	}
	now := c.opts.Now()
	for _, m := range msg.msgs {
		s.lines = append(s.lines, subLine{at: now, channel: m.Channel, pattern: m.Pattern, payload: m.Payload})
		s.count++
	}
	if s.scroll > 0 {
		// Keep a view scrolled back on the same messages.
		s.scroll += len(msg.msgs)
	}
	if over := len(s.lines) - maxSubLines; over > 0 {
		s.lines = append([]subLine(nil), s.lines[over:]...)
	}
	s.scroll = min(s.scroll, max(len(s.lines)-1, 0))
	if msg.closed {
		c.stopSub("the connection closed")
		return c.focusInput()
	}
	return waitBatch(msg.ch, msg.gen)
}

// stopSub ends the subscription (unsubscribes) and notes it in the
// scrollback.
func (c *Console) stopSub(why string) {
	s := c.sub
	if s == nil {
		return
	}
	s.cancel()
	c.sub = nil
	s.entry.dim = true
	s.entry.reply = []string{fmt.Sprintf("(unsubscribed after %s · %s)", plural(int64(s.count), "message", "messages"), why)}
}

func (c *Console) subView(w, h int) string {
	th := c.theme
	s := c.sub
	inner := h - 2
	cw := components.ContentWidth(w - 2)
	title := "subscribed · " + strings.Join(s.channels, ", ") + " · " + plural(int64(s.count), "message", "messages")
	if !s.started {
		title = "subscribing · " + strings.Join(s.channels, ", ")
	}
	var lines []string
	if len(s.lines) == 0 {
		lines = append(lines, th.Dim.Render("waiting for messages… esc unsubscribes"))
	}
	chW := 7
	for _, l := range s.lines {
		chW = max(chW, len([]rune(l.channel)))
	}
	chW = min(chW, max(cw/3, 8))
	s.scroll = min(s.scroll, max(len(s.lines)-inner, 0))
	if s.scroll > 0 {
		title += fmt.Sprintf(" · %s below", plural(int64(s.scroll), "newer line", "newer lines"))
	}
	end := len(s.lines) - s.scroll
	start := max(end-inner, 0)
	for _, l := range s.lines[start:end] {
		ch := decode.SingleLine(l.channel)
		prefix := l.at.Format("15:04:05") + "  " + components.Fit(ch, chW) + "  "
		payload, _ := decode.Preview(l.payload, max(cw-len([]rune(prefix)), 4))
		lines = append(lines, th.Dim.Render(prefix)+payload)
	}
	return components.Frame(th, h, components.Pane{Title: decode.SingleLine(title), Lines: lines, Width: w - 2})
}

// --- scrollback ---

type dline struct {
	text  string
	entry int
	head  bool
}

func (c *Console) scrollback(w, h int) string {
	th := c.theme
	inner := h - 2
	var lines []dline
	for i, e := range c.entries {
		head := th.Accent.Render("> ") + e.line
		if c.focus == focusScroll && i == c.sel {
			head = th.Selected.Render("> " + e.line)
		}
		lines = append(lines, dline{text: head, entry: i, head: true})
		reply := e.reply
		if e.running {
			reply = []string{c.spin.View() + " running…"}
		}
		shown := reply
		if len(shown) > maxReplyLines {
			shown = shown[:maxReplyLines]
		}
		for _, r := range shown {
			switch {
			case e.isErr:
				r = th.Error.Render(r)
			case e.dim:
				r = th.Dim.Render(r)
			}
			lines = append(lines, dline{text: r, entry: i})
		}
		if more := len(reply) - len(shown); more > 0 {
			lines = append(lines, dline{text: th.Dim.Render(fmt.Sprintf("… %s more lines · esc, then enter shows all", commas(int64(more)))), entry: i})
		}
	}
	body := inner - 1 // the input line
	end := len(lines)
	if c.focus == focusInput {
		// Scrolled back with the wheel: c.scroll lines above the bottom.
		c.scroll = min(c.scroll, max(len(lines)-body, 0))
		end -= c.scroll
	}
	if c.focus == focusScroll && len(lines) > 0 {
		// Keep the selected entry visible.
		first, last := -1, -1
		for j, l := range lines {
			if l.entry == c.sel {
				if first < 0 {
					first = j
				}
				last = j
			}
		}
		end = min(len(lines), max(last+1, first+body))
		if end-first > body {
			end = first + body
		}
	}
	start := max(end-body, 0)
	out := make([]string, 0, inner)
	for _, l := range lines[start:end] {
		out = append(out, l.text)
	}
	for len(out) < body {
		out = append([]string{""}, out...)
	}
	if c.focus == focusInput {
		out = append(out, c.input.View())
	} else {
		out = append(out, th.Dim.Render("> "+c.input.Value()+"  (i to type)"))
	}
	title := "console · " + c.sh.label()
	if c.readOnly {
		title += " · read-only"
	}
	if c.focus == focusInput && c.scroll > 0 {
		title += fmt.Sprintf(" · %s below", plural(int64(c.scroll), "line", "lines"))
	}
	return components.Frame(th, h, components.Pane{Title: title, Lines: out, Width: w - 2})
}
