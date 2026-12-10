// Command lode is a terminal UI for MySQL, MariaDB, PostgreSQL, Redis and
// Kafka.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/backend/kafka"
	"github.com/aurelius15/lode/internal/backend/redis"
	"github.com/aurelius15/lode/internal/backend/sqldb"
	"github.com/aurelius15/lode/internal/cli"
	"github.com/aurelius15/lode/internal/clipboard"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/mcpserver"
	"github.com/aurelius15/lode/internal/secret"
	"github.com/aurelius15/lode/internal/tui"
	"github.com/aurelius15/lode/internal/tui/kafkaws"
	"github.com/aurelius15/lode/internal/tui/redisws"
	"github.com/aurelius15/lode/internal/tui/sqlws"
	"github.com/aurelius15/lode/internal/tui/workspace"
)

// Set by the release build (-ldflags "-X main.version=…").
var (
	version = ""
	commit  = ""
	date    = ""
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	inv, err := cli.Parse(args)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n\n%s", err, cli.Usage)
		return cli.ExitUsage
	}
	switch inv.Command {
	case cli.CmdHelp:
		fmt.Fprint(stdout, cli.Usage)
		return cli.ExitOK
	case cli.CmdVersion:
		return cli.Version(stdout, buildInfo())
	}

	path, err := config.Path(inv.ConfigFlag)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return cli.ExitFailure
	}
	if inv.Command == cli.CmdConfigPath {
		return cli.ConfigPath(stdout, path)
	}
	if inv.Command == cli.CmdConfigEdit {
		return cli.ConfigEdit(stdout, stderr, path)
	}

	log, closeLog := openLog(inv.Debug, stderr)
	defer closeLog()

	cfg := config.Load(path)
	for _, p := range cfg.Problems {
		log.Debug("config problem", "severity", p.Severity.String(), "problem", p.String())
	}

	switch inv.Command {
	case cli.CmdLs:
		return cli.Ls(stdout, stderr, cfg)
	case cli.CmdCheck:
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		checker := backend.NewChecker(secret.NewResolver(false), cfg.Defaults.Timeout)
		return cli.Check(ctx, stdout, stderr, cfg, loggedCheck(log, checker), inv.Names)
	case cli.CmdMCP:
		return runMCP(inv, cfg, log, stderr)
	}
	return runTUI(inv, cfg, log, stderr)
}

func runTUI(inv cli.Invocation, cfg *config.Config, log *slog.Logger, stderr io.Writer) int {
	tab := 0
	if inv.Open != "" {
		c, ok := cfg.Lookup(inv.Open)
		if !ok {
			fmt.Fprintf(stderr, "error: unknown connection %q (see lode ls)\n", inv.Open)
			return cli.ExitFailure
		}
		if !c.Valid {
			fmt.Fprintf(stderr, "error: connection %q has config errors:\n", inv.Open)
			for _, p := range cfg.ProblemsFor(c.Name) {
				fmt.Fprintf(stderr, "  %s\n", p)
			}
			return cli.ExitFailure
		}
		if inv.Tab != "" {
			kind := backend.KindOf(c.Type)
			tab = workspace.TabIndex(kind, inv.Tab)
			if tab < 0 {
				fmt.Fprintf(stderr, "error: unknown tab %q for %s (tabs: %s)\n", inv.Tab, c.Type, workspace.TabChoices(kind))
				return cli.ExitUsage
			}
		}
	}

	// Query the terminal background (OSC 11) before Bubble Tea takes over
	// stdin, so the reply cannot race key input; the result is cached.
	lipgloss.HasDarkBackground()

	// One caching resolver for checks and workspaces. Workspaces and
	// hand-offs use the cached value, so opening one does not prompt
	// again; checks read every source again (a secret created or changed
	// while lode runs shows on `c` / `r`) and cache what they read.
	secrets := secret.NewResolver(true)
	checker := backend.NewChecker(secrets, cfg.Defaults.Timeout)
	// Query history lives in ~/.local/state/lode/history; without a home
	// directory it is kept in memory only.
	home, _ := os.UserHomeDir()
	stateDir := ""
	if home != "" {
		stateDir = filepath.Join(home, ".local", "state", "lode")
	}
	model := tui.New(tui.Options{
		HomeDir:   home,
		StateDir:  stateDir,
		Config:    cfg,
		Checker:   loggedCheck(log, checker),
		OpenSQL:   loggedOpenSQL(log, secrets),
		OpenKafka: loggedOpenKafka(log, secrets),
		OpenRedis: loggedOpenRedis(log, secrets),
		// Hand-offs (usql, redis-cli, kcat) resolve the credentials
		// through the same cache; the password reaches the tool through a
		// file or one environment variable, never argv (package handoff).
		Credentials: func(ctx context.Context, c config.Connection) (config.Connection, secret.Value, error) {
			return backend.Credentials(ctx, secrets, &c)
		},
		Editor: cli.EditorCommand,
		Copy:   clipboard.Copy,
		Open:   inv.Open,
		Tab:    tab,
		Log:    log,
	})
	p := tea.NewProgram(model, tea.WithAltScreen(), tea.WithMouseCellMotion())
	if _, err := p.Run(); err != nil && !errors.Is(err, tea.ErrProgramKilled) {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return cli.ExitFailure
	}
	return cli.ExitOK
}

