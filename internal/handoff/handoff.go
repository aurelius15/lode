// Package handoff prepares runs of external tools on a connection (SPEC
// §6.7): usql for SQL, redis-cli / valkey-cli for Redis and kcat for
// Kafka. The UI hands the terminal to a Launch with tea.Exec and resumes
// when the tool exits.
//
// Secrets never go into argv, which every user of the machine can read
// (SPEC §7.3). Each tool gets its password through the channel it
// documents: a temporary file (0600 in a 0700 directory, removed when the
// tool exits and on every error) or one environment variable. The rest of
// the environment is the user's own, with earlier copies of the variables
// a launch sets removed.
package handoff

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/aurelius15/lode/internal/config"
)

// Tools.
const (
	ToolUsql      = "usql"
	ToolRedisCLI  = "redis-cli"
	ToolValkeyCLI = "valkey-cli"
	ToolKcat      = "kcat"
)

// Launch is a prepared run of an external tool. It implements
// tea.ExecCommand (Run, SetStdin, SetStdout, SetStderr) structurally,
// without importing bubbletea.
//
// Cmd.Args never holds a secret; Cmd.Env may (the tool's password
// variable) and must not be logged. A Launch logs safely through slog
// (LogValue). Run removes the temporary directory when the tool exits;
// call Cleanup too when Run may not be called (tea.Exec skips Run when it
// cannot release the terminal).
type Launch struct {
	// Tool is "usql", "redis-cli", "valkey-cli" or "kcat".
	Tool string
	// Cmd has Path, Args and Env set; SetStd* set its stdio.
	Cmd *exec.Cmd
	// Warning is printed as one line on the terminal before the tool
	// starts ("" for none).
	Warning string

	dir    string    // temporary directory, "" when none
	stdout io.Writer // where Warning goes
	vars   []string  // names of the variables set, for logs

	mu      sync.Mutex
	cleaned bool
}

// Run prints Warning (if any) to stdout, runs the tool and always removes
// the temporary directory, also when the tool cannot start.
func (l *Launch) Run() error {
	if l.Warning != "" {
		w := l.stdout
		if w == nil {
			w = os.Stdout
		}
		_, _ = fmt.Fprintln(w, l.Warning)
	}
	err := l.Cmd.Run()
	if cerr := l.Cleanup(); cerr != nil {
		err = errors.Join(err, cerr)
	}
	return err
}

// SetStdin implements tea.ExecCommand.
func (l *Launch) SetStdin(r io.Reader) { l.Cmd.Stdin = r }

// SetStdout implements tea.ExecCommand; Warning is written there too.
func (l *Launch) SetStdout(w io.Writer) {
	l.Cmd.Stdout = w
	l.stdout = w
}

// SetStderr implements tea.ExecCommand.
func (l *Launch) SetStderr(w io.Writer) { l.Cmd.Stderr = w }

// Cleanup removes the temporary directory. It is idempotent and safe to
// call from several goroutines.
func (l *Launch) Cleanup() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cleaned || l.dir == "" {
		return nil
	}
	l.cleaned = true
	if err := os.RemoveAll(l.dir); err != nil {
		return fmt.Errorf("%s: removing temporary files: %w", l.Tool, err)
	}
	return nil
}

// TempDir is the launch's temporary directory, "" when it has none.
func (l *Launch) TempDir() string { return l.dir }

// Vars are the names of the environment variables the launch sets (never
// their values).
func (l *Launch) Vars() []string { return slices.Clone(l.vars) }

// LogValue implements slog.LogValuer: the tool, its arguments (which hold
// no secret), the names of the variables set and whether there are
// temporary files — never the environment's values.
func (l *Launch) LogValue() slog.Value {
	var args []string
	if l.Cmd != nil && len(l.Cmd.Args) > 1 {
		args = l.Cmd.Args[1:]
	}
	return slog.GroupValue(
		slog.String("tool", l.Tool),
		slog.Any("args", args),
		slog.Any("env", l.vars),
		slog.Bool("tempfiles", l.dir != ""),
	)
}

