package tui

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/handoff"
	"github.com/aurelius15/lode/internal/secret"
	"github.com/aurelius15/lode/internal/tui/workspace"
)

const handoffSecret = "s3cret-handoff"

// launched is what the fake exec saw when a tool was handed the
// terminal: the launch and its temporary files (read before the tool
// "exits").
type launched struct {
	launch *handoff.Launch
	files  map[string]string      // base name → content
	modes  map[string]os.FileMode // base name → mode
	dir    os.FileMode            // temporary directory mode
}

// handoffRig records hand-offs instead of running the tools.
type handoffRig struct {
	tools    []string
	secrets  int
	launches []launched
}

func (r *handoffRig) options(t *testing.T) Options {
	return Options{
		Handoff: handoff.Env{
			LookPath: func(file string) (string, error) {
				if slices.Contains(r.tools, file) {
					return "/opt/bin/" + file, nil
				}
				return "", exec.ErrNotFound
			},
			TempDir: t.TempDir(),
			Environ: []string{"PATH=/usr/bin:/bin", "HOME=/home/lode"},
		},
		Credentials: func(_ context.Context, c config.Connection) (config.Connection, secret.Value, error) {
			r.secrets++
			if c.PasswordSource() == "" {
				return c, secret.Value{}, nil
			}
			return c, secret.New(handoffSecret), nil
		},
		Exec: func(c tea.ExecCommand, fn tea.ExecCallback) tea.Cmd {
			l := c.(*handoff.Launch)
			rec := launched{launch: l, files: map[string]string{}, modes: map[string]os.FileMode{}}
			if dir := l.TempDir(); dir != "" {
				st, err := os.Stat(dir)
				if err != nil {
					t.Fatal(err)
				}
				rec.dir = st.Mode().Perm()
				ents, _ := os.ReadDir(dir)
				for _, e := range ents {
					b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
					info, _ := e.Info()
					rec.files[e.Name()] = string(b)
					rec.modes[e.Name()] = info.Mode().Perm()
				}
			}
			r.launches = append(r.launches, rec)
			return func() tea.Msg { return fn(nil) }
		},
	}
}

func (r *handoffRig) last(t *testing.T) launched {
	t.Helper()
	if len(r.launches) == 0 {
		t.Fatal("nothing was handed off")
	}
	return r.launches[len(r.launches)-1]
}

// checkNoSecret asserts the secret is in no argument and only in the
// allowed environment variables.
func checkNoSecret(t *testing.T, l *handoff.Launch, allowed ...string) {
	t.Helper()
	for _, a := range l.Cmd.Args {
		if strings.Contains(a, handoffSecret) {
			t.Fatalf("secret in argv: %q", l.Cmd.Args)
		}
	}
	for _, kv := range l.Cmd.Env {
		name, val, _ := strings.Cut(kv, "=")
		if strings.Contains(val, handoffSecret) && !slices.Contains(allowed, name) {
			t.Fatalf("secret in %s", name)
		}
	}
}

func envValue(l *handoff.Launch, name string) string {
	for _, kv := range l.Cmd.Env {
		if k, v, _ := strings.Cut(kv, "="); k == name {
			return v
		}
	}
	return ""
}

