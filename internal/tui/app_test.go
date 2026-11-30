package tui

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/exp/golden"
	"github.com/charmbracelet/x/exp/teatest"
	"github.com/muesli/termenv"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/config"
)

func init() {
	// Deterministic rendering: dark background, no colour codes.
	lipgloss.SetHasDarkBackground(true)
	lipgloss.SetColorProfile(termenv.Ascii)
}

// fakeResults are the deterministic check results used by the tests.
var fakeResults = map[string]backend.Result{
	"orders-prod":  {OK: true, Version: "16.4", Latency: 23 * time.Millisecond},
	"billing-dev":  {OK: true, Version: "11.4.4", Latency: 41 * time.Millisecond},
	"local-mysql":  {Err: errors.New("dial tcp 127.0.0.1:3306: connect: connection refused")},
	"cache-prod":   {OK: true, Version: "7.4.1", Latency: 2 * time.Millisecond},
	"redis-local":  {OK: true, Version: "valkey 8.0.1", Latency: 400 * time.Microsecond},
	"events-stage": {OK: true, Version: "3.9", Latency: 12 * time.Millisecond},
	"kafka-local":  {Err: errors.New("unable to dial: dial tcp 127.0.0.1:9092: connect: connection refused")},
	"legacy-db":    {OK: true, Version: "13.16", Latency: 7 * time.Millisecond},
	"events-prod":  {OK: true, Version: "3.9", Latency: 9 * time.Millisecond},
}

func fakeCheck(_ context.Context, c *config.Connection) backend.Result {
	return fakeResults[c.Name]
}

func loadFixture(t *testing.T) *config.Config {
	t.Helper()
	cfg := config.Load("testdata/config.yaml")
	for _, p := range cfg.Problems {
		if p.Severity == config.SeverityError {
			t.Fatalf("fixture has an error: %s", p)
		}
	}
	return cfg
}

func newTestModel(t *testing.T, opts Options) *teatest.TestModel {
	t.Helper()
	if opts.Config == nil {
		opts.Config = loadFixture(t)
	}
	if opts.Checker == nil {
		opts.Checker = fakeCheck
	}
	return teatest.NewTestModel(t, New(opts), teatest.WithInitialTermSize(120, 30))
}

func waitFor(t *testing.T, tm *teatest.TestModel, s string) {
	t.Helper()
	teatest.WaitFor(t, tm.Output(), func(b []byte) bool {
		return bytes.Contains(b, []byte(s))
	}, teatest.WithDuration(5*time.Second), teatest.WithCheckInterval(10*time.Millisecond))
}

func finalView(t *testing.T, tm *teatest.TestModel) (Model, string) {
	t.Helper()
	if err := tm.Quit(); err != nil {
		t.Fatal(err)
	}
	m, ok := tm.FinalModel(t, teatest.WithFinalTimeout(5*time.Second)).(Model)
	if !ok {
		t.Fatalf("final model has type %T", m)
	}
	return m, ansi.Strip(m.View())
}

func TestHomeGolden(t *testing.T) {
	tm := newTestModel(t, Options{})
	waitFor(t, tm, "checked 8")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestHelpOverlayGolden(t *testing.T) {
	tm := newTestModel(t, Options{})
	waitFor(t, tm, "checked 8")
	tm.Send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("?")})
	waitFor(t, tm, "esc or ? to close")
	m, view := finalView(t, tm)
	if !m.HelpOpen() {
		t.Fatal("help overlay is not open")
	}
	golden.RequireEqual(t, []byte(view))
}
