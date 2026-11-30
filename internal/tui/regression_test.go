package tui

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/aurelius15/lode/internal/config"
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
