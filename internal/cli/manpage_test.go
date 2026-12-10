package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/config"
)

// The usage text lists every command and flag with its summary.
func TestUsageFromDocs(t *testing.T) {
	for _, d := range append(append([]Doc{}, Commands...), Flags...) {
		if !strings.Contains(Usage, d.Synopsis) || !strings.Contains(Usage, d.Summary) {
			t.Errorf("usage misses %q", d.Synopsis)
		}
		if d.Detail == "" {
			t.Errorf("%q has no man page text", d.Synopsis)
		}
	}
}

// The man page is generated from the same definitions as the usage text,
// the config template, the key bindings and the tabs, so it cannot go
// stale; mandoc lints it when installed (macOS has it).
// The defaults text states each key's default and range, taken from the
// config constants (#38).
func TestManPageDefaultsValues(t *testing.T) {
	page := ManPage("0.1.0", "2026-12-01")
	for _, want := range []string{
		"default 1,000",
		"default 5s",
		"default 3s",
		"default 5,000",
		"1 to 100,000",
		"default 10,000",
		"1 to 1,000,000",
		`default ":"`,
		"1 to 8 characters",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("man page misses %q", want)
		}
	}
}

func TestManPage(t *testing.T) {
	page := ManPage("0.1.0", "2026-12-01")
	want := []string{
		`.TH "LODE" "1" "2026-12-01" "lode 0.1.0"`,
		".SH NAME", ".SH SYNOPSIS", ".SH COMMANDS", ".SH OPTIONS", ".SH CONFIGURATION",
		".SH PASSWORD SOURCES", ".SH KEYS", ".SH SAFETY", ".SH HAND-OFF", ".SH ENVIRONMENT",
		".SH FILES", ".SH EXIT STATUS",
		// Options are written with \- so they can be copied.
		`\fB\-\-config\fR \fIpath\fR`, `\fB\-\-debug\fR`, `\fB\-\-tab\fR \fItab\fR`,
		`\fB\-\-version\fR`, `\fB\-h\fR, \fB\-\-help\fR`, `\fBcheck\fR [\fIname\fR...]`,
		"LODE_CONFIG", "~/.local/state/lode/history/", "debug.log", "keychain:service/account",
		"query_row_limit: 1000", "ctrl+o", "switch connection", "kcat(1)",
	}
	for _, k := range backend.Kinds {
		want = append(want, strings.Join(k.Tabs(), ", "))
	}
	for _, ty := range config.Types {
		want = append(want, string(ty))
	}
	// Every defaults key is documented in both lists, in the same order, so
	// a new one cannot go unlisted and the two lists cannot drift.
	if len(defaultsFields) != len(config.DefaultsKeys) {
		t.Fatalf("%d defaults descriptions, %d keys", len(defaultsFields), len(config.DefaultsKeys))
	}
	for i, k := range config.DefaultsKeys {
		if defaultsFields[i][0] != k {
			t.Errorf("defaults description %d is %q, want %q", i, defaultsFields[i][0], k)
		}
		want = append(want, bold(k), esc(defaultsFields[i][1]))
	}
	for _, c := range Commands {
		want = append(want, esc(c.Detail))
	}
	for _, f := range Flags {
		want = append(want, esc(f.Detail))
	}
	for _, w := range want {
		if !strings.Contains(page, w) {
			t.Errorf("man page misses %q", w)
		}
	}
	for i, line := range strings.Split(page, "\n") {
		if strings.HasPrefix(line, "'") || (strings.HasPrefix(line, ".") && !strings.HasPrefix(line, ".SH ") &&
			!strings.HasPrefix(line, ".TH ") && !isMacro(line)) {
			t.Errorf("line %d is an unintended control line: %q", i+1, line)
		}
		for _, r := range line {
			if r > 0x7e {
				t.Errorf("line %d has an unescaped non-ASCII rune: %q", i+1, line)
				break
			}
		}
	}

	mandoc, err := exec.LookPath("mandoc")
	if err != nil {
		t.Skip("mandoc not installed")
	}
	path := filepath.Join(t.TempDir(), "lode.1")
	if err := os.WriteFile(path, []byte(page), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(mandoc, "-T", "lint", "-W", "warning", path).CombinedOutput(); err != nil {
		t.Fatalf("mandoc lint: %v\n%s", err, out)
	}
}

func isMacro(line string) bool {
	for _, m := range []string{".PP", ".TP", ".nf", ".fi", ".RS 4", ".RE"} {
		if line == m {
			return true
		}
	}
	return false
}

// Text that starts with a control character or holds backslashes,
// minus signs and non-ASCII runes is escaped.
func TestManEscape(t *testing.T) {
	for in, want := range map[string]string{
		"x.hidden":  `x.hidden`,
		"'quote":    `'quote`,
		`a\b`:       `a\eb`,
		"--tab":     `\-\-tab`,
		"lode — UI": `lode \[u2014] UI`,
	} {
		if got := esc(in); got != want {
			t.Errorf("esc(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{".hidden": `\&.hidden`, "'quote": `\&'quote`, "a.b": "a.b"} {
		if got := textLine(in); got != want {
			t.Errorf("textLine(%q) = %q, want %q", in, got, want)
		}
	}
	if got := synopsis("lode config path | edit"); got != `\fBlode\fR \fBconfig\fR \fBpath\fR | \fBedit\fR` {
		t.Errorf("synopsis %q", got)
	}
}
