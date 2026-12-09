package home

import (
	"fmt"
	"testing"

	"github.com/aurelius15/lode/internal/backend"
)

// A check that read a new secret reports it, even when a reload made its
// result stale: the new value is cached either way, and the workspaces
// holding the old one must reconnect.
func TestCheckReportsChangedSecrets(t *testing.T) {
	m := newHome(t)
	changed := backend.Result{SecretsChanged: []string{"env:PW"}}
	for _, gen := range []int{m.gen, m.gen - 1} {
		cmd := m.Update(checkResultMsg{gen: gen, name: "a", result: changed})
		if cmd == nil {
			t.Fatalf("gen %d: no command", gen)
		}
		if msg, ok := cmd().(SecretsChangedMsg); !ok || fmt.Sprint(msg.Sources) != "[env:PW]" {
			t.Fatalf("gen %d: got %#v", gen, cmd())
		}
	}
	if cmd := m.Update(checkResultMsg{gen: m.gen, name: "a", result: backend.Result{OK: true}}); cmd != nil {
		t.Fatalf("unchanged secrets: got %#v", cmd())
	}
	// The add form's test reads secrets the same way.
	if cmd := m.Update(addTestedMsg{gen: -1, result: changed}); cmd == nil {
		t.Fatal("add form test: no command")
	} else if _, ok := cmd().(SecretsChangedMsg); !ok {
		t.Fatalf("add form test: got %#v", cmd())
	}
}