// u opens usql from every SQL tab; on a read-only (prod) connection the
// URL carries the read-only session parameter, the password goes through
// a 0600 passfile, and the files are gone after the tool exits.
func TestHandoffUsql(t *testing.T) {
	rig := &handoffRig{tools: []string{handoff.ToolUsql}}
	m := openByFilter(t, newModel(t, rig.options(t), 120, 30), "orders-prod")
	m = drive(t, m, keyMsg("u"))
	l := rig.last(t)
	if l.launch.Tool != handoff.ToolUsql {
		t.Fatalf("tool %s", l.launch.Tool)
	}
	args := strings.Join(l.launch.Cmd.Args, " ")
	if !strings.Contains(args, "default_transaction_read_only") {
		t.Fatalf("read-only not carried over: %s", args)
	}
	checkNoSecret(t, l.launch, "USQL_DSN")
	pass := envValue(l.launch, "PGPASSFILE")
	if pass == "" || !strings.Contains(l.files[filepath.Base(pass)], handoffSecret) {
		t.Fatalf("no passfile with the password: %v", l.files)
	}
	if l.modes[filepath.Base(pass)] != 0o600 || l.dir != 0o700 {
		t.Fatalf("modes: file %v dir %v", l.modes, l.dir)
	}
	if _, err := os.Stat(l.launch.TempDir()); !os.IsNotExist(err) {
		t.Fatalf("temporary files left after the tool exited: %v", err)
	}
	mustContain(t, m, "back", "back from usql")

	// The other tabs hand off too (the editor needs esc first).
	for _, keys := range [][]tea.Msg{
		{keyMsg("2"), keyMsg("esc"), keyMsg("u")},
		{keyMsg("3"), keyMsg("u")},
		{keyMsg("4"), keyMsg("u")},
	} {
		before := len(rig.launches)
		m = drive(t, m, keys...)
		if len(rig.launches) != before+1 {
			t.Fatalf("u after %v did not hand off", keys[0])
		}
	}
	// While the editor has focus, u is text.
	before := len(rig.launches)
	_ = drive(t, m, keyMsg("2"), keyMsg("i"), keyMsg("u"))
	if len(rig.launches) != before {
		t.Fatal("u in the editor handed off")
	}
}

// Review: a launch prepared but not started (its password file written)
// is removed when lode quits first, and one prepared after quitting is
// removed at once; a launch for a workspace that was left says so.
func TestHandoffPendingFilesRemoved(t *testing.T) {
	rig := &handoffRig{tools: []string{handoff.ToolUsql}}
	m := openByFilter(t, newModel(t, rig.options(t), 120, 30), "orders-prod")
	ready := func() handoffReadyMsg {
		t.Helper()
		found, ok := m.handoff(workspace.HandoffMsg{Conn: "orders-prod"})().(handoffFoundMsg)
		if !ok || found.err != nil || found.tool != handoff.ToolUsql {
			t.Fatalf("not found: %+v", found)
		}
		msg, ok := m.handoffFound(found)().(handoffReadyMsg)
		if !ok || msg.err != nil || msg.launch.TempDir() == "" {
			t.Fatalf("not prepared: %+v", msg)
		}
		return msg
	}
	gone := func(dir string) bool {
		_, err := os.Stat(dir)
		return os.IsNotExist(err)
	}

	// Left for home before the launch was ready: dropped with a note.
	left := ready()
	m = drive(t, m, keyMsg("h"))
	m.handoffReady(left)
	if !gone(left.launch.TempDir()) || len(rig.launches) != 0 {
		t.Fatal("a launch for a hidden workspace was started or kept its files")
	}
	m = openByFilter(t, m, "orders-prod")

	pending := ready()
	_, _ = m.quit()
	if !gone(pending.launch.TempDir()) {
		t.Fatal("quitting left the password file of a pending launch")
	}
	found := m.handoff(workspace.HandoffMsg{Conn: "orders-prod"})().(handoffFoundMsg)
	if msg := m.handoffFound(found)().(handoffReadyMsg); msg.launch != nil || msg.err == nil {
		t.Fatalf("a launch prepared while quitting was kept: %+v", msg)
	}
	if entries, _ := os.ReadDir(m.opts.Handoff.TempDir); len(entries) != 0 {
		t.Fatalf("temporary files left: %v", entries)
	}
}

// A missing tool says how to install it, before any password prompt.
func TestHandoffNotInstalled(t *testing.T) {
	rig := &handoffRig{}
	m := openByFilter(t, newModel(t, rig.options(t), 120, 30), "orders-prod")
	m = drive(t, m, keyMsg("u"))
	mustContain(t, m, "install hint", "usql is not installed — install with: brew install "+handoff.UsqlFormula)
	if rig.secrets != 0 || len(rig.launches) != 0 {
		t.Fatalf("password resolved %d times, %d launches", rig.secrets, len(rig.launches))
	}
	m = openByFilter(t, drive(t, m, keyMsg("h")), "kafka-local")
	m = drive(t, m, keyMsg("k"))
	mustContain(t, m, "kcat hint", "kcat is not installed — install with: brew install kcat")
}

