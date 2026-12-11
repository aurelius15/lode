package cli

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/charmbracelet/bubbles/key"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/tui/keys"
)

// ManPage renders lode(1) with the man(7) macros from lode's own
// definitions: Commands and Flags, the config template, the global key
// bindings and the workspaces' tabs. version and date go into the title
// line ("0.1.0", "2026-12-01"). tools/genman writes it for releases.
func ManPage(version, date string) string {
	if version == "" {
		version = "dev"
	}
	var m man
	m.macro("TH", "LODE", "1", date, "lode "+version, "User Commands")

	m.section("NAME")
	m.raw(`lode \- ` + esc(Title))

	m.section("SYNOPSIS")
	m.raw(".nf")
	for _, c := range Commands {
		m.raw(synopsis(c.Synopsis))
	}
	m.raw(".fi")

	m.section("DESCRIPTION")
	m.para("lode is a single-binary terminal dashboard for day-to-day work with SQL databases, " +
		"Redis and Kafka. Pick a connection first, then get a workspace built for its type; " +
		"each workspace has four tabs (keys 1 to 4):")
	for _, k := range backend.Kinds {
		m.tp(bold(strings.Join(typesOf(k), ", ")))
		m.text(strings.Join(k.Tabs(), ", ") + ".")
	}
	m.para("Every network call runs in the background with a timeout; workspaces opened once " +
		"stay alive, and ctrl+o switches between them.")

	m.section("COMMANDS")
	for _, c := range Commands {
		m.tp(synopsis(c.Synopsis))
		m.text(c.Detail)
	}

	m.section("OPTIONS")
	for _, f := range Flags {
		m.tp(synopsis(f.Synopsis))
		m.text(f.Detail)
	}

	m.section("CONFIGURATION")
	m.para("lode reads one YAML file: the --config flag, else $" + config.EnvVar +
		", else ~/.config/lode/config.yaml. Invalid connections are shown on the home screen " +
		"with their problems; the valid ones still open. lode config edit writes this template:")
	m.example(config.Template)
	m.para("Connection fields:")
	for _, f := range configFields {
		m.tp(bold(f[0]))
		m.text(f[1])
	}
	m.para("Defaults:")
	for _, f := range defaultsFields {
		m.tp(bold(f[0]))
		m.text(f[1])
	}

	m.section("PASSWORD SOURCES")
	m.para("Passwords are resolved when a connection opens, never logged, never shown and " +
		"never passed to other programs in their arguments. User names (username: and " +
		"sasl.username:) take the same sources, or a plain name; they are resolved when a " +
		"connection opens too, but are not secret: the resolved name may appear in server " +
		"errors and in a hand-off tool's arguments.")
	for _, s := range passwordSources {
		m.tp(bold(s[0]))
		m.text(s[1])
	}

	m.section("KEYS")
	m.para("Global keys (each tab shows its own keys in the status bar, and ? lists them all):")
	for _, b := range globalKeys() {
		h := b.Help()
		m.tp(bold(h.Key))
		m.text(h.Desc)
	}

	m.section("SAFETY")
	m.para("Connections with env: prod are read-only unless readonly: false is set; readonly: " +
		"true makes any connection read-only. Read-only connections set the server-side " +
		"session to read-only (PostgreSQL default_transaction_read_only, MySQL " +
		"transaction_read_only, MariaDB tx_read_only), refuse Redis console commands flagged " +
		"write, admin or dangerous before sending them, and hide and refuse every write " +
		"action: cancelling or terminating sessions, killing clients, deleting keys, setting " +
		"TTLs, producing and resetting offsets. On prod the header is red, and destructive " +
		"actions ask to type the target's name.")
	m.para("lode's read-only mode is a guardrail. The real protection is a read-only " +
		"database user, Redis ACL user or Kafka ACL.")

	m.section("HAND-OFF")
	m.para("u hands the terminal to usql(1) on SQL connections and to redis-cli(1) (or " +
		"valkey-cli) on Redis connections; k opens kcat(1) on the Kafka Topics and Messages " +
		"tabs. lode resumes when the tool exits. Passwords reach the tools through a " +
		"temporary file (mode 0600, removed when the tool exits) or one environment variable " +
		"(USQL_DSN, REDISCLI_AUTH), never their arguments; read-only connections stay " +
		"read-only in usql.")

	m.section("AGENTS")
	m.para("lode mcp serves connections to coding agents over the Model Context Protocol, on " +
		"standard input and output. To add it to Claude Code:")
	m.example("claude mcp add --scope user lode -- lode mcp")
	m.para("Only connections with mcp: true in the config are served, env: prod ones included; " +
		"lode mcp name... serves just the named ones, each of which must have it.")
	m.para("Every connection is opened read-only, whatever its readonly: says: SQL statements " +
		"that may write are refused before they are sent and the session is read-only, Redis " +
		"commands flagged write, admin or dangerous are refused, and no tool produces, resets " +
		"offsets, deletes or kills. Results are capped (rows, keys, messages and value sizes) and " +
		"say when they were cut; sql_query and sql_explain stop after 30 seconds. Passwords are " +
		"resolved as for the TUI and never appear in results. The rows, values and messages an " +
		"agent reads are sent to its model provider: serve only connections whose data may go there.")

	m.section("ENVIRONMENT")
	for _, e := range environment {
		m.tp(bold(e[0]))
		m.text(e[1])
	}

	m.section("FILES")
	for _, f := range files {
		m.tp(italic(f[0]))
		m.text(f[1])
	}

	m.section("EXIT STATUS")
	m.tp(bold(fmt.Sprint(ExitOK)))
	m.text("Success.")
	m.tp(bold(fmt.Sprint(ExitFailure)))
	m.text("A check failed, a connection is unknown or invalid, or the config cannot be used.")
	m.tp(bold(fmt.Sprint(ExitUsage)))
	m.text("Invalid arguments.")

	m.section("SEE ALSO")
	m.text("usql(1), redis-cli(1), valkey-cli(1), kcat(1)")
	m.para("https://github.com/aurelius15/lode")
	return m.String()
}

