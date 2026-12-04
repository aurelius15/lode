package home

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/tui/components"
	"github.com/aurelius15/lode/internal/tui/components/form"
)

// Add-connection form fields, in display order. Fields that do not apply
// to the chosen type (or SASL mechanism) are hidden and keep their value.
const (
	addType = iota
	addName
	addURL
	addMode
	addBrokers
	addTLS
	addSASL
	addUser
	addPassword
	addRegion
	addProfile
	addEnv
	addReadOnly
)

// AddedMsg says a connection was appended to the config file; the app
// reloads the config.
type AddedMsg struct{ Name string }

// addTestedMsg is the result of testing the form's connection.
type addTestedMsg struct {
	gen    int
	result backend.Result
}

// addSavedMsg is the result of writing the form's connection.
type addSavedMsg struct {
	name string
	err  error
}

// adder is the add-connection form (`a`): it builds a config entry, tests
// it with the home screen's checker (ctrl+t) and appends it to the config
// file (ctrl+s).
type adder struct {
	form    *form.Model
	gen     int // the running test's generation (Model.addGen)
	cancel  context.CancelFunc
	testing bool
	saving  bool
}

// testName stands in for an empty name while testing, which needs none.
const testName = "new-connection"

var (
	envChoices  = []string{"none", "local", "dev", "stage", "prod"}
	tlsChoices  = []string{"no", "yes"}
	modeChoices = []string{config.ModeStandalone, config.ModeCluster}
)

var urlPlaceholders = map[config.Type]string{
	config.TypePostgres: "postgres://user@localhost:5432/db?sslmode=disable",
	config.TypeMySQL:    "mysql://user@localhost:3306/db",
	config.TypeMariaDB:  "mariadb://user@localhost:3306/db",
	config.TypeRedis:    "redis://localhost:6379/0 (rediss:// for TLS)",
}

const passwordPlaceholder = "env:VAR, cmd:<command> or keychain:<service>/<account>"

// userPlaceholder is the username field's hint: a name or a source.
const userPlaceholder = "name, env:VAR, cmd:<command> or keychain:<service>/<account>"

// urlUserPlaceholder is the username hint for SQL and Redis, where the
// field replaces the url's user.
const urlUserPlaceholder = "optional: name, env:VAR, cmd:<command> or keychain:<svc>/<acct>"

// sourcePrefixes are the password source kinds. Anything else typed into
// the password field may be the password itself, so it is masked.
var sourcePrefixes = []string{"env:", "cmd:", "keychain:"}

// Adding reports whether the add-connection form is open.
func (m *Model) Adding() bool { return m.add != nil }

// Capturing reports whether plain keys go to an input (the filter or the
// add form) rather than to global bindings.
func (m *Model) Capturing() bool { return m.filter.Focused() || m.add != nil }

// Cancel stops a running connection test of the add form; it reports
// whether there was one.
func (m *Model) Cancel() bool {
	if m.add == nil || !m.add.testing {
		return false
	}
	m.stopTest()
	m.add.form.SetNote("test cancelled")
	return true
}

func (m *Model) openAdd() tea.Cmd {
	types := make([]string, len(config.Types))
	for i, t := range config.Types {
		types[i] = string(t)
	}
	f := form.New(m.theme, form.Options{
		Title: "Add connection",
		Body:  []string{"appends to " + displayPath(m.cfg.Path)},
		Verb:  "save",
		Hints: []components.Hint{{Key: "ctrl+t", Desc: "test"}, {Key: "←→", Desc: "choose"}},
		Fields: []form.Field{
			addType:     {Label: "type", Kind: form.Choice, Options: types},
			addName:     {Label: "name", Placeholder: "e.g. orders-dev (letters, digits, . _ -)"},
			addURL:      {Label: "url"},
			addMode:     {Label: "mode", Kind: form.Choice, Options: modeChoices},
			addBrokers:  {Label: "brokers", Placeholder: "localhost:9092, host2:9092"},
			addTLS:      {Label: "tls", Kind: form.Choice, Options: tlsChoices},
			addSASL:     {Label: "sasl", Kind: form.Choice, Options: config.SASLMechanisms},
			addUser:     {Label: "username"},
			addPassword: {Label: "password", Placeholder: passwordPlaceholder},
			addRegion:   {Label: "region", Placeholder: "optional, e.g. eu-central-1"},
			addProfile:  {Label: "profile", Placeholder: "optional AWS profile"},
			addEnv:      {Label: "env", Kind: form.Choice, Options: envChoices},
			addReadOnly: {Label: "read-only", Kind: form.Choice},
		},
	})
	m.add = &adder{form: &f}
	m.layoutAdd()
	return f.Focus()
}

