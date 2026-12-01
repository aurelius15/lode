package handoff

import (
	"errors"
	"net/url"
	"strings"
	"unicode"

	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

// UsqlFormula installs usql: it is not in homebrew-core, the xo tap has it.
const UsqlFormula = "xo/xo/usql"

// Read-only session parameters (SPEC §7.1), the same ones lode's own
// connections use (package sqldb).
const (
	pgReadOnlyOption = "-c default_transaction_read_only=on"
	mysqlReadOnlyVar = "transaction_read_only"
	mariaReadOnlyVar = "tx_read_only"
)

// Environment variables of the usql launch.
const (
	// envUsqlDSN is the DSN usql opens when the command line names none;
	// usql removes it from its own environment after reading it, so its
	// shell, pager and editor do not get the password.
	envUsqlDSN = "USQL_DSN"
	// envPGPassFile names the pgpass file pgx reads when the DSN has no
	// password; envPGPassword would win over it.
	envPGPassFile = "PGPASSFILE"
	envPGPassword = "PGPASSWORD"
)

// pgDefaultPort is used in the pgpass line when the URL has no port, as
// pgx matches it against the port it connects to.
const pgDefaultPort = "5432"

// Usql prepares usql on a SQL connection (SPEC §6.7). The URL is the
// connection's without its password, with the read-only session
// parameters of SPEC §7.1 on read-only connections. The password (the
// resolved one, or the one in the config URL) never reaches argv:
//
//   - Postgres: a temporary pgpass file named by PGPASSFILE (pgx, usql's
//     Postgres driver, reads it when the DSN has no password; PGPASSWORD
//     is removed since it would win);
//   - MySQL and MariaDB, and Postgres passwords a pgpass line cannot hold
//     (trailing white space, line breaks): the whole URL in USQL_DSN, the
//     variable usql documents for keeping passwords out of argv. usql has
//     no passfile any more, and go-sql-driver reads neither MYSQL_PWD nor
//     option files.
//
// Without a password, the URL is the only argument and the environment is
// left as it is (so the user's own ~/.pgpass or PGPASSWORD still apply).
func Usql(e Env, c *config.Connection, password secret.Value) (*Launch, error) {
	if c == nil || !c.Type.IsSQL() {
		return nil, errors.New("usql: not a SQL connection")
	}
	u, err := url.Parse(c.URL)
	if err != nil {
		return nil, errors.New("usql: the connection url does not parse")
	}
	pw := password.Reveal()
	if pw == "" {
		pw = c.URLPassword()
	}
	user := ""
	if u.User != nil {
		user = u.User.Username()
	}
	u.User = nil
	if user != "" {
		u.User = url.User(user)
	}

	q, changed := u.Query(), false
	set := func(k, v string) { q.Set(k, v); changed = true }
	del := func(k string) {
		if q.Has(k) {
			q.Del(k)
			changed = true
		}
	}
	switch c.Type {
	case config.TypePostgres:
		u.Scheme = "postgres"
		// A password in the query is a password in argv: move it.
		if p := q.Get("password"); p != "" && pw == "" {
			pw = p
		}
		del("password")
		if pw != "" {
			del("passfile") // it would win over PGPASSFILE
		}
		if c.IsReadOnly() {
			set("options", strings.TrimSpace(q.Get("options")+" "+pgReadOnlyOption))
		}
	case config.TypeMySQL:
		u.Scheme = "mysql"
		if c.IsReadOnly() {
			set(mysqlReadOnlyVar, "1")
		}
	case config.TypeMariaDB:
		u.Scheme = "mariadb"
		if c.IsReadOnly() {
			set(mariaReadOnlyVar, "1")
		}
	}
	if changed {
		// Spaces as %20, not +: pgx reads a + in a DSN value as itself.
		u.RawQuery = strings.ReplaceAll(q.Encode(), "+", "%20")
	}

	path, err := e.find(ToolUsql, UsqlFormula)
	if err != nil {
		return nil, err
	}
	switch {
	case pw == "":
		return newLaunch(e, ToolUsql, path, []string{u.String()}), nil
	case c.Type == config.TypePostgres && pgpassSafe(pw):
		l := newLaunch(e, ToolUsql, path, []string{u.String()}, envPGPassword)
		if err := l.mkdir(e); err != nil {
			return nil, err
		}
		port := u.Port()
		if port == "" {
			port = pgDefaultPort
		}
		line := strings.Join([]string{pgpassField(u.Hostname()), pgpassField(port), "*", pgpassField(user), pgpassEscape(pw)}, ":")
		file, err := l.file("pgpass", []byte(line+"\n"))
		if err != nil {
			_ = l.Cleanup()
			return nil, err
		}
		l.setVar(envPGPassFile, file)
		return l, nil
	default:
		u.User = url.UserPassword(user, pw)
		l := newLaunch(e, ToolUsql, path, nil)
		l.setVar(envUsqlDSN, u.String())
		return l, nil
	}
}

// pgpassSafe reports whether a password survives a pgpass line: pgx trims
// the line and splits the file at line breaks.
func pgpassSafe(pw string) bool {
	return !strings.ContainsAny(pw, "\r\n") && strings.TrimRightFunc(pw, unicode.IsSpace) == pw
}

// pgpassEscape escapes \ and : for a pgpass field.
func pgpassEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `:`, `\:`).Replace(s)
}

// pgpassField is an escaped pgpass field; "" matches anything (*).
func pgpassField(s string) string {
	if s == "" {
		return "*"
	}
	return pgpassEscape(s)
}
