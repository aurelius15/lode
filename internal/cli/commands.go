package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"text/tabwriter"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/config"
)

// Exit codes.
const (
	ExitOK      = 0
	ExitFailure = 1
	ExitUsage   = 2
)

// CheckFunc checks one connection.
type CheckFunc = backend.CheckFunc

// Ls prints the connections (name, type, env, readonly, mcp). Config
// problems go to errw. It returns ExitFailure when the file itself cannot
// be used.
func Ls(w, errw io.Writer, cfg *config.Config) int {
	printProblems(errw, cfg.Problems)
	if Fatal(cfg) {
		return ExitFailure
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tTYPE\tENV\tREADONLY\tMCP")
	for i := range cfg.Connections {
		c := &cfg.Connections[i]
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", c.Name, typeLabel(c), envLabel(c.Env), yesNo(c.IsReadOnly()), mcpLabel(c))
	}
	_ = tw.Flush()
	return ExitOK
}

// Check checks the named connections (all when names is empty) in parallel
// and prints a table in config order. It returns ExitFailure when any check
// fails, a name is unknown or the config file cannot be used.
func Check(ctx context.Context, w, errw io.Writer, cfg *config.Config, check CheckFunc, names []string) int {
	if Fatal(cfg) {
		printProblems(errw, cfg.Problems)
		return ExitFailure
	}
	conns, unknown := selectConns(cfg, names)
	if len(unknown) > 0 {
		for _, n := range unknown {
			fmt.Fprintf(errw, "error: unknown connection %q\n", n)
		}
		return ExitFailure
	}
	if len(conns) == 0 {
		printProblems(errw, cfg.Problems)
		fmt.Fprintln(errw, "no connections to check")
		return ExitFailure
	}

	results := make([]backend.Result, len(conns))
	var wg sync.WaitGroup
	for i, c := range conns {
		wg.Go(func() { results[i] = check(ctx, c) })
	}
	wg.Wait()

	failed := 0
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tTYPE\tENV\tSTATUS\tVERSION\tLATENCY\tERROR")
	for i, c := range conns {
		r := results[i]
		status, errMsg := "ok", ""
		if !r.OK {
			failed++
			status = "FAIL"
			if r.Err != nil {
				errMsg = oneLine(r.Err.Error())
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			c.Name, typeLabel(c), envLabel(c.Env), status, r.Version, r.LatencyString(), errMsg)
	}
	_ = tw.Flush()

	var probs []config.Problem
	probs = append(probs, cfg.FileProblems()...)
	for _, c := range conns {
		probs = append(probs, cfg.ProblemsFor(c.Name)...)
	}
	printProblems(errw, probs)

	if failed > 0 {
		return ExitFailure
	}
	return ExitOK
}

// ConfigPath prints the config path.
func ConfigPath(w io.Writer, path string) int {
	fmt.Fprintln(w, path)
	return ExitOK
}

// EditorCommand returns a command that opens path in $VISUAL / $EDITOR
// (default vi). The editor string may contain arguments ("code -w"); the
// path is passed as a separate argument so it is never shell-interpreted.
func EditorCommand(path string) *exec.Cmd {
	return exec.Command("/bin/sh", "-c", `exec ${VISUAL:-${EDITOR:-vi}} "$1"`, "lode-editor", path)
}

// ConfigEdit creates the config from a template if needed and opens it in
// the editor.
func ConfigEdit(w, errw io.Writer, path string) int {
	created, err := config.EnsureFile(path)
	if err != nil {
		fmt.Fprintf(errw, "error: %v\n", err)
		return ExitFailure
	}
	if created {
		fmt.Fprintf(w, "created %s\n", path)
	}
	cmd := EditorCommand(path)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(errw, "error: editor: %v\n", err)
		return ExitFailure
	}
	cfg := config.Load(path)
	printProblems(errw, cfg.Problems)
	return ExitOK
}

// BuildInfo describes the binary.
type BuildInfo struct {
	Version string
	Commit  string
	Date    string
}

// Version prints the version line.
func Version(w io.Writer, b BuildInfo) int {
	fmt.Fprintln(w, VersionString(b))
	return ExitOK
}

// VersionString formats the build info, e.g.
// "lode 0.1.0 (abc1234, 2026-11-30) go1.27.4 darwin/arm64".
func VersionString(b BuildInfo) string {
	v := b.Version
	if v == "" {
		v = "dev"
	}
	var meta []string
	if b.Commit != "" {
		meta = append(meta, b.Commit)
	}
	if b.Date != "" {
		meta = append(meta, b.Date)
	}
	s := "lode " + v
	if len(meta) > 0 {
		s += " (" + strings.Join(meta, ", ") + ")"
	}
	return fmt.Sprintf("%s %s %s/%s", s, runtime.Version(), runtime.GOOS, runtime.GOARCH)
}

func selectConns(cfg *config.Config, names []string) (conns []*config.Connection, unknown []string) {
	if len(names) == 0 {
		for i := range cfg.Connections {
			conns = append(conns, &cfg.Connections[i])
		}
		return conns, nil
	}
	seen := map[string]bool{}
	for _, n := range names {
		if seen[n] {
			continue
		}
		seen[n] = true
		c, ok := cfg.Lookup(n)
		if !ok {
			unknown = append(unknown, n)
			continue
		}
		conns = append(conns, c)
	}
	return conns, unknown
}

// Fatal reports whether the file itself is unusable (missing, unreadable or
// not valid YAML), as opposed to problems with single connections.
func Fatal(cfg *config.Config) bool {
	for _, p := range cfg.FileProblems() {
		if p.Severity == config.SeverityError && len(cfg.Connections) == 0 {
			return true
		}
	}
	return false
}

func printProblems(w io.Writer, probs []config.Problem) {
	for _, p := range probs {
		fmt.Fprintf(w, "%s: %s\n", p.Severity, p)
	}
}

func typeLabel(c *config.Connection) string {
	if c.IsCluster() {
		return string(c.Type) + " (cluster)"
	}
	if c.Type == "" {
		return "-"
	}
	return string(c.Type)
}

func envLabel(e config.Env) string {
	if e == config.EnvNone {
		return "-"
	}
	return string(e)
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// mcpLabel says when lode mcp serves c: yes (also with no names given),
// named (only when named) or no (mcp: false).
func mcpLabel(c *config.Connection) string {
	switch c.MCPAccess() {
	case config.MCPNamed:
		return "named"
	case config.MCPHidden:
		return "no"
	default:
		return "yes"
	}
}

// oneLine collapses all whitespace runs (drivers return multi-line errors).
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
