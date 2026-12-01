package kafkaws

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/backend/kafka"
	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/components/confirm"
	"github.com/aurelius15/lode/internal/tui/components/form"
	"github.com/aurelius15/lode/internal/tui/keys"
	"github.com/aurelius15/lode/internal/tui/session"
	"github.com/aurelius15/lode/internal/tui/theme"
)

// Results of the wizard's requests.
type (
	planMsg struct {
		gen  int
		plan []kafka.OffsetChange
		err  error
	}
	appliedMsg struct {
		gen int
		err error
	}
)

// wizardStep is where the reset wizard is (SPEC §6.6).
type wizardStep int

const (
	stepScope   wizardStep = iota // 1: topics and partitions
	stepTarget                    // 2: where to
	stepPlan                      // 3: dry run
	stepConfirm                   // 4: type the group name
	stepApply                     // committing
	stepDone                      // applied, or failed
)

// Wizard form fields.
const (
	fieldScopeTopic     = 0
	fieldScopePartition = 1
	fieldTargetKind     = 0
	fieldTargetValue    = 1
)

var keyBack = key.NewBinding(key.WithKeys("b", "backspace"))

// resetWizard is the offset reset wizard of one Empty group: scope,
// target, a dry run, a typed confirmation, then the commit. Nothing is
// committed before the confirmation; the backend checks again that the
// group is Empty at the dry run and right before committing.
type resetWizard struct {
	theme  *theme.Theme
	sess   *Session
	now    func() time.Time
	group  string
	topics []string

	step    wizardStep
	form    *form.Model
	confirm *confirm.Model

	// The choices, kept when going back.
	topic     int // 0: all topics
	partition string
	target    int
	value     string

	spec kafka.ResetSpec
	plan []kafka.OffsetChange
	err  error
	slot session.Slot
	top  int // scroll of the plan view
	rows int // visible plan lines (last view)
}

func newResetWizard(t *theme.Theme, sess *Session, now func() time.Time, group string, topics []string) *resetWizard {
	return &resetWizard{theme: t, sess: sess, now: now, group: group, topics: topics, partition: "all"}
}

func (w *resetWizard) title(step string) string {
	return "Reset offsets · " + w.group + " · " + step
}

// openScope shows step 1.
func (w *resetWizard) openScope() tea.Cmd {
	opts := append([]string{"all topics"}, w.topics...)
	f := form.New(w.theme, form.Options{
		Title:        w.title("1/4 scope"),
		Body:         []string{"the group is Empty · nothing is committed before step 4"},
		Verb:         "next",
		EnterSubmits: true,
		Fields: []form.Field{
			{Label: "topic", Kind: form.Choice, Options: opts, Value: opts[min(w.topic, len(opts)-1)]},
			{Label: "partition", Value: w.partition, Placeholder: "all, or a partition number"},
		},
	})
	w.step, w.form = stepScope, &f
	return f.Focus()
}

// openTarget shows step 2.
func (w *resetWizard) openTarget() tea.Cmd {
	opts := make([]string, len(kafka.ResetTargets))
	for i, t := range kafka.ResetTargets {
		opts[i] = t.String()
	}
	f := form.New(w.theme, form.Options{
		Title:        w.title("2/4 target"),
		Body:         []string{"scope: " + w.spec.ScopeString()},
		Verb:         "dry run",
		EnterSubmits: true,
		Fields: []form.Field{
			{Label: "target", Kind: form.Choice, Options: opts, Value: opts[w.target]},
			{Label: "value", Value: w.value},
		},
	})
	w.step, w.form, w.err = stepTarget, &f, nil
	w.targetKind()
	return f.Focus()
}

// targetKind relabels the value field for the chosen target.
func (w *resetWizard) targetKind() {
	f := w.form
	switch kafka.ResetTargets[f.Choice(fieldTargetKind)] {
	case kafka.ResetEarliest:
		f.SetLabel(fieldTargetValue, "value", "the log start of each partition")
		f.SetDisabled(fieldTargetValue, true)
	case kafka.ResetLatest:
		f.SetLabel(fieldTargetValue, "value", "the end of each partition (skip all)")
		f.SetDisabled(fieldTargetValue, true)
	case kafka.ResetTimestamp:
		f.SetLabel(fieldTargetValue, "time", "-15m, -2h, 2026-11-30 18:24")
		f.SetDisabled(fieldTargetValue, false)
	case kafka.ResetOffset:
		f.SetLabel(fieldTargetValue, "offset", "exact offset, clamped per partition")
		f.SetDisabled(fieldTargetValue, false)
	case kafka.ResetShift:
		f.SetLabel(fieldTargetValue, "N", "-100 moves back, +50 forward")
		f.SetDisabled(fieldTargetValue, false)
	}
}