// layoutAdd shows the fields that apply to the chosen type and SASL
// mechanism and updates placeholders and the read-only choice.
func (m *Model) layoutAdd() tea.Cmd {
	f := m.add.form
	typ := config.Types[f.Choice(addType)]
	kafka := typ == config.TypeKafka
	mech := config.SASLMechanisms[f.Choice(addSASL)]
	userPass := slices.Contains([]string{config.SASLPlain, config.SASLScramSHA256, config.SASLScramSHA512}, mech)
	iam := mech == config.SASLAWSMSKIAM

	var cmds []tea.Cmd
	hide := func(i int, hidden bool) { cmds = append(cmds, f.SetHidden(i, hidden)) }
	hide(addURL, kafka)
	hide(addMode, typ != config.TypeRedis)
	hide(addBrokers, !kafka)
	hide(addTLS, !kafka)
	hide(addSASL, !kafka)
	hide(addUser, kafka && !userPass)
	hide(addPassword, kafka && !userPass)
	hide(addRegion, !kafka || !iam)
	hide(addProfile, !kafka || !iam)

	f.SetLabel(addURL, "url", urlPlaceholders[typ])
	user := urlUserPlaceholder
	if kafka {
		user = userPlaceholder
	}
	f.SetLabel(addUser, "username", user)
	pw := "optional: " + passwordPlaceholder
	if kafka {
		pw = passwordPlaceholder
	}
	f.SetLabel(addPassword, "password", pw)
	auto := "auto (no)"
	if envChoices[f.Choice(addEnv)] == string(config.EnvProd) {
		auto = "auto (yes)"
	}
	f.SetOptions(addReadOnly, []string{auto, "yes", "no"})
	return tea.Batch(cmds...)
}

// addKey handles a key while the form is open; it takes every key.
func (m *Model) addKey(msg tea.KeyMsg) tea.Cmd {
	a := m.add
	switch msg.String() {
	case "ctrl+t":
		return m.testAdd()
	case "esc":
		m.stopTest()
		m.add = nil
		return nil
	}
	res, cmd := a.form.Update(msg)
	switch res {
	case form.Submitted:
		return m.saveAdd()
	case form.Changed:
		cmd = tea.Batch(cmd, m.layoutAdd())
	}
	a.form.SetMasked(addPassword, maskSource(a.form.Value(addPassword)))
	return cmd
}

// maskSource reports whether a password field value may be a password
// rather than (the start of) a password source.
func maskSource(v string) bool {
	if v == "" {
		return false
	}
	for _, p := range sourcePrefixes {
		if strings.HasPrefix(v, p) || strings.HasPrefix(p, v) {
			return false
		}
	}
	return true
}

