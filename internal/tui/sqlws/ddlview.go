package sqlws

import (
	"context"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/backend/sqldb"
	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/components/textview"
	"github.com/aurelius15/lode/internal/tui/keys"
	"github.com/aurelius15/lode/internal/tui/session"
)

type ddlMsg struct {
	v   *ddlView
	gen int
	ddl sqldb.DDL
	err error
}

// ddlView shows a table's definition (SPEC §6.4): SHOW CREATE TABLE on
// MySQL / MariaDB, a definition reconstructed from the catalog on
// Postgres, labelled as such.
type ddlView struct {
	t     *Tables
	table sqldb.Table
	text  textview.Model
	ddl   *sqldb.DDL
	err   error
	req   session.Slot
}

func newDDLView(t *Tables, tb sqldb.Table) *ddlView { return &ddlView{t: t, table: tb} }

func (v *ddlView) slot() *session.Slot { return &v.req }
func (v *ddlView) resume() tea.Cmd     { return v.load() }

func (v *ddlView) load() tea.Cmd {
	ctx, gen := v.req.Start()
	sess, ns, name := v.t.sess, v.table.Namespace, v.table.Name
	return func() tea.Msg {
		msg := ddlMsg{v: v, gen: gen}
		msg.err = sess.Do(ctx, func(ctx context.Context, db sqldb.SQL) error {
			var err error
			msg.ddl, err = db.DDL(ctx, ns, name)
			return err
		})
		return msg
	}
}

func (v *ddlView) onDDL(msg ddlMsg) {
	if !v.req.Finish(msg.gen) {
		return
	}
	if msg.err != nil {
		v.err = msg.err
		v.t.setNote(errText(msg.err), true)
		return
	}
	v.err = nil
	v.ddl = &msg.ddl
	top := v.text.Top() // keep the position on reload
	v.text.SetText(msg.ddl.SQL)
	v.text.ScrollTo(top)
}

func (v *ddlView) key(msg tea.KeyMsg) (tea.Cmd, bool) {
	switch {
	case key.Matches(msg, keys.Refresh):
		return v.load(), true
	case key.Matches(msg, keys.Copy):
		if v.ddl != nil {
			return copyCmd(v.ddl.SQL), true
		}
		return nil, true
	}
	return nil, v.text.Update(msg)
}

func (v *ddlView) update(msg tea.Msg) tea.Cmd {
	if m, ok := msg.(tea.MouseMsg); ok {
		v.text.Update(m)
	}
	return nil
}

func (v *ddlView) view(w, h int) string {
	t := v.t.theme
	cw := components.ContentWidth(w - 2)
	v.text.SetSize(cw, h-2)
	var lines []string
	switch {
	case v.ddl != nil:
		lines = v.text.View()
	case v.err != nil:
		for _, l := range components.Wrap(errText(v.err), cw) {
			lines = append(lines, t.Error.Render(l))
		}
	case !v.req.Busy && !v.req.Interrupted:
		lines = []string{t.Dim.Render("cancelled — r retries")}
	default:
		lines = []string{t.Dim.Render("loading…")}
	}
	title := qualified(v.table) + " · DDL"
	if v.ddl != nil && v.ddl.Reconstructed {
		title += " (reconstructed)"
	}
	return v.t.frame(w, h, decode.SingleLine(title), lines)
}

func (v *ddlView) status() (string, bool) {
	if v.req.Busy {
		return "loading DDL of " + decode.SingleLine(qualified(v.table)) + "…", false
	}
	return "", false
}

func (v *ddlView) hints() []components.Hint {
	return []components.Hint{{Key: "↑↓", Desc: "scroll"}, {Key: "y", Desc: "copy DDL"}, {Key: "esc", Desc: "back"}}
}

func (v *ddlView) help() components.HelpSection {
	return components.HelpSection{Title: "DDL view", Keys: []components.Hint{
		{Key: "↑↓ pgup pgdn g G", Desc: "scroll"},
		{Key: "y", Desc: "copy the DDL"},
		{Key: "r", Desc: "reload"},
		{Key: "esc", Desc: "back to tables"},
	}}
}
