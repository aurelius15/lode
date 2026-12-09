package tui

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/backend/redis"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
	"github.com/aurelius15/lode/internal/tui/home"
)

// Regression (M2 follow-up): reloading and creating the config file are
// file I/O and must run in commands, never inside Update.
func TestConfigIOInCommands(t *testing.T) {
	m := newModel(t, Options{}, 120, 30)
	loads := 0
	m.opts.Reload = func(string) *config.Config { loads++; return loadFixture(t) }
	_, cmd := m.Update(home.ReloadMsg{})
	if loads != 0 || cmd == nil {
		t.Fatalf("Update read the config itself (loads=%d)", loads)
	}
	if _, ok := cmd().(configLoadedMsg); !ok || loads != 1 {
		t.Fatalf("the command should load the config (loads=%d)", loads)
	}

	path := filepath.Join(t.TempDir(), "sub", "config.yaml")
	m.home.SetConfig(config.Parse(path, []byte("connections: []\n")))
	m.opts.Editor = func(string) *exec.Cmd { return exec.Command("true") }
	_, cmd = m.Update(home.EditConfigMsg{})
	if _, err := os.Stat(path); !os.IsNotExist(err) || cmd == nil {
		t.Fatalf("Update created the config file (err=%v)", err)
	}
	if msg, ok := cmd().(editorReadyMsg); !ok || msg.err != nil {
		t.Fatalf("editor ready: %#v", msg)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the command should create the file: %v", err)
	}
}

// Regression (v0.5.0): a connection broken by a secret that was missing
// or wrong when first read stayed broken after `c` or `r`, even once the
// secret was fixed: the TUI's resolver caches every value it read (an
// empty `cmd:` output or env value too), and checks used the cache. Checks
// read the sources again now, and a workspace opened with the old value is
// reset so it reconnects with the new one.
func TestRecheckRereadsSecrets(t *testing.T) {
	s := miniredis.RunT(t)
	s.RequireAuth("pw")
	if err := s.Set("lode:greeting", "hi"); err != nil {
		t.Fatal(err)
	}
	cfg := config.Parse("c.yaml", []byte(`connections:
  - name: cache
    type: redis
    url: redis://`+s.Addr()+`/0
    password: env:LODE_CACHE_PASSWORD
  - name: other
    type: redis
    url: redis://`+s.Addr()+`/1
    password: env:LODE_OTHER_PASSWORD
`))
	env := map[string]string{"LODE_CACHE_PASSWORD": "", "LODE_OTHER_PASSWORD": "pw"}
	res := secret.NewResolver(true)
	res.LookupEnv = func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}
	opened := map[string]int{}
	m := newModel(t, Options{
		Config:  cfg,
		Checker: backend.NewChecker(res, 2*time.Second).Check,
		OpenRedis: func(ctx context.Context, c config.Connection, timeout time.Duration) (redis.Redis, error) {
			opened[c.Name]++
			cl, err := backend.OpenRedis(ctx, res, &c, timeout)
			if err != nil {
				return nil, err
			}
			return sized{cl}, nil
		},
	}, 120, 30)
	if v := view(m); !strings.Contains(v, "checked 2 · 1 ok · 1 failed") {
		t.Fatalf("the empty password should fail:\n%s", v)
	}
	// Opening the workspace uses the cached (empty) password.
	m = openByFilter(t, m, "cache")
	if v := view(m); !strings.Contains(v, "NOAUTH") || opened["cache"] != 1 {
		t.Fatalf("workspace with the empty password (opened %d):\n%s", opened["cache"], v)
	}
	m = drive(t, m, keyMsg("h"))
	m = openByFilter(t, m, "other")
	m = drive(t, m, keyMsg("h"))

	// The secret is fixed; `c` on the highlighted connection sees it and
	// resets the workspace that holds the old value.
	env["LODE_CACHE_PASSWORD"] = "pw"
	m = drive(t, m, keyMsg("esc"), keyMsg("/"))
	m = drive(t, m, typeKeys("cache")...)
	m = drive(t, m, keyMsg("enter"), keyMsg("c"))
	if st := m.Home().Status("cache"); !st.Result.OK {
		t.Fatalf("c did not read the fixed secret: %v", st.Result.Err)
	}
	m = openByFilter(t, m, "cache")
	if v := view(m); strings.Contains(v, "NOAUTH") || !strings.Contains(v, "lode:greeting") || opened["cache"] != 2 {
		t.Fatalf("the workspace should reconnect with the new password (opened %d):\n%s", opened["cache"], v)
	}
	m = drive(t, m, keyMsg("h"))

	// `r` reads every secret again: a changed one resets only the
	// workspaces that use it.
	s.RequireAuth("pw2")
	env["LODE_CACHE_PASSWORD"], env["LODE_OTHER_PASSWORD"] = "pw2", "pw2"
	m.opts.Reload = func(string) *config.Config { return cfg }
	m = drive(t, m, keyMsg("r"))
	if v := view(m); !strings.Contains(v, "checked 2 · 2 ok") {
		t.Fatalf("r did not read the changed secrets:\n%s", v)
	}
	m = openByFilter(t, m, "cache")
	if v := view(m); !strings.Contains(v, "lode:greeting") || opened["cache"] != 3 {
		t.Fatalf("cache workspace after r (opened %d):\n%s", opened["cache"], v)
	}
	m = drive(t, m, keyMsg("h"))
	m = openByFilter(t, m, "other")
	if opened["other"] != 2 {
		t.Fatalf("other workspace after r: opened %d times", opened["other"])
	}

	// Unchanged secrets leave open workspaces alone.
	m = drive(t, m, keyMsg("h"), keyMsg("r"))
	m = openByFilter(t, m, "cache")
	if opened["cache"] != 3 {
		t.Fatalf("an unchanged secret reset the workspace (opened %d)", opened["cache"])
	}
}
