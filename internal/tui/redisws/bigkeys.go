package redisws

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/backend/redis"
	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/components/splitlist"
	"github.com/aurelius15/lode/internal/tui/keys"
)

// Messages of a big keys run.
type (
	bigKeysProgressMsg struct {
		gen int
		rep redis.BigKeysReport
		ch  <-chan redis.BigKeysReport
	}
	bigKeysDoneMsg struct {
		gen int
		rep redis.BigKeysReport
		err error
	}
)

// bigKeysView is the Info tab's big keys view (b): a sampled SCAN with
// MEMORY USAGE whose top 20 fill the list as batches arrive.
type bigKeysView struct {
	list    splitlist.Model
	label   string // "db0" or "cluster" when the run started
	running bool
	cancel  context.CancelFunc
	start   time.Time
	// stopped says why a run ended early.
	stopped string
	rep     redis.BigKeysReport
	err     error
}

// startBigKeys opens the view (if needed) and starts a run, stopping one
// that is running.
func (p *Info) startBigKeys() tea.Cmd {
	if p.big != nil && p.big.running {
		p.big.cancel()
	}
	if p.big == nil {
		l := splitlist.New(p.theme, []splitlist.Column{
			{Title: "#", Right: true},
			{Title: "key", Flex: true},
			{Title: "type", Max: 10},
			{Title: "size", Right: true},
		})
		l.SetSort(0, false)
		p.big = &bigKeysView{list: l}
	}
	p.bigGen++
	gen := p.bigGen
	ctx, cancel := context.WithCancel(context.Background())
	bv := p.big
	bv.label, bv.running, bv.cancel, bv.start = p.sh.label(), true, cancel, time.Now()
	bv.stopped, bv.err = "", nil
	bv.rep = redis.BigKeysReport{Limit: redis.DefaultBigKeysLimit}
	bv.list.SetEmpty("scanning…")
	bv.list.SetRows(nil)
	p.log.Debug("redis big keys start", "conn", p.conn.Name, "action", "big keys")

	ch := make(chan redis.BigKeysReport, 1)
	sess := p.sess
	run := func() tea.Msg {
		var rep redis.BigKeysReport
		err := sess.Run(ctx, func(ctx context.Context, b redis.Redis) error {
			var err error
			rep, err = b.BigKeys(ctx, redis.BigKeysOptions{}, func(r redis.BigKeysReport) {
				// Keep only the newest report for the UI.
				select {
				case <-ch:
				default:
				}
				ch <- r
			})
			return err
		})
		close(ch)
		return bigKeysDoneMsg{gen: gen, rep: rep, err: err}
	}
	p.spinning = false // a new spinner tick for the run
	return p.withSpinner(tea.Batch(run, waitBigKeys(ch, gen)))
}

// waitBigKeys waits for the next progress report; the next wait is issued
// once the UI took this one.
func waitBigKeys(ch <-chan redis.BigKeysReport, gen int) tea.Cmd {
	return func() tea.Msg {
		r, ok := <-ch
		if !ok {
			return nil
		}
		return bigKeysProgressMsg{gen: gen, rep: r, ch: ch}
	}
}

// stopBigKeys cancels the running scan at once, keeping the largest keys
// of the last report; the run's late messages are dropped.
func (p *Info) stopBigKeys(why string) {
	bv := p.big
	bv.cancel()
	bv.running, bv.cancel, bv.stopped = false, nil, why
	p.bigGen++
	p.setBigRows()
	p.log.Debug("redis big keys stop", "conn", p.conn.Name, "action", "big keys", "scanned", bv.rep.Scanned)
}

// closeBigKeys leaves the view, cancelling a running scan.
func (p *Info) closeBigKeys() {
	if p.big.running {
		p.stopBigKeys("closed")
	}
	p.big = nil
	p.bigGen++ // drop the run's late messages
}

func (p *Info) onBigKeysProgress(msg bigKeysProgressMsg) tea.Cmd {
	bv := p.big
	if bv == nil || msg.gen != p.bigGen || !bv.running {
		return nil
	}
	bv.rep = msg.rep
	p.setBigRows()
	return waitBigKeys(msg.ch, msg.gen)
}

func (p *Info) onBigKeysDone(msg bigKeysDoneMsg) {
	bv := p.big
	if bv == nil || msg.gen != p.bigGen {
		return
	}
	bv.running, bv.cancel = false, nil
	if msg.rep.Scanned >= bv.rep.Scanned {
		bv.rep = msg.rep
	}
	switch {
	case msg.err != nil:
		bv.err = msg.err
		p.log.Debug("redis big keys failed", "conn", p.conn.Name, "action", "big keys", "scanned", bv.rep.Scanned)
	default:
		p.log.Debug("redis big keys finished", "conn", p.conn.Name, "action", "big keys",
			"scanned", bv.rep.Scanned, "elapsed", bv.rep.Elapsed.Round(time.Millisecond))
	}
	p.setBigRows()
}

func (p *Info) setBigRows() {
	bv := p.big
	rows := make([]splitlist.Row, len(bv.rep.Top))
	for i, k := range bv.rep.Top {
		name := decode.SingleLine(k.Key)
		t := typeText(k.Type)
		rows[i] = splitlist.Row{Key: k.Key, Cells: []splitlist.Cell{
			{Text: strconv.Itoa(i + 1), Sort: int64(i + 1)},
			{Text: name, Sort: name},
			{Text: orDash(t), Sort: t},
			{Text: components.HumanBytes(k.Size), Sort: k.Size},
		}}
	}
	empty := "scanning…"
	switch {
	case bv.err != nil:
		empty = "could not scan: " + errText(bv.err)
	case !bv.running:
		empty = "no keys in " + bv.label
	}
	bv.list.SetEmpty(empty)
	bv.list.SetRows(rows)
}