// redis-cli: cluster and TLS flags, the password only in REDISCLI_AUTH,
// and the read-only warning printed before the tool starts.
func TestHandoffRedisCLI(t *testing.T) {
	rig := &handoffRig{tools: []string{handoff.ToolRedisCLI}}
	m := openByFilter(t, newModel(t, rig.options(t), 120, 30), "cache-prod")
	m = drive(t, m, keyMsg("u"))
	l := rig.last(t).launch
	for _, want := range []string{"-c", "--tls"} {
		if !slices.Contains(l.Cmd.Args, want) {
			t.Fatalf("%s missing: %q", want, l.Cmd.Args)
		}
	}
	checkNoSecret(t, l, "REDISCLI_AUTH")
	if envValue(l, "REDISCLI_AUTH") != handoffSecret {
		t.Fatal("password not in REDISCLI_AUTH")
	}
	if !strings.Contains(l.Warning, "not read-only") {
		t.Fatalf("warning %q", l.Warning)
	}
	if l.TempDir() != "" {
		t.Fatal("redis-cli needs no temporary files")
	}

	// Standalone: the workspace's DB, from the Console and Activity too.
	m = openByFilter(t, drive(t, m, keyMsg("h")), "redis-local")
	if m.ActiveWorkspace() != "redis-local" {
		t.Fatalf("active %q:\n%s", m.ActiveWorkspace(), view(m))
	}
	m = drive(t, m, keyMsg("2"), paste("PING"), keyMsg("enter"), keyMsg("esc"), keyMsg("u"))
	l = rig.last(t).launch
	if l.Cmd.Args[2] == "localhost" && l.Cmd.Args[4] == "6380" {
		t.Fatalf("no hand-off from the console:\n%s", view(m))
	}
	if i := slices.Index(l.Cmd.Args, "-n"); i < 0 || l.Cmd.Args[i+1] != "0" || l.Warning != "" {
		t.Fatalf("args %q warning %q", l.Cmd.Args, l.Warning)
	}
	before := len(rig.launches)
	_ = drive(t, m, keyMsg("3"), keyMsg("u"), keyMsg("4"), keyMsg("u"))
	if len(rig.launches) != before+2 {
		t.Fatal("u from Activity / Info did not hand off")
	}
}

// M8: with only valkey-cli installed, the status bar names valkey-cli
// while it starts and when lode is back.
func TestHandoffValkeyCLIStatus(t *testing.T) {
	rig := &handoffRig{tools: []string{handoff.ToolValkeyCLI}}
	m := openByFilter(t, newModel(t, rig.options(t), 120, 30), "redis-local")
	found, ok := m.handoff(workspace.HandoffMsg{Conn: "redis-local"})().(handoffFoundMsg)
	if !ok || found.err != nil || found.tool != handoff.ToolValkeyCLI {
		t.Fatalf("found %+v", found)
	}
	if m.handoffFound(found) == nil {
		t.Fatal("nothing prepared")
	}
	mustContain(t, m, "starting", "starting valkey-cli…")
	mustNotContain(t, m, "starting", "starting redis-cli")
	m = drive(t, m, keyMsg("u"))
	if l := rig.last(t).launch; l.Tool != handoff.ToolValkeyCLI {
		t.Fatalf("tool %s", l.Tool)
	}
	mustContain(t, m, "back", "back from valkey-cli")
}