// runMCP serves the connections inv names to a coding agent over MCP on
// stdin / stdout (SPEC §5, §7.4). Nothing else may write to stdout: it
// carries the protocol. Problems go to stderr, which MCP clients log.
func runMCP(inv cli.Invocation, cfg *config.Config, log *slog.Logger, stderr io.Writer) int {
	if cli.Fatal(cfg) {
		for _, p := range cfg.FileProblems() {
			fmt.Fprintf(stderr, "error: %s\n", p)
		}
		return cli.ExitFailure
	}
	// One caching resolver, as in the TUI: a keychain or password-manager
	// prompt comes once per connection, not once per tool call; a
	// check_connection reads the sources again.
	secrets := secret.NewResolver(true)
	checker := backend.NewChecker(secrets, cfg.Defaults.Timeout)
	srv, err := mcpserver.New(mcpserver.Options{
		Config:    cfg,
		Names:     inv.Names,
		Version:   buildInfo().Version,
		Check:     loggedCheck(log, checker),
		OpenSQL:   mcpserver.OpenSQLFunc(loggedOpenSQL(log, secrets)),
		OpenRedis: mcpserver.OpenRedisFunc(loggedOpenRedis(log, secrets)),
		OpenKafka: mcpserver.OpenKafkaFunc(loggedOpenKafka(log, secrets)),
		Log:       log,
	})
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return cli.ExitFailure
	}
	names := make([]string, 0, len(srv.Connections()))
	for _, c := range srv.Connections() {
		names = append(names, c.Name)
	}
	log.Debug("mcp serving", "conns", names)
	warnNoneServed(stderr, names)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := srv.Run(ctx, &mcp.StdioTransport{}); err != nil && ctx.Err() == nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return cli.ExitFailure
	}
	return cli.ExitOK
}

// warnNoneServed tells the user, on stderr (which MCP clients log), when
// lode mcp serves no connection.
func warnNoneServed(stderr io.Writer, served []string) {
	if len(served) == 0 {
		fmt.Fprintln(stderr, "warning: no connection has mcp: true, so none is served; add it to the "+
			"connections coding agents may use (lode ls shows them)")
	}
}