func (p *Info) bigKey(msg tea.KeyMsg) (tea.Cmd, bool) {
	bv := p.big
	if !bv.list.Filtering() {
		switch {
		case key.Matches(msg, keys.Esc) && bv.list.FilterValue() == "":
			p.closeBigKeys()
			return nil, true
		case key.Matches(msg, keys.Refresh), key.Matches(msg, keyBigKeys):
			return p.startBigKeys(), true
		case key.Matches(msg, keys.Copy):
			if k := bv.list.SelectedKey(); k != "" {
				return copyCmd(k), true
			}
			return nil, true
		}
	}
	return bv.list.Update(msg)
}

func (p *Info) bigView(w, h int) string {
	bv := p.big
	bv.list.SetSize(w, h)
	return bv.list.View(p.bigTitle(), p.bigSide)
}

func (p *Info) bigTitle() string {
	bv := p.big
	r := bv.rep
	t := "big keys · " + bv.label
	switch {
	case bv.running:
		t += fmt.Sprintf(" · %s of %s scanned", commas(int64(r.Scanned)), commas(int64(r.Limit)))
	case bv.stopped != "":
		t += fmt.Sprintf(" · %s after %s keys", bv.stopped, commas(int64(r.Scanned)))
	case bv.err != nil:
		t += " · failed after " + commas(int64(r.Scanned)) + " keys"
	case r.Complete:
		t += fmt.Sprintf(" · all %s keys in %s", commas(int64(r.Scanned)), elapsedText(r.Elapsed))
	default:
		t += fmt.Sprintf(" · %s sampled in %s", commas(int64(r.Scanned)), elapsedText(r.Elapsed))
	}
	return t
}

// elapsedText is 0.6s, 12.3s, 2m05s.
func elapsedText(d time.Duration) string {
	if d < time.Minute {
		return strconv.FormatFloat(d.Seconds(), 'f', 1, 64) + "s"
	}
	return secondsText(d)
}

func (p *Info) bigStatus() (string, bool) {
	bv := p.big
	switch {
	case bv.running:
		return fmt.Sprintf("%s scanning %s of %s keys… %s · ctrl+c stops", p.spin.View(), commas(int64(bv.rep.Scanned)),
			commas(int64(bv.rep.Limit)), time.Since(bv.start).Round(100*time.Millisecond)), false
	case p.note != "":
		return p.note, p.noteErr
	case bv.err != nil:
		return "big keys failed: " + errText(bv.err), true
	case bv.stopped != "":
		return fmt.Sprintf("%s after %s keys · r runs again", bv.stopped, commas(int64(bv.rep.Scanned))), false
	}
	return "", false
}

func (p *Info) bigHints() []components.Hint {
	bv := p.big
	switch {
	case bv.list.Filtering():
		return []components.Hint{{Key: "enter", Desc: "apply"}, {Key: "esc", Desc: "clear"}, {Key: "↑↓", Desc: "move"}}
	case bv.running:
		return []components.Hint{{Key: "ctrl+c", Desc: "stop"}, {Key: "esc", Desc: "close"}, {Key: "y", Desc: "copy key"}}
	}
	return []components.Hint{{Key: "y", Desc: "copy key"}, {Key: "r", Desc: "run again"}, {Key: "esc", Desc: "close"}}
}

func bigKeysHelp() []components.HelpSection {
	return []components.HelpSection{{Title: "Big keys", Keys: []components.Hint{
		{Key: "ctrl+c", Desc: "stop the scan (keeps what it found)"},
		{Key: "r / b", Desc: "run again"},
		{Key: "y", Desc: "copy the key"},
		{Key: "/", Desc: "filter (esc clears)"},
		{Key: "< > / S", Desc: "sort column / direction"},
		{Key: "v", Desc: "toggle side panel"},
		{Key: "esc", Desc: "close (stops a running scan)"},
	}}}
}

func (p *Info) bigSide(w, h int) (string, []string) {
	th := p.theme
	bv := p.big
	dim := func(text string) []string {
		var out []string
		for _, l := range components.Wrap(text, w) {
			out = append(out, th.Dim.Render(l))
		}
		return out
	}
	k := bv.list.SelectedKey()
	i := slices.IndexFunc(bv.rep.Top, func(b redis.BigKey) bool { return b.Key == k })
	if i < 0 {
		return "big keys", dim(fmt.Sprintf("Keys are sampled with SCAN (never KEYS) and measured with MEMORY USAGE, at most %s a second.",
			commas(redis.DefaultBigKeysRate)))
	}
	b := bv.rep.Top[i]
	var lines []string
	add := func(l, v string) {
		lines = append(lines, components.Fit(th.Dim.Render(components.PadRight(l, 7))+v, w))
	}
	add("rank", fmt.Sprintf("%d of %d", i+1, len(bv.rep.Top)))
	add("type", orDash(typeText(b.Type)))
	add("size", components.HumanBytes(b.Size)+" ("+commas(b.Size)+" bytes)")
	lines = append(lines, th.Group.Render("KEY"))
	lines = append(lines, components.Wrap(decode.SingleLine(b.Key), w)...)
	lines = append(lines, "")
	lines = append(lines, dim("Sizes are MEMORY USAGE estimates (nested values are sampled); the Keys tab measures exactly.")...)
	if len(lines) > h {
		lines = lines[:h]
	}
	return "#" + strconv.Itoa(i+1) + " · " + components.HumanBytes(b.Size), lines
}