// configFields documents the connection fields (SPEC §4).
var configFields = [][2]string{
	{"name", "Unique name, used by lode name and lode check."},
	{"type", "One of " + joinTypes() + "."},
	{"url", "SQL: postgres://, mysql:// or mariadb:// URL (the form usql accepts). Redis: " +
		"redis:// or rediss:// (TLS); the user is the ACL user, the path the DB number."},
	{"username", "SQL and Redis: the user name instead of the one in the URL (not both); a " +
		"plain name or a source, see PASSWORD SOURCES."},
	{"brokers", "Kafka: list of host:port seed brokers; with tls: true and sasl: (mechanism " +
		"none, plain, scram-sha-256, scram-sha-512 or aws-msk-iam; username (a plain name or " +
		"a source), password, region, profile)."},
	{"password", "A password source, see PASSWORD SOURCES."},
	{"env", "local, dev, stage or prod: colours the header; prod is read-only by default."},
	{"readonly", "true or false; overrides the env default."},
	{"mode", "Redis: standalone (default) or cluster (the URL host is the seed node)."},
	{"mcp", "true lets lode mcp serve the connection to coding agents; default false. See AGENTS."},
}

// defaultsFields documents the defaults keys (SPEC §4), in DefaultsKeys'
// order. The defaults and limits come from the config constants so they
// cannot drift.
var defaultsFields = [][2]string{
	{"query_row_limit", fmt.Sprintf("Rows a Query result keeps; default %s, must be positive.", thousands(config.DefaultQueryRowLimit))},
	{"timeout", fmt.Sprintf("Bounds connecting and every request except Query statements; default %s, must be a positive duration.", config.DefaultTimeout)},
	{"refresh", fmt.Sprintf("Activity / Groups / Brokers auto-refresh; default %s, must be a positive duration.", config.DefaultRefresh)},
	{"kafka_buffer", fmt.Sprintf("Messages kept by the Kafka Messages tab; default %s, 1 to %s.", thousands(config.DefaultKafkaBuffer), thousands(config.MaxKafkaBuffer))},
	{"redis_scan_limit", fmt.Sprintf("Keys one Redis Keys search loads before asking; default %s, 1 to %s.", thousands(config.DefaultRedisScanLimit), thousands(config.MaxRedisScanLimit))},
	{"redis_separator", fmt.Sprintf("Groups Redis keys in the tree view; default %q, 1 to %d characters.", config.DefaultRedisSeparator, config.MaxRedisSeparator)},
}