// k opens kcat on the Topics tab (from newest) and the Messages tab (its
// partition and start position) with a 0600 config file holding the SASL
// settings; k no longer moves up there, ↑ does.
func TestHandoffKcat(t *testing.T) {
	rig := &handoffRig{tools: []string{handoff.ToolKcat}}
	m := openByFilter(t, newModel(t, rig.options(t), 120, 30), "events-stage")
	m = drive(t, m, keyMsg("down"), keyMsg("k"))
	l := rig.last(t)
	args := l.launch.Cmd.Args
	topic := args[slices.Index(args, "-t")+1]
	if i := slices.Index(args, "-o"); i < 0 || args[i+1] != "end" || slices.Contains(args, "-p") {
		t.Fatalf("args %q", args)
	}
	checkNoSecret(t, l.launch)
	conf := l.files["kcat.conf"]
	for _, want := range []string{"sasl.password=" + handoffSecret, "security.protocol=SASL_SSL", "sasl.mechanisms=SCRAM-SHA-512", "bootstrap.servers=localhost:9093"} {
		if !strings.Contains(conf, want) {
			t.Fatalf("kcat.conf lacks %q:\n%s", want, conf)
		}
	}
	if l.modes["kcat.conf"] != 0o600 {
		t.Fatalf("mode %v", l.modes["kcat.conf"])
	}
	if _, err := os.Stat(l.launch.TempDir()); !os.IsNotExist(err) {
		t.Fatal("kcat.conf left behind")
	}

	// Messages: read the topic from oldest, then k.
	m = drive(t, m, keyMsg("enter"))
	m = drive(t, m, keyMsg("o"), tea.KeyMsg{Type: tea.KeyRight}, tea.KeyMsg{Type: tea.KeyRight}, keyMsg("enter"))
	m = drive(t, m, keyMsg("k"))
	args = rig.last(t).launch.Cmd.Args
	if args[slices.Index(args, "-t")+1] != topic || args[slices.Index(args, "-o")+1] != "beginning" {
		t.Fatalf("messages args %q (topic %s)", args, topic)
	}
	mustContain(t, m, "back", "back from kcat")
}

// A user name from a source reaches the tools resolved (the usql URL, the
// kcat config file), while the home screen shows the source.
func TestHandoffUserSource(t *testing.T) {
	cfg := config.Parse("test.yaml", []byte(`connections:
  - name: orders-src
    type: postgres
    url: postgres://localhost:5432/orders?sslmode=disable
    username: env:LODE_ORDERS_USER
    password: env:LODE_ORDERS_PASSWORD
  - name: events-src
    type: kafka
    brokers: [localhost:9093]
    tls: true
    sasl:
      mechanism: scram-sha-512
      username: env:LODE_EVENTS_USER
      password: env:LODE_EVENTS_PASSWORD
`))
	if len(cfg.Problems) > 0 {
		t.Fatalf("config problems: %v", cfg.Problems)
	}
	env := map[string]string{
		"LODE_ORDERS_USER": "ops", "LODE_ORDERS_PASSWORD": handoffSecret,
		"LODE_EVENTS_USER": "svc-events", "LODE_EVENTS_PASSWORD": handoffSecret,
	}
	res := secret.NewResolver(false)
	res.LookupEnv = func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}
	rig := &handoffRig{tools: []string{handoff.ToolUsql, handoff.ToolKcat}}
	opts := rig.options(t)
	opts.Config = cfg
	opts.Credentials = func(ctx context.Context, c config.Connection) (config.Connection, secret.Value, error) {
		return backend.Credentials(ctx, res, &c)
	}
	m := newModel(t, opts, 120, 30)
	mustContain(t, m, "user source", "user      env:LODE_ORDERS_USER")

	m = drive(t, openByFilter(t, m, "orders-src"), keyMsg("u"))
	l := rig.last(t).launch
	if !slices.Contains(l.Cmd.Args, "postgres://ops@localhost:5432/orders?sslmode=disable") {
		t.Fatalf("usql args %q", l.Cmd.Args)
	}
	checkNoSecret(t, l)

	m = openByFilter(t, drive(t, m, keyMsg("h")), "events-src")
	_ = drive(t, m, keyMsg("down"), keyMsg("k"))
	last := rig.last(t)
	if conf := last.files["kcat.conf"]; !strings.Contains(conf, "sasl.username=svc-events\n") {
		t.Fatalf("kcat.conf:\n%s", conf)
	}
	checkNoSecret(t, last.launch)
}