// entry builds the config entry from the form, leaving out hidden fields.
func (m *Model) entry() config.Entry {
	f := m.add.form
	val := func(i int) string { return strings.TrimSpace(f.Value(i)) }
	e := config.Entry{Name: val(addName), Type: config.Types[f.Choice(addType)]}
	if i := f.Choice(addEnv); i > 0 {
		e.Env = config.Env(envChoices[i])
	}
	switch f.Choice(addReadOnly) {
	case 1:
		ro := true
		e.ReadOnly = &ro
	case 2:
		ro := false
		e.ReadOnly = &ro
	}
	if e.Type != config.TypeKafka {
		e.URL, e.Username, e.Password = val(addURL), val(addUser), val(addPassword)
		if e.Type == config.TypeRedis && modeChoices[f.Choice(addMode)] == config.ModeCluster {
			e.Mode = config.ModeCluster
		}
		return e
	}
	e.Brokers = strings.FieldsFunc(val(addBrokers), func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
	e.TLS = tlsChoices[f.Choice(addTLS)] == "yes"
	switch mech := config.SASLMechanisms[f.Choice(addSASL)]; mech {
	case config.SASLNone:
	case config.SASLAWSMSKIAM:
		e.SASL = &config.EntrySASL{Mechanism: mech, Region: val(addRegion), Profile: val(addProfile)}
	default:
		e.SASL = &config.EntrySASL{Mechanism: mech, Username: val(addUser), Password: val(addPassword)}
	}
	return e
}

// firstError returns the first error-level problem, if any.
func firstError(probs []config.Problem) error {
	for _, p := range probs {
		if p.Severity == config.SeverityError {
			return errors.New(p.Msg)
		}
	}
	return nil
}

// testAdd checks the form's connection without saving it.
func (m *Model) testAdd() tea.Cmd {
	a := m.add
	if a.saving {
		return nil
	}
	e := m.entry()
	if e.Name == "" {
		e.Name = testName
	}
	conn, probs := e.Check()
	if err := firstError(probs); err != nil {
		a.form.SetError(err.Error())
		return nil
	}
	m.stopTest()
	// The counter lives on the home model so a late result of a closed
	// form never matches a test of the next one.
	m.addGen++
	a.gen, a.testing = m.addGen, true
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	a.form.SetNote("testing " + conn.Host() + "…")
	gen, check := a.gen, m.checker
	return func() tea.Msg {
		defer cancel()
		return addTestedMsg{gen: gen, result: check(ctx, &conn)}
	}
}

func (m *Model) stopTest() {
	if a := m.add; a != nil && a.testing {
		a.cancel()
		a.testing, a.cancel = false, nil
	}
}

func (m *Model) addTested(msg addTestedMsg) {
	a := m.add
	if a == nil || msg.gen != a.gen || !a.testing {
		return
	}
	a.testing, a.cancel = false, nil
	r := msg.result
	if !r.OK {
		err := "unknown error"
		if r.Err != nil {
			err = r.Err.Error()
		}
		a.form.SetError("✕ failed: " + err)
		return
	}
	parts := []string{"✓ connected"}
	if r.Version != "" {
		parts = append(parts, r.Version)
	}
	parts = append(parts, r.LatencyString())
	a.form.SetNote(strings.Join(parts, " · "))
}

// saveAdd validates the form and appends the entry to the config file.
func (m *Model) saveAdd() tea.Cmd {
	a := m.add
	if a.saving {
		return nil
	}
	e := m.entry()
	_, probs := e.Check()
	if err := firstError(probs); err != nil {
		a.form.SetError(err.Error())
		return nil
	}
	if _, dup := m.cfg.Lookup(e.Name); dup {
		a.form.SetError(fmt.Sprintf("a connection named %q already exists", e.Name))
		return nil
	}
	m.stopTest()
	a.saving = true
	a.form.SetNote("saving…")
	path := m.cfg.Path
	return func() tea.Msg {
		return addSavedMsg{name: e.Name, err: config.Add(path, e)}
	}
}

// addSaved applies a save result. A save that finishes after its form was
// closed still reloads the config (and leaves a newer form alone).
func (m *Model) addSaved(msg addSavedMsg) tea.Cmd {
	own := m.add != nil && m.add.saving
	if msg.err != nil {
		if own {
			m.add.saving = false
			m.add.form.SetError("not saved: " + msg.err.Error())
		} else {
			m.setMessage("not saved: "+msg.err.Error(), true)
		}
		return nil
	}
	if own {
		m.add = nil
	}
	// Show the new connection once the config is reloaded.
	m.filter.Clear()
	m.selected = msg.name
	m.setMessage("added "+msg.name, false)
	name := msg.name
	return func() tea.Msg { return AddedMsg{Name: name} }
}

// displayPath shortens the home directory to ~.
func displayPath(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	if rel, err := filepath.Rel(home, path); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		return filepath.Join("~", rel)
	}
	return path
}
