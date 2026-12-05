package redisws

import (
	"context"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/aurelius15/lode/internal/backend/redis"
	"github.com/aurelius15/lode/internal/complete"
	"github.com/aurelius15/lode/internal/tui/components/suggest"
	"github.com/aurelius15/lode/internal/tui/session"
)

// KeyCompleteDelay debounces key look-ups while a key argument is typed.
// Tests that run commands synchronously set it to 0.
var KeyCompleteDelay = 150 * time.Millisecond

// keyComplete opens the completion list (ctrl+space arrives as ctrl+@).
var keyComplete = key.NewBinding(key.WithKeys("ctrl+@"))

// Messages of the completion's requests.
type (
	commandsMsg struct {
		cmds []redis.CommandSpec
		err  error
	}
	keysTick struct{ seq int }
	keysMsg  struct {
		gen      int
		prefix   string
		keys     []string
		complete bool
		err      error
	}
)

// keyLookup is the last key search (SCAN MATCH prefix*, bounded) and the
// one waiting for the debounce.
type keyLookup struct {
	prefix   string
	keys     []string
	done     bool   // prefix's search finished
	complete bool   // … and reached the end of the keyspace
	want     string // the prefix to search next
	pending  bool   // its debounce tick is on the way
	seq      int    // drops ticks of earlier waits
	req      session.Slot
}

// usable returns the found keys that serve prefix and whether they are
// all there are; ok is false when prefix needs a search of its own.
func (l *keyLookup) usable(prefix string) (keys []string, ok bool) {
	if !l.done || !strings.HasPrefix(prefix, l.prefix) {
		return nil, false
	}
	return l.keys, l.complete || prefix == l.prefix
}

// completion is the Console's completion state.
type completion struct {
	popup suggest.Model
	comp  *complete.Redis

	cmds        []redis.CommandSpec
	cmdsLoading bool

	keys keyLookup

	res    complete.Result // what the open list replaces
	wanted bool            // the list is open or waits for commands / keys
	forced bool            // … because the user asked (tab, ctrl+space)
	single bool            // tab: accept a single candidate when it arrives
}

func (c *Console) closeCompletion() {
	c.cmp.popup.Close()
	c.cmp.wanted, c.cmp.forced, c.cmp.single = false, false, false
	l := &c.cmp.keys
	l.want, l.pending = "", false
	l.seq++
	l.req.Stop()
}

// afterInput runs after a key reached the input: typing updates (and may
// open) the list, deleting updates an open one, other keys close it.
func (c *Console) afterInput(msg tea.KeyMsg) tea.Cmd {
	c.cmp.single = false
	switch {
	case msg.Type == tea.KeyRunes && !msg.Paste:
		return c.refreshCompletion(false)
	case c.cmp.popup.Open() && (msg.Type == tea.KeyBackspace || msg.Type == tea.KeyDelete || msg.Type == tea.KeyCtrlH):
		return c.refreshCompletion(false)
	}
	c.closeCompletion()
	return nil
}

// tabKey completes with the list closed: a single candidate at once,
// several in the list.
func (c *Console) tabKey() tea.Cmd {
	c.cmp.single = true
	return c.refreshCompletion(true)
}

// refreshCompletion recomputes the list for the cursor; force opens it
// without a typed prefix. It loads COMMAND and looks keys up as needed.
func (c *Console) refreshCompletion(force bool) tea.Cmd {
	cm := &c.cmp
	force = force || cm.forced && cm.wanted
	if cm.comp == nil {
		if !force && !c.autoWord() {
			c.closeCompletion()
			return nil
		}
		cm.wanted, cm.forced = true, force
		return c.loadCommands()
	}
	line, pos := c.input.Value(), c.input.Position()
	res, isKey := cm.comp.Complete(line, pos, nil)
	if !force && (!res.Auto || res.Exact()) {
		c.closeCompletion()
		return nil
	}
	var cmd tea.Cmd
	note := ""
	if isKey {
		keys, ok := cm.keys.usable(res.Prefix)
		if !ok {
			cmd = c.lookUpKeys(res.Prefix)
			note = "looking up keys…"
			if cm.keys.done && strings.HasPrefix(res.Prefix, cm.keys.prefix) {
				keys = cm.keys.keys // narrow the last search meanwhile
			}
		} else if !cm.keys.complete {
			note = "more keys may match"
		}
		res, _ = cm.comp.Complete(line, pos, keys)
		if ok && !force && res.Exact() {
			c.closeCompletion()
			return nil
		}
	}
	cm.wanted, cm.forced, cm.res = true, force, res
	if len(res.Items) == 0 {
		cm.popup.Close()
		if cmd == nil {
			cm.wanted, cm.forced = false, false
			if force {
				c.setNote("nothing to complete here", false)
			}
		}
		return cmd
	}
	cm.popup.Show(res.Items, note)
	if cm.single && cmd == nil && len(res.Items) == 1 {
		return c.acceptCompletion()
	}
	return cmd
}