// key handles a key; closed reports that the wizard is done.
func (w *resetWizard) key(msg tea.KeyMsg) (cmd tea.Cmd, closed bool) {
	switch w.step {
	case stepScope, stepTarget:
		res, cmd := w.form.Update(msg)
		switch res {
		case form.Cancelled:
			return nil, true
		case form.Changed:
			if w.step == stepTarget {
				w.targetKind()
			}
		case form.Submitted:
			if w.step == stepScope {
				return w.submitScope(), false
			}
			return w.submitTarget(), false
		}
		return cmd, false
	case stepConfirm:
		res, cmd := w.confirm.Update(msg)
		switch res {
		case confirm.Confirmed:
			return w.startApply(), false
		case confirm.Cancelled:
			w.step, w.confirm = stepPlan, nil
		}
		return cmd, false
	case stepPlan:
		switch {
		case key.Matches(msg, keys.Esc):
			w.slot.Stop()
			return nil, true
		case key.Matches(msg, keyBack):
			w.slot.Stop()
			return w.openTarget(), false
		case key.Matches(msg, keys.Enter):
			if w.slot.Busy || w.err != nil || len(w.plan) == 0 {
				return nil, false
			}
			return w.openConfirm(), false
		}
		w.scroll(msg)
	case stepApply:
		return nil, false // ctrl+c cancels
	case stepDone:
		if key.Matches(msg, keys.Esc) || key.Matches(msg, keys.Enter) {
			return nil, true
		}
		w.scroll(msg)
	}
	return nil, false
}

func (w *resetWizard) scroll(msg tea.KeyMsg) {
	page := max(w.rows-1, 1)
	switch {
	case key.Matches(msg, keys.Up):
		w.top--
	case key.Matches(msg, keys.Down):
		w.top++
	case key.Matches(msg, keys.PageUp):
		w.top -= page
	case key.Matches(msg, keys.PageDown):
		w.top += page
	case key.Matches(msg, keys.Top):
		w.top = 0
	case key.Matches(msg, keys.Bottom):
		w.top = 1 << 30 // clamped by the view
	}
	w.top = max(w.top, 0)
}

func (w *resetWizard) submitScope() tea.Cmd {
	topic := w.form.Choice(fieldScopeTopic)
	part := strings.TrimSpace(w.form.Value(fieldScopePartition))
	p := kafka.AllPartitions
	if part != "" && !strings.EqualFold(part, "all") {
		n, err := strconv.ParseInt(part, 10, 32)
		if err != nil || n < 0 {
			w.form.SetError("partition: enter all or a partition number")
			return nil
		}
		p = int32(n)
	}
	if topic == 0 && p != kafka.AllPartitions {
		w.form.SetError("a single partition needs a topic")
		return nil
	}
	w.topic, w.partition = topic, part
	w.spec = kafka.ResetSpec{Partition: p}
	if topic > 0 {
		w.spec.Topic = w.topics[topic-1]
	}
	return w.openTarget()
}

func (w *resetWizard) submitTarget() tea.Cmd {
	target := w.form.Choice(fieldTargetKind)
	value := w.form.Value(fieldTargetValue)
	s, err := kafka.ParseReset(kafka.ResetTargets[target], value, w.now())
	if err != nil {
		w.form.SetError(err.Error())
		return nil
	}
	w.target, w.value = target, value
	s.Topic, s.Partition = w.spec.Topic, w.spec.Partition
	w.spec = s
	return w.startPlan()
}

// startPlan runs the dry run (step 3).
func (w *resetWizard) startPlan() tea.Cmd {
	w.step, w.form, w.plan, w.err, w.top = stepPlan, nil, nil, nil, 0
	ctx, gen := w.slot.Start()
	sess, group, spec := w.sess, w.group, w.spec
	return func() tea.Msg {
		msg := planMsg{gen: gen}
		msg.err = sess.Do(ctx, func(ctx context.Context, b kafka.Kafka) error {
			var err error
			msg.plan, err = b.PlanReset(ctx, group, spec)
			return err
		})
		return msg
	}
}

// openConfirm shows step 4: type the group name (SPEC §7.2).
func (w *resetWizard) openConfirm() tea.Cmd {
	d := confirm.New(w.theme, confirm.Options{
		Kind:  confirm.Typed,
		Title: "Reset offsets of " + w.group,
		Body: []string{
			fmt.Sprintf("commits %s: %s → %s", plural(w.changes(), "new offset"), w.spec.ScopeString(), w.spec.TargetString()),
			"the group's consumers resume from these offsets",
		},
		Verb:   "reset",
		Expect: w.group,
		Danger: true,
	})
	w.step, w.confirm = stepConfirm, &d
	return d.Focus()
}

