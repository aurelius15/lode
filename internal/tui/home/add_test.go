package home

import (
	"context"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/tui/theme"
)

func newHome(t *testing.T) *Model {
	t.Helper()
	cfg := config.Parse("config.yaml", []byte("connections:\n  - name: a\n    type: redis\n    url: redis://localhost:6379/0\n"))
	m := New(theme.New(), cfg, func(context.Context, *config.Connection) backend.Result { return backend.Result{} })
	m.SetSize(120, 30)
	return &m
}

func press(m *Model, keys ...string) {
	for _, k := range keys {
		var msg tea.KeyMsg
		switch k {
		case "tab":
			msg = tea.KeyMsg{Type: tea.KeyTab}
		case "right":
			msg = tea.KeyMsg{Type: tea.KeyRight}
		case "esc":
			msg = tea.KeyMsg{Type: tea.KeyEsc}
		default:
			msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		}
		m.Update(msg)
	}
}

func typeIn(m *Model, s string) {
	for _, r := range s {
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
}

// formView renders the form box alone.
func formView(m *Model) string { return ansi.Strip(m.add.form.View(100, 40)) }

// labels returns the field labels shown in the form, in order.
func labels(m *Model) []string {
	var out []string
	for _, l := range strings.Split(formView(m), "\n") {
		f := strings.Fields(strings.Trim(l, "│ "))
		if len(f) == 0 {
			continue
		}
		switch f[0] {
		case "type", "name", "url", "mode", "brokers", "tls", "sasl", "username", "password", "region", "profile", "env", "read-only":
			out = append(out, f[0])
		}
	}
	return out
}

func TestAddFormFieldsPerType(t *testing.T) {
	m := newHome(t)
	press(m, "a")
	if !m.Adding() || !m.Capturing() {
		t.Fatal("a did not open the form")
	}
	want := func(fields string) {
		t.Helper()
		if got := strings.Join(labels(m), " "); got != fields {
			t.Fatalf("fields %q, want %q\n%s", got, fields, formView(m))
		}
	}
	want("type name url username password env read-only")
	press(m, "right", "right", "right") // postgres → mysql → mariadb → redis
	want("type name url mode username password env read-only")
	press(m, "right") // kafka
	want("type name brokers tls sasl env read-only")
	press(m, "tab", "tab", "tab", "tab", "right", "right") // sasl: none → plain → scram-sha-256
	want("type name brokers tls sasl username password env read-only")
	press(m, "right", "right") // aws-msk-iam
	want("type name brokers tls sasl region profile env read-only")
}

func TestAddEntry(t *testing.T) {
	m := newHome(t)
	press(m, "a", "right", "right", "right", "tab") // redis, name
	typeIn(m, "cache-dev")
	press(m, "tab")
	typeIn(m, "rediss://localhost:6380/1")
	press(m, "tab", "right", "tab") // cluster, username
	typeIn(m, "env:CACHE_USER")
	press(m, "tab") // password
	typeIn(m, "env:CACHE_PW")
	press(m, "tab", "right", "right", "right", "right", "tab", "right") // env prod, read-only yes
	e := m.entry()
	if e.Name != "cache-dev" || e.Type != config.TypeRedis || e.URL != "rediss://localhost:6380/1" ||
		e.Mode != config.ModeCluster || e.Username != "env:CACHE_USER" || e.Password != "env:CACHE_PW" || e.Env != config.EnvProd ||
		e.ReadOnly == nil || !*e.ReadOnly || e.Brokers != nil || e.SASL != nil {
		t.Fatalf("entry %+v", e)
	}
	if v := formView(m); !strings.Contains(v, "auto (yes)") && !strings.Contains(v, "◂ yes ▸") {
		t.Fatalf("read-only choice:\n%s", v)
	}

	// Switching to Kafka drops the URL and password; values of hidden
	// fields stay in the form but not in the entry.
	press(m, "tab") // back to type (wraps)
	if m.add.form.Focused() != addType {
		t.Fatalf("focus %d", m.add.form.Focused())
	}
	press(m, "right", "tab", "tab") // kafka; brokers
	typeIn(m, "localhost:9092, localhost:9093 localhost:9094")
	press(m, "tab", "right", "tab", "right") // tls yes; sasl plain
	// The username and password sources typed for Redis carry over, into
	// the sasl block.
	e = m.entry()
	if e.Type != config.TypeKafka || e.URL != "" || e.Username != "" || e.Password != "" || e.Mode != "" || !e.TLS ||
		strings.Join(e.Brokers, ",") != "localhost:9092,localhost:9093,localhost:9094" ||
		e.SASL == nil || e.SASL.Mechanism != config.SASLPlain || e.SASL.Username != "env:CACHE_USER" ||
		e.SASL.Password != "env:CACHE_PW" {
		t.Fatalf("kafka entry %+v sasl %+v", e, e.SASL)
	}
	if _, probs := e.Check(); firstError(probs) != nil {
		t.Fatalf("problems: %v", probs)
	}
}

func TestAddMasksPasswords(t *testing.T) {
	for _, tc := range []struct {
		v    string
		mask bool
	}{
		{"", false}, {"e", false}, {"env", false}, {"env:X", false}, {"keych", false}, {"cmd:op read", false},
		{"hunter2", true}, {"envy", true}, {"x", true},
	} {
		if got := maskSource(tc.v); got != tc.mask {
			t.Errorf("maskSource(%q) = %v", tc.v, got)
		}
	}
	m := newHome(t)
	press(m, "a", "tab", "tab", "tab") // username: a plain name is never masked
	typeIn(m, "app")
	press(m, "tab") // password
	typeIn(m, "hunter2")
	v := ansi.Strip(m.View())
	if strings.Contains(v, "hunter2") || !strings.Contains(v, "•••••••") || !strings.Contains(v, "username   app") {
		t.Fatalf("password shown:\n%s", v)
	}
	press(m, "esc", "a", "tab", "tab", "tab", "tab")
	typeIn(m, "env:PG_PASSWORD")
	if v := ansi.Strip(m.View()); !strings.Contains(v, "env:PG_PASSWORD") {
		t.Fatalf("source hidden:\n%s", v)
	}
}

func TestAddEscCloses(t *testing.T) {
	m := newHome(t)
	press(m, "a", "esc")
	if m.Adding() || m.Capturing() {
		t.Fatal("esc did not close the form")
	}
	// Mouse clicks do not reach the list behind an open form.
	press(m, "a")
	m.Update(tea.MouseMsg{X: 5, Y: 5, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if m.Selected().Name != "a" || !m.Adding() {
		t.Fatal("click went through the form")
	}
}