// thousands groups a decimal number for the man page: 100000 -> 100,000.
func thousands(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// passwordSources documents the password sources (SPEC §4).
var passwordSources = [][2]string{
	{"keychain:service/account", "macOS keychain (security find-generic-password -s service -a account -w)."},
	{"env:VAR", "The environment variable VAR."},
	{"cmd:command", "Standard output of a shell command, trimmed, e.g. cmd:op read op://vault/item/password."},
	{"plain text", "For a user name, the name itself. For a password, allowed, but lode check and " +
		"the home screen warn about it."},
}

var environment = [][2]string{
	{config.EnvVar, "Config file path, unless --config is given."},
	{"VISUAL, EDITOR", "Editor for lode config edit and the home screen's e (default vi)."},
	{"HOME", "Base of the default config, history and log paths."},
}

var files = [][2]string{
	{"~/.config/lode/config.yaml", "The default config file."},
	{"~/.local/state/lode/history/", "Query history per connection: name.sql (SQL) and name.redis " +
		"(Redis console), mode 0600, without statements that carry secrets."},
	{"~/.local/state/lode/debug.log", "Debug log written with --debug."},
}

// globalKeys are the bindings shown in every screen's help (SPEC §6.2).
// u and k depend on the workspace: HAND-OFF describes them.
func globalKeys() []key.Binding {
	return []key.Binding{
		keys.Up, keys.Down, keys.PageUp, keys.PageDown, keys.Top, keys.Bottom,
		keys.Enter, keys.Esc, keys.Filter, keys.Refresh, keys.Copy, keys.Side,
		key.NewBinding(key.WithKeys("1", "2", "3", "4"), key.WithHelp("1-4", "go to tab")),
		keys.NextTab, keys.PrevTab, keys.SortPrev, keys.SortNext, keys.SortDir,
		keys.Switch, keys.Home, keys.Help, keys.Cancel, keys.Quit,
	}
}

func typesOf(k backend.Kind) []string {
	var out []string
	for _, t := range config.Types {
		if backend.KindOf(t) == k {
			out = append(out, string(t))
		}
	}
	return out
}

func joinTypes() string {
	ts := make([]string, len(config.Types))
	for i, t := range config.Types {
		ts[i] = string(t)
	}
	return strings.Join(ts, ", ")
}

// man builds a man(7) page; text is escaped, macros are not.
type man struct {
	b    strings.Builder
	last string // the last line written
}

func (m *man) String() string { return m.b.String() }

func (m *man) raw(line string) {
	m.b.WriteString(line + "\n")
	m.last = line
}

// macro writes a macro with quoted arguments (backslashes and non-ASCII
// escaped; minus signs kept, so .TH's date parses).
func (m *man) macro(name string, args ...string) {
	line := "." + name
	for _, a := range args {
		a = strings.ReplaceAll(esc(a), `\-`, "-")
		line += ` "` + strings.ReplaceAll(a, `"`, `\(dq`) + `"`
	}
	m.raw(line)
}

func (m *man) section(name string) { m.raw(".SH " + name) }

// paragraph starts a paragraph; none is needed right after .SH.
func (m *man) paragraph() {
	if !strings.HasPrefix(m.last, ".SH ") {
		m.raw(".PP")
	}
}

func (m *man) para(s string) {
	m.paragraph()
	m.text(s)
}

// tp starts a tagged paragraph; tag is already formatted.
func (m *man) tp(tag string) {
	m.raw(".TP")
	m.raw(tag)
}

func (m *man) text(s string) { m.raw(textLine(s)) }

func (m *man) example(s string) {
	m.paragraph()
	m.raw(".RS 4")
	m.raw(".nf")
	for _, l := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
		m.raw(textLine(l))
	}
	m.raw(".fi")
	m.raw(".RE")
}

// textLine escapes a line of text, also a leading control character.
func textLine(s string) string {
	if strings.HasPrefix(s, ".") || strings.HasPrefix(s, "'") {
		return `\&` + esc(s)
	}
	return esc(s)
}

// esc escapes text for roff: backslashes, minus signs (so options can be
// copied), and non-ASCII runes as \[uXXXX].
func esc(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\e`)
		case r == '-':
			b.WriteString(`\-`)
		case r > 0x7e:
			fmt.Fprintf(&b, `\[u%04X]`, r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func bold(s string) string   { return `\fB` + esc(s) + `\fR` }
func italic(s string) string { return `\fI` + esc(s) + `\fR` }

var placeholder = regexp.MustCompile(`<[^>]+>|[A-Za-z][-A-Za-z]*|-+[a-z][-a-z]*`)

// synopsis formats a usage form: words bold, <placeholders> italic, the
// rest ([, ], |, ...) plain.
func synopsis(s string) string {
	var b strings.Builder
	last := 0
	for _, loc := range placeholder.FindAllStringIndex(s, -1) {
		b.WriteString(esc(s[last:loc[0]]))
		tok := s[loc[0]:loc[1]]
		if strings.HasPrefix(tok, "<") {
			b.WriteString(italic(strings.Trim(tok, "<>")))
		} else {
			b.WriteString(bold(tok))
		}
		last = loc[1]
	}
	b.WriteString(esc(s[last:]))
	return b.String()
}