// autoWord reports whether the input has a word being typed at the
// cursor (the list may open by itself).
func (c *Console) autoWord() bool {
	v := []rune(c.input.Value())
	p := c.input.Position()
	return p > 0 && p <= len(v) && v[p-1] != ' ' && v[p-1] != '\t'
}

// acceptCompletion replaces the word at the cursor with the highlighted
// item and a space.
func (c *Console) acceptCompletion() tea.Cmd {
	it, ok := c.cmp.popup.Selected()
	res := c.cmp.res
	c.closeCompletion()
	if !ok {
		return nil
	}
	v := []rune(c.input.Value())
	pos := c.input.Position()
	start, end := pos-res.Before, pos+res.After
	if start < 0 || end > len(v) {
		return nil
	}
	text := it.Text
	if end == len(v) || v[end] != ' ' {
		text += " "
	}
	c.input.SetValue(string(v[:start]) + text + string(v[end:]))
	c.input.SetCursor(start + len([]rune(text)))
	return nil
}

func (c *Console) loadCommands() tea.Cmd {
	if c.cmp.cmdsLoading {
		return nil
	}
	c.cmp.cmdsLoading = true
	sess := c.sess
	return func() tea.Msg {
		var msg commandsMsg
		msg.err = sess.Do(context.Background(), func(ctx context.Context, b redis.Redis) error {
			var err error
			msg.cmds, err = b.Commands(ctx)
			return err
		})
		return msg
	}
}

func (c *Console) onCommands(msg commandsMsg) tea.Cmd {
	c.cmp.cmdsLoading = false
	if msg.err != nil {
		c.closeCompletion()
		c.setNote("no completion: "+errText(msg.err), true)
		return nil
	}
	c.cmp.cmds = msg.cmds
	c.cmp.comp = complete.NewRedis(msg.cmds)
	if c.cmp.wanted && c.focus == focusInput {
		return c.refreshCompletion(c.cmp.forced)
	}
	return nil
}

// lookUpKeys searches keys starting with prefix after KeyCompleteDelay
// (typing again restarts the wait).
func (c *Console) lookUpKeys(prefix string) tea.Cmd {
	l := &c.cmp.keys
	if l.want == prefix && (l.pending || l.req.Busy) {
		return nil
	}
	l.want, l.pending = prefix, true
	l.seq++
	seq := l.seq
	return tea.Tick(KeyCompleteDelay, func(time.Time) tea.Msg { return keysTick{seq: seq} })
}

func (c *Console) onKeysTick(msg keysTick) tea.Cmd {
	l := &c.cmp.keys
	if msg.seq != l.seq || !l.pending {
		return nil
	}
	l.pending = false
	prefix := l.want
	ctx, gen := l.req.Start()
	sess := c.sess
	return func() tea.Msg {
		out := keysMsg{gen: gen, prefix: prefix}
		out.err = sess.Do(ctx, func(ctx context.Context, b redis.Redis) error {
			var err error
			out.keys, out.complete, err = redis.KeysWithPrefix(ctx, b, prefix)
			return err
		})
		return out
	}
}

func (c *Console) onKeys(msg keysMsg) tea.Cmd {
	l := &c.cmp.keys
	if !l.req.Finish(msg.gen) {
		return nil
	}
	l.want = ""
	if msg.err != nil {
		// Stop looking for this prefix (and longer ones) after an error,
		// such as an ACL user without SCAN.
		msg.keys, msg.complete = nil, true
		c.setNote("no key completion: "+errText(msg.err), true)
	}
	l.prefix, l.keys, l.done, l.complete = msg.prefix, msg.keys, true, msg.complete
	if c.cmp.wanted && c.focus == focusInput {
		return c.refreshCompletion(c.cmp.forced)
	}
	return nil
}

// completionOver draws the open list above the input line, under the
// word being completed.
func (c *Console) completionOver(base string, w, h int) string {
	if !c.cmp.popup.Open() {
		return base
	}
	v := []rune(c.input.Value())
	start := min(max(c.input.Position()-c.cmp.res.Before, 0), len(v))
	x := 2 + lipgloss.Width(c.input.Prompt) + lipgloss.Width(string(v[:start]))
	return c.cmp.popup.Over(base, w, h, min(x, w-4), h-2)
}