// startApply commits the plan.
func (w *resetWizard) startApply() tea.Cmd {
	w.step, w.confirm, w.err = stepApply, nil, nil
	ctx, gen := w.slot.Start()
	sess, group, plan := w.sess, w.group, w.plan
	return func() tea.Msg {
		msg := appliedMsg{gen: gen}
		msg.err = sess.Do(ctx, func(ctx context.Context, b kafka.Kafka) error {
			return b.ApplyReset(ctx, group, plan)
		})
		return msg
	}
}

// result applies a request's result and reports whether offsets may have
// changed (the tab refreshes then).
func (w *resetWizard) result(msg tea.Msg) bool {
	switch msg := msg.(type) {
	case planMsg:
		if w.step != stepPlan || !w.slot.Finish(msg.gen) {
			return false
		}
		w.plan, w.err = msg.plan, msg.err
	case appliedMsg:
		if w.step != stepApply || !w.slot.Finish(msg.gen) {
			return false
		}
		w.step, w.err = stepDone, msg.err
		return true
	}
	return false
}

// cancel stops the running request (ctrl+c).
func (w *resetWizard) cancel() bool {
	if !w.slot.Stop() {
		return false
	}
	switch w.step {
	case stepApply:
		w.step = stepDone
		w.err = errors.New("cancelled: the offsets may have been committed — r refreshes")
	default:
		w.err = errors.New("dry run cancelled — b goes back")
	}
	return true
}

// interrupt stops a dry run when the tab is hidden; resume reruns it.
// Committing is never interrupted.
func (w *resetWizard) interrupt() {
	if w.step == stepPlan {
		w.slot.Interrupt()
	}
}

func (w *resetWizard) resume() tea.Cmd {
	if w.step == stepPlan && w.slot.Interrupted {
		return w.startPlan()
	}
	return nil
}

func (w *resetWizard) capturing() bool {
	return w.step == stepScope || w.step == stepTarget || w.step == stepConfirm
}

// update forwards cursor blinks.
func (w *resetWizard) update(msg tea.Msg) tea.Cmd {
	switch {
	case w.form != nil && (w.step == stepScope || w.step == stepTarget):
		_, cmd := w.form.Update(msg)
		return cmd
	case w.confirm != nil:
		_, cmd := w.confirm.Update(msg)
		return cmd
	}
	return nil
}