func loggedCheck(log *slog.Logger, ch *backend.Checker) cli.CheckFunc {
	return func(ctx context.Context, c *config.Connection) backend.Result {
		r := ch.Check(ctx, c)
		if r.OK {
			log.Debug("check ok", "conn", c.Name, "version", r.Version, "latency", r.Latency, "elapsed", r.Elapsed)
		} else {
			log.Debug("check failed", "conn", c.Name, "err", r.Err, "elapsed", r.Elapsed)
		}
		if len(r.SecretsChanged) > 0 {
			// Sources only (keychain:, env:, cmd:), never values.
			log.Debug("check read changed secrets", "conn", c.Name, "sources", r.SecretsChanged)
		}
		return r
	}
}

// loggedOpenSQL opens SQL workspace backends. Only the connection name and
// the error are logged; errors never contain the secret.
func loggedOpenSQL(log *slog.Logger, secrets *secret.Resolver) sqlws.OpenFunc {
	return func(ctx context.Context, c config.Connection, timeout time.Duration) (sqldb.SQL, error) {
		db, err := backend.OpenSQL(ctx, secrets, &c, timeout)
		if err != nil {
			log.Debug("open sql backend failed", "conn", c.Name, "err", err)
		} else {
			log.Debug("open sql backend", "conn", c.Name)
		}
		return db, err
	}
}

// loggedOpenKafka opens Kafka workspace backends, logging like
// loggedOpenSQL.
func loggedOpenKafka(log *slog.Logger, secrets *secret.Resolver) kafkaws.OpenFunc {
	return func(ctx context.Context, c config.Connection, timeout time.Duration) (kafka.Kafka, error) {
		cl, err := backend.OpenKafka(ctx, secrets, &c, timeout)
		if err != nil {
			log.Debug("open kafka backend failed", "conn", c.Name, "err", err)
		} else {
			log.Debug("open kafka backend", "conn", c.Name)
		}
		return cl, err
	}
}

// loggedOpenRedis opens Redis workspace backends, logging like
// loggedOpenSQL.
func loggedOpenRedis(log *slog.Logger, secrets *secret.Resolver) redisws.OpenFunc {
	return func(ctx context.Context, c config.Connection, timeout time.Duration) (redis.Redis, error) {
		cl, err := backend.OpenRedis(ctx, secrets, &c, timeout)
		if err != nil {
			log.Debug("open redis backend failed", "conn", c.Name, "err", err)
			return nil, err
		}
		log.Debug("open redis backend", "conn", c.Name)
		return cl, nil
	}
}

// openLog returns the debug logger: ~/.local/state/lode/debug.log with
// --debug, otherwise a discarding logger. Secrets never reach the log:
// secret.Value redacts itself and only sources are logged.
func openLog(enabled bool, stderr io.Writer) (*slog.Logger, func()) {
	discard := slog.New(slog.DiscardHandler)
	if !enabled {
		return discard, func() {}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintf(stderr, "warning: debug log disabled: %v\n", err)
		return discard, func() {}
	}
	dir := filepath.Join(home, ".local", "state", "lode")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fmt.Fprintf(stderr, "warning: debug log disabled: %v\n", err)
		return discard, func() {}
	}
	f, err := os.OpenFile(filepath.Join(dir, "debug.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		fmt.Fprintf(stderr, "warning: debug log disabled: %v\n", err)
		return discard, func() {}
	}
	log := slog.New(slog.NewTextHandler(f, &slog.HandlerOptions{Level: slog.LevelDebug}))
	log.Debug("lode started", "version", cli.VersionString(buildInfo()))
	return log, func() { _ = f.Close() }
}

func buildInfo() cli.BuildInfo {
	b := cli.BuildInfo{Version: version, Commit: commit, Date: date}
	if bi, ok := debug.ReadBuildInfo(); ok {
		if b.Version == "" && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
			b.Version = bi.Main.Version
		}
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				if b.Commit == "" && len(s.Value) >= 7 {
					b.Commit = s.Value[:7]
				}
			case "vcs.time":
				if b.Date == "" && len(s.Value) >= 10 {
					b.Date = s.Value[:10]
				}
			}
		}
	}
	return b
}
