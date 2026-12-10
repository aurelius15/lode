package sqldb

import (
	"strings"
	"testing"
	"time"

	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

func pgConn(url string, env config.Env) *config.Connection {
	return &config.Connection{Name: "pg", Type: config.TypePostgres, URL: url, Env: env, Valid: true}
}

func TestPostgresConfig(t *testing.T) {
	cfg, err := postgresConfig(pgConn("postgres://app@localhost:5433/orders?sslmode=disable", config.EnvDev), secret.New("pw"), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "localhost" || cfg.Port != 5433 || cfg.Database != "orders" || cfg.User != "app" {
		t.Fatalf("cfg = %s:%d/%s user %s", cfg.Host, cfg.Port, cfg.Database, cfg.User)
	}
	if cfg.Password != "pw" || cfg.ConnectTimeout != 3*time.Second {
		t.Fatalf("password/timeout not applied")
	}
	if cfg.RuntimeParams["application_name"] != "lode" {
		t.Errorf("application_name = %q", cfg.RuntimeParams["application_name"])
	}
	if strings.Contains(cfg.RuntimeParams["options"], "read_only") {
		t.Error("dev connection must not be read-only")
	}
}

func TestPostgresReadOnly(t *testing.T) {
	cfg, err := postgresConfig(pgConn("postgresql://app@localhost/orders?options=-c%20statement_timeout%3D5000", config.EnvProd), secret.Value{}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	want := "-c statement_timeout=5000 -c default_transaction_read_only=on"
	if got := cfg.RuntimeParams["options"]; got != want {
		t.Fatalf("options = %q, want %q", got, want)
	}
}

func TestPostgresURLPassword(t *testing.T) {
	cfg, err := postgresConfig(pgConn("pg://app:inurl@localhost/orders", config.EnvLocal), secret.Value{}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Password != "inurl" {
		t.Fatalf("password = %q", cfg.Password)
	}
	cfg, _ = postgresConfig(pgConn("pg://app:inurl@localhost/orders", config.EnvLocal), secret.New("resolved"), time.Second)
	if cfg.Password != "resolved" {
		t.Fatalf("resolved password should win, got %q", cfg.Password)
	}
}

func myConn(typ config.Type, url string, env config.Env) *config.Connection {
	return &config.Connection{Name: "my", Type: typ, URL: url, Env: env, Valid: true}
}

func TestMySQLConfig(t *testing.T) {
	cfg, err := mysqlConfig(myConn(config.TypeMySQL, "mysql://root@127.0.0.1/app?parseTime=true&charset=utf8mb4", config.EnvLocal), MySQL, secret.New("pw"), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.User != "root" || cfg.Passwd != "pw" || cfg.Addr != "127.0.0.1:3306" || cfg.DBName != "app" || cfg.Net != "tcp" {
		t.Fatalf("cfg = %+v", cfg)
	}
	if !cfg.ParseTime || cfg.Timeout != 2*time.Second {
		t.Fatalf("parseTime=%v timeout=%v", cfg.ParseTime, cfg.Timeout)
	}
	if _, ok := cfg.Params[mysqlReadOnlyVar]; ok {
		t.Error("local connection must not be read-only")
	}
}

func TestMySQLReadOnlyVariablePerFlavor(t *testing.T) {
	cfg, err := mysqlConfig(myConn(config.TypeMySQL, "mysql://root@localhost:3307/app", config.EnvProd), MySQL, secret.Value{}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Params[mysqlReadOnlyVar] != "1" || cfg.Addr != "localhost:3307" {
		t.Fatalf("params = %v addr = %s", cfg.Params, cfg.Addr)
	}
	cfg, err = mysqlConfig(myConn(config.TypeMariaDB, "mariadb://root@localhost/app", config.EnvProd), MariaDB, secret.Value{}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Params[mariadbReadOnlyVar] != "1" {
		t.Fatalf("mariadb params = %v", cfg.Params)
	}
	if _, ok := cfg.Params[mysqlReadOnlyVar]; ok {
		t.Fatal("mariadb must use tx_read_only")
	}
}

// Security review: several statements in one Query call would run after
// the read-only setting is applied again, so a read-only connection never
// allows them, whatever the URL says.
func TestMySQLForcesSingleStatements(t *testing.T) {
	yes := true
	explicit := myConn(config.TypeMySQL, "mysql://app@localhost/app?multiStatements=true", config.EnvDev)
	explicit.ReadOnly = &yes
	for _, c := range []struct {
		conn   *config.Connection
		flavor Flavor
	}{
		{myConn(config.TypeMySQL, "mysql://app@localhost/app?multiStatements=true&parseTime=true", config.EnvProd), MySQL},
		{myConn(config.TypeMariaDB, "mariadb://app@localhost/app?multiStatements=true", config.EnvProd), MariaDB},
		{explicit, MySQL},
		{myConn(config.TypeMySQL, "mysql://app@localhost/app?multiStatements=true&parseTime=true", config.EnvDev), MySQL},
	} {
		cfg, err := mysqlConfig(c.conn, c.flavor, secret.Value{}, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		dsn := cfg.FormatDSN()
		if cfg.MultiStatements || strings.Contains(dsn, "multiStatements") {
			t.Errorf("%s: DSN allows several statements: %s", c.conn.URL, dsn)
		}
		if !cfg.ParseTime && strings.Contains(c.conn.URL, "parseTime") {
			t.Errorf("%s: other URL parameters must still apply", c.conn.URL)
		}
	}
}

func TestMySQLURLPassword(t *testing.T) {
	cfg, err := mysqlConfig(myConn(config.TypeMySQL, "mysql://root:inurl@localhost/app", config.EnvLocal), MySQL, secret.Value{}, time.Second)
	if err != nil || cfg.Passwd != "inurl" {
		t.Fatalf("passwd = %q, %v", cfg.Passwd, err)
	}
}

func TestShortVersion(t *testing.T) {
	cases := map[string]string{
		"16.4 (Debian 16.4-1.pgdg120+2)": "16.4",
		"17.2":                           "17.2",
		"11.4.4-MariaDB-ubu2404":         "11.4.4",
		"8.4.3":                          "8.4.3",
	}
	for in, want := range cases {
		if got := shortVersion(in); got != want {
			t.Errorf("shortVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOpenDoesNotConnect(t *testing.T) {
	for _, c := range []*config.Connection{
		pgConn("postgres://app@localhost:1/x", config.EnvDev),
		myConn(config.TypeMySQL, "mysql://root@localhost:1/x", config.EnvDev),
		myConn(config.TypeMariaDB, "mariadb://root@localhost:1/x", config.EnvDev),
	} {
		start := time.Now()
		db, err := Open(c, secret.Value{}, time.Second)
		if err != nil {
			t.Fatalf("%s: %v", c.Type, err)
		}
		_ = db.Close()
		if time.Since(start) > 500*time.Millisecond {
			t.Fatalf("%s: Open blocked", c.Type)
		}
	}
}
