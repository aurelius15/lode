package tui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/exp/golden"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/config"
)

var (
	ctrlS = tea.KeyMsg{Type: tea.KeyCtrlS}
	ctrlT = tea.KeyMsg{Type: tea.KeyCtrlT}
)

// tempFixture copies the fixture config to a temporary file and loads it.
func tempFixture(t *testing.T) *config.Config {
	t.Helper()
	data, err := os.ReadFile("testdata/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return config.Load(path)
}

func TestAddConnectionGolden(t *testing.T) {
	m := newModel(t, Options{}, 120, 30)
	m = drive(t, m, keyMsg("a"), keyMsg("tab"))
	m = drive(t, m, typeKeys("orders-dev")...)
	m = drive(t, m, keyMsg("tab"))
	m = drive(t, m, typeKeys("postgres://app@localhost:5432/orders")...)
	golden.RequireEqual(t, []byte(view(m)))
}

func TestAddConnectionSaves(t *testing.T) {
	cfg := tempFixture(t)
	before, _ := os.ReadFile(cfg.Path)
	m := newModel(t, Options{Config: cfg}, 120, 30)
	m = drive(t, m, keyMsg("/"))
	m = drive(t, m, typeKeys("kafka")...) // a filter that would hide the new connection
	m = drive(t, m, keyMsg("enter"), keyMsg("a"), right, right, right, keyMsg("tab"))
	m = drive(t, m, typeKeys("cache-dev")...)
	m = drive(t, m, keyMsg("tab"))
	m = drive(t, m, typeKeys("redis://localhost:6390/2")...)
	m = drive(t, m, keyMsg("tab"), keyMsg("tab")) // mode, username
	m = drive(t, m, typeKeys("env:LODE_CACHE_DEV_USER")...)
	m = drive(t, m, keyMsg("tab"))
	m = drive(t, m, typeKeys("env:LODE_CACHE_DEV_PASSWORD")...)
	m = drive(t, m, keyMsg("tab"), right, right)
	// Saving fsyncs the config file, which can take longer than drive
	// waits for a command (F_FULLFSYNC on macOS runners): run the save
	// to completion, then let drive apply its result.
	nm, cmd := m.Update(ctrlS)
	m = nm.(Model)
	if cmd == nil {
		t.Fatal("ctrl+s started no save")
	}
	m = drive(t, m, cmd())

	if m.Home().Adding() {
		t.Fatalf("form still open:\n%s", view(m))
	}
	after, _ := os.ReadFile(cfg.Path)
	want := string(before) + `
  - name: cache-dev
    type: redis
    url: redis://localhost:6390/2
    username: env:LODE_CACHE_DEV_USER
    password: env:LODE_CACHE_DEV_PASSWORD
    env: dev
`
	if string(after) != want {
		t.Fatalf("config file:\n%s", after)
	}
	// The config was reloaded, the filter cleared and the new connection
	// selected.
	if c := m.Home().Selected(); c == nil || c.Name != "cache-dev" || !c.Valid || c.Env != config.EnvDev {
		t.Fatalf("selected %+v", c)
	}
	// (The "added" note gives way to the check summary, as after r.)
	if v := view(m); !strings.Contains(v, "9 connections") || !strings.Contains(v, "▸ ✕ cache-dev") ||
		!strings.Contains(v, "checked 9") {
		t.Fatalf("view after add:\n%s", v)
	}
}

func TestAddConnectionRefusals(t *testing.T) {
	cfg := tempFixture(t)
	before, _ := os.ReadFile(cfg.Path)
	m := newModel(t, Options{Config: cfg}, 120, 30)
	m = drive(t, m, keyMsg("a"), ctrlS)
	if v := view(m); !strings.Contains(v, "name is required") || !m.Home().Adding() {
		t.Fatalf("empty form:\n%s", v)
	}
	m = drive(t, m, keyMsg("tab"))
	m = drive(t, m, typeKeys("orders-prod")...)
	m = drive(t, m, keyMsg("tab"))
	m = drive(t, m, typeKeys("postgres://app@localhost:5432/orders")...)
	m = drive(t, m, ctrlS)
	if v := view(m); !strings.Contains(v, `a connection named "orders-prod" already exists`) {
		t.Fatalf("duplicate:\n%s", v)
	}
	// A user both in the url and in username.
	m = drive(t, m, keyMsg("tab"))
	m = drive(t, m, typeKeys("env:PGUSER")...)
	m = drive(t, m, ctrlS)
	if v := view(m); !strings.Contains(v, "username is set both in the url and in username:") {
		t.Fatalf("two users:\n%s", v)
	}
	bs := tea.KeyMsg{Type: tea.KeyBackspace}
	for range len("env:PGUSER") {
		m = drive(t, m, bs)
	}
	m = drive(t, m, keyMsg("tab"))
	m = drive(t, m, typeKeys("hunter2")...)
	m = drive(t, m, ctrlS)
	if v := view(m); !strings.Contains(v, "password must be env:VAR") || strings.Contains(v, "hunter2") {
		t.Fatalf("plain password:\n%s", v)
	}
	if after, _ := os.ReadFile(cfg.Path); string(after) != string(before) {
		t.Fatal("the config file changed")
	}
}

func TestAddConnectionTest(t *testing.T) {
	var got []config.Connection
	cancelled := make(chan struct{})
	checker := func(ctx context.Context, c *config.Connection) backend.Result {
		switch c.Host() {
		case "localhost:5432":
			if c.Name == "orders-prod" { // the fixture's initial check
				return fakeCheck(ctx, c)
			}
			got = append(got, *c)
			return backend.Result{OK: true, Version: "17.2", Latency: 3 * time.Millisecond}
		case "localhost:5433":
			return backend.Result{Err: errors.New("dial tcp 127.0.0.1:5433: connect: connection refused")}
		case "localhost:5434":
			<-ctx.Done()
			close(cancelled)
			return backend.Result{Err: ctx.Err()}
		}
		return fakeCheck(ctx, c)
	}
	m := newModel(t, Options{Checker: checker}, 120, 30)
	m = drive(t, m, keyMsg("a"), keyMsg("tab"), keyMsg("tab"))
	m = drive(t, m, typeKeys("postgres://app@localhost:5432/orders")...)
	m = drive(t, m, ctrlT)
	// An empty name is fine for a test.
	if len(got) != 1 || got[0].Name != "new-connection" || got[0].URL != "postgres://app@localhost:5432/orders" || !got[0].Valid {
		t.Fatalf("checked %+v", got)
	}
	if v := view(m); !strings.Contains(v, "✓ connected · 17.2 · 3 ms") {
		t.Fatalf("test result:\n%s", v)
	}
	if len(m.Home().Config().Connections) != 8 {
		t.Fatal("testing changed the config")
	}

	// A failure shows the error in the form.
	bs := tea.KeyMsg{Type: tea.KeyBackspace}
	m = drive(t, m, bs, bs, bs, bs, bs, bs, bs, bs) // "2/orders"
	m = drive(t, m, typeKeys("3/orders")...)
	m = drive(t, m, ctrlT)
	if v := view(m); !strings.Contains(v, "✕ failed: dial tcp 127.0.0.1:5433: connect: connection refused") {
		t.Fatalf("failed test:\n%s", v)
	}

	// ctrl+c cancels a running test instead of quitting.
	m = drive(t, m, bs, bs, bs, bs, bs, bs, bs, bs)
	m = drive(t, m, typeKeys("4/orders")...)
	m = drive(t, m, ctrlT) // blocks: drive drops the command
	nm, cmd := m.Update(keyMsg("ctrl+c"))
	m = nm.(Model)
	if cmd != nil {
		if _, quit := cmd().(tea.QuitMsg); quit {
			t.Fatal("ctrl+c quit during a test")
		}
	}
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("the test was not cancelled")
	}
	if v := view(m); !strings.Contains(v, "test cancelled") || !m.Home().Adding() {
		t.Fatalf("after ctrl+c:\n%s", v)
	}
	// With nothing running, ctrl+c quits as everywhere else.
	if _, cmd := m.Update(keyMsg("ctrl+c")); cmd == nil {
		t.Fatal("ctrl+c did not quit")
	} else if _, quit := cmd().(tea.QuitMsg); !quit {
		t.Fatal("ctrl+c did not quit")
	}
}

// The form takes every plain key (SPEC §6.2 focus rule).
func TestAddFormCapturesKeys(t *testing.T) {
	m := newModel(t, Options{}, 120, 30)
	m = drive(t, m, keyMsg("a"), keyMsg("tab"))
	m = drive(t, m, typeKeys("qh?rcey/a")...)
	if m.HelpOpen() || !m.Home().Adding() || m.Home().Filtering() {
		t.Fatalf("a key leaked:\n%s", view(m))
	}
	if v := view(m); !strings.Contains(v, "qh?rcey/a") {
		t.Fatalf("name field:\n%s", v)
	}
	m = drive(t, m, keyMsg("esc"))
	if m.Home().Adding() {
		t.Fatal("esc did not close the form")
	}
	if !strings.Contains(view(m), "/ filter · a add") {
		t.Fatalf("status bar:\n%s", view(m))
	}
}