// changes counts the offsets the plan commits.
func (w *resetWizard) changes() int {
	n := 0
	for _, c := range w.plan {
		if c.Skip == "" {
			n++
		}
	}
	return n
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func (w *resetWizard) status(spin string) (string, bool) {
	switch {
	case w.step == stepPlan && w.slot.Busy:
		return fmt.Sprintf("%s dry run… %s", spin, w.slot.Elapsed().Round(100*time.Millisecond)), false
	case w.step == stepApply && w.slot.Busy:
		return fmt.Sprintf("%s committing offsets… %s", spin, w.slot.Elapsed().Round(100*time.Millisecond)), false
	case w.step == stepDone && w.err == nil:
		return fmt.Sprintf("reset %s of %s (%s → %s)", plural(w.changes(), "offset"), w.group, w.spec.ScopeString(), w.spec.TargetString()), false
	case w.err != nil:
		return errText(w.err), true
	}
	return "", false
}

func (w *resetWizard) hints() []components.Hint {
	switch w.step {
	case stepScope:
		return []components.Hint{{Key: "enter", Desc: "next"}, {Key: "←→", Desc: "topic"}, {Key: "tab", Desc: "next field"}, {Key: "esc", Desc: "cancel"}}
	case stepTarget:
		return []components.Hint{{Key: "enter", Desc: "dry run"}, {Key: "←→", Desc: "target"}, {Key: "tab", Desc: "next field"}, {Key: "esc", Desc: "cancel"}}
	case stepPlan:
		hs := []components.Hint{}
		if !w.slot.Busy && w.err == nil && len(w.plan) > 0 {
			hs = append(hs, components.Hint{Key: "enter", Desc: "confirm"})
		}
		return append(hs, components.Hint{Key: "b", Desc: "back"}, components.Hint{Key: "↑↓", Desc: "scroll"}, components.Hint{Key: "esc", Desc: "cancel"})
	case stepConfirm:
		return []components.Hint{{Key: "enter", Desc: "reset"}, {Key: "esc", Desc: "back"}}
	case stepApply:
		return []components.Hint{{Key: "ctrl+c", Desc: "cancel"}}
	}
	return []components.Hint{{Key: "esc", Desc: "close"}, {Key: "↑↓", Desc: "scroll"}}
}

func resetHelp() components.HelpSection {
	return components.HelpSection{Title: "Reset offsets", Keys: []components.Hint{
		{Key: "tab / shift+tab", Desc: "next / previous field"},
		{Key: "← →", Desc: "choose the topic / target"},
		{Key: "enter", Desc: "next step: target, dry run, confirm"},
		{Key: "b", Desc: "dry run: back to the target"},
		{Key: "↑↓ pgup pgdn g G", Desc: "scroll the dry run"},
		{Key: "name + enter", Desc: "type the group name to commit"},
		{Key: "esc", Desc: "cancel (nothing is committed before)"},
		{Key: "ctrl+c", Desc: "stop the running request"},
	}}
}

// view draws the wizard: the forms over base, the dry run (and the
// confirmation over it) instead of base.
func (w *resetWizard) view(base string, width, height int) string {
	if w.step == stepScope || w.step == stepTarget {
		return w.form.Over(base, width, height)
	}
	cw := components.ContentWidth(width - 2)
	lines := w.planLines(cw)
	w.rows = max(height-2, 1)
	w.top = min(w.top, max(len(lines)-w.rows, 0))
	shown := lines[w.top:min(w.top+w.rows, len(lines))]
	title := w.title("3/4 dry run")
	switch w.step {
	case stepConfirm:
		title = w.title("4/4 confirm")
	case stepApply:
		title = w.title("committing…")
	case stepDone:
		title = w.title("done")
		if w.err != nil {
			title = w.title("failed")
		}
	}
	if len(lines) > w.rows {
		title += fmt.Sprintf(" · lines %d–%d of %d", w.top+1, w.top+len(shown), len(lines))
	}
	frame := components.Frame(w.theme, height, components.Pane{Title: title, Lines: shown, Width: width - 2})
	if w.step == stepConfirm && w.confirm != nil {
		return w.confirm.Over(frame, width, height)
	}
	return frame
}

// planLines renders the dry run: scope, target, the table of changes and
// a summary.
func (w *resetWizard) planLines(cw int) []string {
	th := w.theme
	label := func(s string) string { return th.Dim.Render(components.PadRight(s, 7)) }
	lines := []string{
		label("group") + decode.SingleLine(w.group) + th.Dim.Render(" · Empty"),
		label("scope") + decode.SingleLine(w.spec.ScopeString()),
		label("target") + decode.SingleLine(w.spec.TargetString()),
		"",
	}
	if w.step == stepPlan && w.slot.Busy {
		return append(lines, th.Dim.Render("computing the new offsets…"))
	}
	if w.err != nil {
		prefix := "dry run failed: "
		if w.step == stepDone {
			prefix = "reset failed: "
		}
		for _, l := range components.Wrap(prefix+errText(w.err), cw) {
			lines = append(lines, th.Error.Render(l))
		}
		if errors.Is(w.err, kafka.ErrGroupNotEmpty) {
			lines = append(lines, th.Dim.Render("nothing was committed"))
		}
		if len(w.plan) == 0 {
			return lines
		}
		lines = append(lines, "")
	}
	rows := [][]string{{"topic", "partition", "current", "", "new", "delta"}}
	var total int64
	skipped := 0
	for _, c := range w.plan {
		delta := components.Unknown
		if d, ok := c.Delta(); ok {
			delta = signed(d)
			total += d
		}
		newText := commas64(c.New)
		if c.Skip != "" {
			skipped++
			newText, delta = "skipped", components.Unknown
		}
		rows = append(rows, []string{c.Topic, strconv.Itoa(int(c.Partition)), commas64(c.Current), "→", newText, delta})
	}
	lines = append(lines, table(th, rows, cw, map[int]bool{1: true, 2: true, 4: true, 5: true}, func(i int) bool {
		return w.plan[i-1].Skip != ""
	})...)
	lines = append(lines, "")
	summary := fmt.Sprintf("%s · total delta %s", plural(w.changes(), "offset"), signed(total))
	if skipped > 0 {
		summary += fmt.Sprintf(" · %d skipped (no committed offset to shift)", skipped)
	}
	lines = append(lines, summary)
	switch {
	case w.step == stepDone && w.err == nil:
		lines = append(lines, th.OK.Render(fmt.Sprintf("✓ committed %s for %s", plural(w.changes(), "offset"), decode.SingleLine(w.group))))
	case w.step == stepPlan || w.step == stepConfirm:
		lines = append(lines, th.Dim.Render("dry run: nothing is committed yet · enter to confirm"))
	}
	for i, l := range lines {
		lines[i] = components.Fit(l, cw)
	}
	return lines
}

// signed formats a delta with its sign and separators: +1,000, -3,000.
func signed(n int64) string {
	switch {
	case n > 0:
		return "+" + commas64(n)
	case n < 0:
		return "-" + commas64(-n)
	}
	return "0"
}