// NotInstalledError says that a tool is not on PATH and how to install it.
type NotInstalledError struct{ Tool, Formula string }

func (e *NotInstalledError) Error() string {
	return e.Tool + " is not installed — install with: brew install " + e.Formula
}

// Env is what a launch takes from the system; the zero value uses the
// real one.
type Env struct {
	// LookPath finds a tool; exec.LookPath when nil.
	LookPath func(file string) (string, error)
	// TempDir is the parent of temporary directories; os.TempDir() when "".
	TempDir string
	// Environ is the base environment; os.Environ() when nil.
	Environ []string
}

// Installed returns the tool a connection type hands off to, as the
// constructors look it up (redis-cli, else valkey-cli), so the UI can name
// it, or say how to install it before resolving a password (which may
// prompt). The error is a *NotInstalledError.
func Installed(e Env, t config.Type) (string, error) {
	switch {
	case t.IsSQL():
		_, err := e.find(ToolUsql, UsqlFormula)
		return ToolUsql, err
	case t == config.TypeRedis:
		if _, err := e.find(ToolRedisCLI, RedisFormula); err == nil {
			return ToolRedisCLI, nil
		}
		if _, err := e.find(ToolValkeyCLI, ValkeyFormula); err == nil {
			return ToolValkeyCLI, nil
		}
		return ToolRedisCLI, &NotInstalledError{Tool: ToolRedisCLI, Formula: RedisFormula}
	case t == config.TypeKafka:
		_, err := e.find(ToolKcat, KcatFormula)
		return ToolKcat, err
	}
	return "", fmt.Errorf("no hand-off tool for %q connections", t)
}

// find looks a tool up; any failure means it is not installed.
func (e Env) find(tool, formula string) (string, error) {
	look := e.LookPath
	if look == nil {
		look = exec.LookPath
	}
	path, err := look(tool)
	if err != nil || path == "" {
		return "", &NotInstalledError{Tool: tool, Formula: formula}
	}
	return path, nil
}

func (e Env) environ() []string {
	if e.Environ == nil {
		return os.Environ()
	}
	return slices.Clone(e.Environ)
}

// newLaunch prepares a run of tool at path with args in e's environment,
// without the variables in unset.
func newLaunch(e Env, tool, path string, args []string, unset ...string) *Launch {
	l := &Launch{Tool: tool, Cmd: &exec.Cmd{Path: path, Args: append([]string{tool}, args...), Env: e.environ()}}
	for _, name := range unset {
		l.unsetVar(name)
	}
	return l
}

// setVar sets an environment variable of the tool, replacing every
// earlier copy.
func (l *Launch) setVar(name, value string) {
	l.unsetVar(name)
	l.Cmd.Env = append(l.Cmd.Env, name+"="+value)
	l.vars = append(l.vars, name)
}

// unsetVar removes every copy of a variable from the tool's environment.
func (l *Launch) unsetVar(name string) {
	l.Cmd.Env = slices.DeleteFunc(l.Cmd.Env, func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return k == name
	})
}

// mkdir creates the launch's temporary directory (0700, os.MkdirTemp).
func (l *Launch) mkdir(e Env) error {
	dir, err := os.MkdirTemp(e.TempDir, "lode-"+l.Tool+"-*")
	if err != nil {
		return fmt.Errorf("%s: creating temporary files: %w", l.Tool, err)
	}
	l.dir = dir
	return nil
}

// writeFile writes a new file of mode 0600; a variable so tests can make
// it fail.
var writeFile = func(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// file writes name in the launch's temporary directory and returns its
// path. Errors never contain the data.
func (l *Launch) file(name string, data []byte) (string, error) {
	path := filepath.Join(l.dir, name)
	if err := writeFile(path, data); err != nil {
		return "", fmt.Errorf("%s: writing %s: %w", l.Tool, name, err)
	}
	return path, nil
}
