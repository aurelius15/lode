package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fixture = "../../internal/tui/testdata/config.yaml"

func runArgs(args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = run(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestRunVersion(t *testing.T) {
	code, out, _ := runArgs("version")
	if code != 0 || !strings.HasPrefix(out, "lode ") {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestRunLs(t *testing.T) {
	code, out, _ := runArgs("--config", fixture, "ls")
	if code != 0 || !strings.Contains(out, "orders-prod") || !strings.Contains(out, "redis (cluster)") {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestRunConfigPath(t *testing.T) {
	t.Setenv("LODE_CONFIG", "/from/env.yaml")
	if code, out, _ := runArgs("config", "path"); code != 0 || out != "/from/env.yaml\n" {
		t.Fatalf("code=%d out=%q", code, out)
	}
	if _, out, _ := runArgs("config", "path", "--config", "/flag.yaml"); out != "/flag.yaml\n" {
		t.Fatalf("out=%q", out)
	}
}

func TestRunErrors(t *testing.T) {
	if code, _, errOut := runArgs("--bogus"); code != 2 || !strings.Contains(errOut, "unknown flag") {
		t.Fatalf("code=%d stderr=%q", code, errOut)
	}
	if code, _, errOut := runArgs("--config", fixture, "nope"); code != 1 || !strings.Contains(errOut, `unknown connection "nope"`) {
		t.Fatalf("code=%d stderr=%q", code, errOut)
	}
	if code, _, errOut := runArgs("--config", fixture, "orders-prod", "--tab", "groups"); code != 2 ||
		!strings.Contains(errOut, `unknown tab "groups" for postgres (tabs: tables, query, activity, info or 1-4)`) {
		t.Fatalf("code=%d stderr=%q", code, errOut)
	}
	if code, _, errOut := runArgs("--config", fixture, "check", "nope"); code != 1 ||
		!strings.Contains(errOut, `unknown connection "nope" (see lode ls)`) {
		t.Fatalf("check unknown: code=%d stderr=%q", code, errOut)
	}
	// lode mcp refuses an unknown name before serving: stdout, the
	// protocol channel, stays empty.
	if code, out, errOut := runArgs("--config", fixture, "mcp", "nope"); code != 1 || out != "" || !strings.Contains(errOut, `unknown connection "nope"`) {
		t.Fatalf("mcp unknown: code=%d stdout=%q stderr=%q", code, out, errOut)
	}
	if code, out, errOut := runArgs("--config", "/nonexistent/lode.yaml", "mcp"); code != 1 || out != "" || errOut == "" {
		t.Fatalf("mcp without a config: code=%d stdout=%q stderr=%q", code, out, errOut)
	}
}

func TestWarnNoneServed(t *testing.T) {
	var b bytes.Buffer
	warnNoneServed(&b, []string{"db"})
	if b.Len() != 0 {
		t.Errorf("warned with a connection served: %q", b.String())
	}
	warnNoneServed(&b, nil)
	if !strings.Contains(b.String(), "warning: no connection has mcp: true") {
		t.Errorf("stderr = %q", b.String())
	}
}

// TestRunMCPNotOptedIn: lode mcp refuses to serve a named connection
// without mcp: true, before serving.
func TestRunMCPNotOptedIn(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	data := "connections:\n  - name: db\n    type: redis\n    url: redis://localhost:6379\n"
	if err := os.WriteFile(cfg, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runArgs("--config", cfg, "mcp", "db")
	if code != 1 || out != "" || !strings.Contains(errOut, `connection "db" is not served to coding agents: add mcp: true to it in the config`) {
		t.Fatalf("mcp db: code=%d stdout=%q stderr=%q", code, out, errOut)
	}
}
