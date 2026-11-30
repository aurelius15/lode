package sqldb

import (
	"database/sql"
	"errors"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

// mysqlVersionQuery returns the server version. Checked against MySQL 8.0,
// 8.4 and MariaDB 10.6, 11.4.
const mysqlVersionQuery = `SELECT VERSION()`

// Session variables that make every transaction read-only. go-sql-driver
// sends unknown DSN parameters as `SET <name>=<value>` after connecting.
const (
	// mysqlReadOnlyVar is checked against MySQL 8.0 and 8.4.
	mysqlReadOnlyVar = "transaction_read_only"
	// mariadbReadOnlyVar is checked against MariaDB 10.6 and 11.4.
	mariadbReadOnlyVar = "tx_read_only"
)

const mysqlDefaultPort = "3306"

// The driver logs some connection errors to stderr by default, which would
// corrupt the TUI; errors reach the caller anyway.
func init() { _ = mysql.SetLogger(nopLogger{}) }

type nopLogger struct{}

func (nopLogger) Print(...any) {}

func openMySQL(c *config.Connection, flavor Flavor, password secret.Value, timeout time.Duration) (*sql.DB, error) {
	cfg, err := mysqlConfig(c, flavor, password, timeout)
	if err != nil {
		return nil, err
	}
	conn, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(conn), nil
}

func mysqlConfig(c *config.Connection, flavor Flavor, password secret.Value, timeout time.Duration) (*mysql.Config, error) {
	u, err := url.Parse(c.URL)
	if err != nil {
		return nil, errors.New("mysql: url does not parse")
	}
	base := mysql.NewConfig()
	if u.User != nil {
		base.User = u.User.Username()
	}
	port := u.Port()
	if port == "" {
		port = mysqlDefaultPort
	}
	base.Net = "tcp"
	base.Addr = net.JoinHostPort(u.Hostname(), port)
	base.DBName = strings.TrimPrefix(u.Path, "/")

	cfg := base
	if u.RawQuery != "" {
		// Let the driver interpret URL query parameters (tls, charset, …)
		// exactly as it does for DSNs. The DSN never holds the password.
		dsn := base.FormatDSN()
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		cfg, err = mysql.ParseDSN(dsn + sep + u.RawQuery)
		if err != nil {
			return nil, err
		}
	}
	switch {
	case !password.IsEmpty():
		cfg.Passwd = password.Reveal()
	default:
		cfg.Passwd = c.URLPassword()
	}
	cfg.Timeout = timeout
	if cfg.Params == nil {
		cfg.Params = map[string]string{}
	}
	if c.IsReadOnly() {
		name := mysqlReadOnlyVar
		if flavor == MariaDB {
			name = mariadbReadOnlyVar
		}
		cfg.Params[name] = "1"
	}
	return cfg, nil
}
