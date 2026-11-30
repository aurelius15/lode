package sqldb

import (
	"database/sql"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

// pgVersionQuery returns the server version. Checked against Postgres 13–17.
const pgVersionQuery = `SHOW server_version`

// pgReadOnlyOption makes every transaction of the session read-only. It is
// sent as a startup parameter through `options`. Checked against 13–17.
const pgReadOnlyOption = "-c default_transaction_read_only=on"

func openPostgres(c *config.Connection, password secret.Value, timeout time.Duration) (*sql.DB, error) {
	cfg, err := postgresConfig(c, password, timeout)
	if err != nil {
		return nil, err
	}
	return stdlib.OpenDB(*cfg), nil
}

func postgresConfig(c *config.Connection, password secret.Value, timeout time.Duration) (*pgx.ConnConfig, error) {
	u, err := url.Parse(c.URL)
	if err != nil {
		return nil, errors.New("postgres: url does not parse")
	}
	urlPassword := c.URLPassword()
	u.Scheme = "postgres"
	if u.User != nil {
		// Keep the password out of the string handed to pgx.
		u.User = url.User(u.User.Username())
	}
	cfg, err := pgx.ParseConfig(u.String())
	if err != nil {
		return nil, err
	}
	switch {
	case !password.IsEmpty():
		cfg.Password = password.Reveal()
	case urlPassword != "":
		cfg.Password = urlPassword
	}
	cfg.ConnectTimeout = timeout
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = map[string]string{}
	}
	if _, ok := cfg.RuntimeParams["application_name"]; !ok {
		cfg.RuntimeParams["application_name"] = "lode"
	}
	if c.IsReadOnly() {
		opts := strings.TrimSpace(cfg.RuntimeParams["options"] + " " + pgReadOnlyOption)
		cfg.RuntimeParams["options"] = opts
	}
	return cfg, nil
}
