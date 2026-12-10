package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func parse(t *testing.T, yml string) *Config {
	t.Helper()
	return Parse("test.yaml", []byte(yml))
}

// problems returns the problems as "severity: conn: msg" strings.
func problems(c *Config) []string {
	out := make([]string, 0, len(c.Problems))
	for _, p := range c.Problems {
		s := p.Severity.String() + ": "
		if p.Conn != "" {
			s += p.Conn + ": "
		}
		out = append(out, s+p.Msg)
	}
	return out
}

func requireProblem(t *testing.T, c *Config, want string) {
	t.Helper()
	for _, p := range problems(c) {
		if strings.Contains(p, want) {
			return
		}
	}
	t.Fatalf("no problem containing %q; got:\n%s", want, strings.Join(problems(c), "\n"))
}

func requireNoProblems(t *testing.T, c *Config) {
	t.Helper()
	if len(c.Problems) > 0 {
		t.Fatalf("unexpected problems:\n%s", strings.Join(problems(c), "\n"))
	}
}

const full = `
defaults:
  query_row_limit: 500
  timeout: 2s
  refresh: 10s

connections:
  - name: orders-prod
    type: postgres
    url: postgres://app@localhost:5432/orders?sslmode=require
    password: env:ORDERS_PW
    env: prod

  - name: billing-dev
    type: mariadb
    url: mariadb://billing@localhost:3306/billing
    password: env:BILLING_PW
    env: dev

  - name: local-mysql
    type: mysql
    url: mysql://root@127.0.0.1:3306/app
    password: cmd:op read op://dev/local-mysql/password
    env: local

  - name: cache-prod
    type: redis
    url: rediss://default@localhost:6379/0
    password: env:CACHE_PW
    mode: cluster
    env: prod

  - name: redis-local
    type: redis
    url: redis://127.0.0.1:6379/2
    env: local

  - name: events-msk
    type: kafka
    brokers: [localhost:9098]
    tls: true
    sasl:
      mechanism: aws-msk-iam
      region: eu-central-1
      profile: prod
    env: prod

  - name: kafka-local
    type: kafka
    brokers: [localhost:9092]
    env: local
    readonly: true
`

func TestParseFull(t *testing.T) {
	c := parse(t, full)
	requireNoProblems(t, c)

	if c.Defaults.QueryRowLimit != 500 || c.Defaults.Timeout != 2*time.Second || c.Defaults.Refresh != 10*time.Second {
		t.Fatalf("defaults = %+v", c.Defaults)
	}
	if len(c.Connections) != 7 {
		t.Fatalf("got %d connections", len(c.Connections))
	}
	for _, conn := range c.Connections {
		if !conn.Valid {
			t.Errorf("%s is not valid", conn.Name)
		}
	}

	orders, _ := c.Lookup("orders-prod")
	if !orders.IsReadOnly() {
		t.Error("prod connection should default to read-only")
	}
	if orders.Host() != "localhost:5432" || orders.Database() != "orders" || orders.UserSource() != "app" {
		t.Errorf("orders host/db/user = %q %q %q", orders.Host(), orders.Database(), orders.UserSource())
	}
	if orders.Line != 8 {
		t.Errorf("orders line = %d, want 8", orders.Line)
	}

	billing, _ := c.Lookup("billing-dev")
	if billing.IsReadOnly() {
		t.Error("dev connection should not be read-only")
	}

	cache, _ := c.Lookup("cache-prod")
	if !cache.IsCluster() || !cache.IsReadOnly() {
		t.Errorf("cache-prod cluster=%v readonly=%v", cache.IsCluster(), cache.IsReadOnly())
	}

	redisLocal, _ := c.Lookup("redis-local")
	if redisLocal.Mode != ModeStandalone || redisLocal.RedisDB() != 2 {
		t.Errorf("redis-local mode=%q db=%d", redisLocal.Mode, redisLocal.RedisDB())
	}

	msk, _ := c.Lookup("events-msk")
	if msk.SASLMechanism() != SASLAWSMSKIAM || msk.SASL.Profile != "prod" || msk.Host() != "localhost:9098" {
		t.Errorf("events-msk = %+v", msk.SASL)
	}

	kafkaLocal, _ := c.Lookup("kafka-local")
	if !kafkaLocal.IsReadOnly() {
		t.Error("explicit readonly: true should win")
	}
}

func TestReadOnlyResolution(t *testing.T) {
	tru, fal := true, false
	cases := []struct {
		env  Env
		ro   *bool
		want bool
	}{
		{EnvProd, nil, true},
		{EnvProd, &fal, false},
		{EnvStage, nil, false},
		{EnvDev, &tru, true},
		{EnvNone, nil, false},
	}
	for _, tc := range cases {
		c := Connection{Env: tc.env, ReadOnly: tc.ro}
		if got := c.IsReadOnly(); got != tc.want {
			t.Errorf("env=%q readonly=%v: got %v, want %v", tc.env, tc.ro, got, tc.want)
		}
	}
}

// TestMCPKey: mcp: is false unless the entry says true, also through a
// merge key and when another key fails to decode; anything but a boolean
// is a warning and serves nothing.
func TestMCPKey(t *testing.T) {
	c := parse(t, `
x-agents: &agents
  mcp: true
connections:
  - name: plain
    type: redis
    url: redis://localhost
  - name: prod-plain
    type: redis
    url: redis://localhost
    env: prod
  - name: on
    type: redis
    url: redis://localhost
    env: prod
    mcp: true
  - name: off
    type: redis
    url: redis://localhost
    mcp: false
  - name: merged
    <<: *agents
    type: redis
    url: redis://localhost
  - name: typo
    type: redis
    url: redis://localhost
    mcp: yes
  - name: empty
    type: redis
    url: redis://localhost
    mcp:
  - name: undecodable
    type: redis
    url: redis://localhost
    readonly: maybe
    mcp: true
`)
	for name, want := range map[string]bool{
		"plain": false, "prod-plain": false, "on": true, "off": false, "merged": true,
		"typo": false, "empty": false, "undecodable": true,
	} {
		conn, ok := c.Lookup(name)
		if !ok {
			t.Fatalf("%s not loaded", name)
		}
		if conn.MCP != want {
			t.Errorf("%s: MCP = %v, want %v", name, conn.MCP, want)
		}
	}
	for _, name := range []string{"plain", "prod-plain", "on", "off", "merged"} {
		if conn, _ := c.Lookup(name); !conn.Valid || len(c.ProblemsFor(name)) > 0 {
			t.Errorf("%s: valid = %v, problems %v", name, conn.Valid, c.ProblemsFor(name))
		}
	}
	// A bad value only keeps the connection from agents: the TUI still
	// opens it.
	for _, name := range []string{"typo", "empty"} {
		requireProblem(t, c, "warning: "+name+": mcp must be true or false; the connection is not served to coding agents")
		if conn, _ := c.Lookup(name); !conn.Valid {
			t.Errorf("%s: a bad mcp value should not make the connection invalid", name)
		}
	}
	if conn, _ := c.Lookup("undecodable"); conn.Valid {
		t.Error("undecodable: readonly: maybe should make the connection invalid")
	}
}

// TestProblemsOfAndServedOverMCP: problems belong to an entry by its
// position, also when entries share a name and every line is 0
// (connections: is an alias); only the entry a name resolves to may be
// served over MCP.
func TestProblemsOfAndServedOverMCP(t *testing.T) {
	c := parse(t, `
x-list: &list
  - name: db
    type: redis
    url: redis://localhost:6379
    mcp: true
  - name: db
    type: redis
    env: production
    mcp: true
  - name: other
    type: redis
    url: redis://localhost:6379
    mcp: true
  - name: other
    type: redis
    url: redis://localhost:6380
    mcp: true
connections: *list
`)
	if len(c.Connections) != 4 {
		t.Fatalf("connections = %d, want 4", len(c.Connections))
	}
	first, invalidDup, other, renamed := &c.Connections[0], &c.Connections[1], &c.Connections[2], &c.Connections[3]
	if invalidDup.Name != "db" || renamed.Name != "other#4" {
		t.Fatalf("names = %q, %q", invalidDup.Name, renamed.Name)
	}
	if p := c.ProblemsOf(first); len(p) != 0 {
		t.Errorf("db: problems %v, want none (the duplicate's are its own)", p)
	}
	if p := c.ProblemsOf(invalidDup); len(p) != 2 {
		t.Errorf("invalid db: problems %v, want env and url", p)
	}
	if p := c.ProblemsOf(renamed); len(p) != 1 || p[0].Msg != "duplicate connection name" {
		t.Errorf("other#4: problems %v, want the duplicate error", p)
	}
	for _, tc := range []struct {
		conn *Connection
		want bool
	}{{first, true}, {invalidDup, false}, {other, true}, {renamed, true}} {
		if got := c.ServedOverMCP(tc.conn); got != tc.want {
			t.Errorf("ServedOverMCP(%s at %d) = %v, want %v", tc.conn.Name, tc.conn.Index, got, tc.want)
		}
	}
	for _, p := range c.FileProblems() {
		if p.Index != -1 {
			t.Errorf("file problem %q has index %d", p.Msg, p.Index)
		}
	}
}

func TestDefaultsApplied(t *testing.T) {
	c := parse(t, "connections:\n  - name: r\n    type: redis\n    url: redis://localhost:6379\n")
	requireNoProblems(t, c)
	if c.Defaults.QueryRowLimit != DefaultQueryRowLimit || c.Defaults.Timeout != DefaultTimeout || c.Defaults.Refresh != DefaultRefresh || c.Defaults.KafkaBuffer != DefaultKafkaBuffer {
		t.Fatalf("defaults = %+v", c.Defaults)
	}
}

func TestRedisDefaults(t *testing.T) {
	c := parse(t, "defaults:\n  redis_scan_limit: 500\n  redis_separator: /\nconnections:\n  - name: r\n    type: redis\n    url: redis://localhost:6379\n")
	if c.Defaults.RedisScanLimit != 500 || c.Defaults.RedisSeparator != "/" {
		t.Fatalf("defaults = %+v", c.Defaults)
	}
	// Review finding: the limit counts characters, not bytes.
	if u := parse(t, "defaults:\n  redis_separator: \"→→→\"\n"); u.Defaults.RedisSeparator != "→→→" {
		t.Fatalf("multi-byte separator: %q", u.Defaults.RedisSeparator)
	}
	d := parse(t, "connections:\n  - name: r\n    type: redis\n    url: redis://localhost:6379\n")
	if d.Defaults.RedisScanLimit != DefaultRedisScanLimit || d.Defaults.RedisSeparator != ":" {
		t.Fatalf("defaults = %+v", d.Defaults)
	}
}

func TestKafkaBuffer(t *testing.T) {
	c := parse(t, "defaults:\n  kafka_buffer: 200\nconnections:\n  - name: k\n    type: kafka\n    brokers: [localhost:9092]\n")
	requireNoProblems(t, c)
	if c.Defaults.KafkaBuffer != 200 {
		t.Fatalf("kafka_buffer = %d", c.Defaults.KafkaBuffer)
	}
}

func TestValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		yml  string
		want string
	}{
		{"missing type", "connections:\n  - name: a\n    url: postgres://localhost/x\n", "error: a: type is required"},
		{"unknown type", "connections:\n  - name: a\n    type: postgress\n    url: postgres://localhost/x\n", `unknown type "postgress"`},
		{"missing name", "connections:\n  - type: redis\n    url: redis://localhost\n", "connections[0]: name is required"},
		{"bad name", "connections:\n  - name: my db\n    type: redis\n    url: redis://localhost\n", "name may only contain"},
		{"missing url", "connections:\n  - name: a\n    type: mysql\n", "url is required"},
		{"scheme mismatch", "connections:\n  - name: a\n    type: postgres\n    url: mysql://localhost/x\n", `url scheme "mysql" does not match type postgres`},
		{"no host", "connections:\n  - name: a\n    type: postgres\n    url: postgres:///x\n", "url has no host"},
		{"bad env", "connections:\n  - name: a\n    type: redis\n    url: redis://localhost\n    env: production\n", `env "production" is not one of`},
		{"bad redis scheme", "connections:\n  - name: a\n    type: redis\n    url: http://localhost\n", "must be redis:// or rediss://"},
		{"bad redis db", "connections:\n  - name: a\n    type: redis\n    url: redis://localhost/x\n", "must be a DB number"},
		{"bad mode", "connections:\n  - name: a\n    type: redis\n    url: redis://localhost\n    mode: sentinel\n", `mode "sentinel"`},
		{"kafka no brokers", "connections:\n  - name: a\n    type: kafka\n", "brokers is required"},
		{"bad kafka_buffer", "defaults:\n  kafka_buffer: 0\n", "kafka_buffer must be between 1 and"},
		{"bad redis_scan_limit", "defaults:\n  redis_scan_limit: 0\n", "redis_scan_limit must be between 1 and"},
		{"bad redis_separator", "defaults:\n  redis_separator: \"\"\n", "redis_separator must be 1 to 8"},
		{"kafka bad broker", "connections:\n  - name: a\n    type: kafka\n    brokers: [localhost]\n", `broker "localhost" must be host:port`},
		{"kafka sasl user", "connections:\n  - name: a\n    type: kafka\n    brokers: [localhost:9092]\n    tls: true\n    sasl:\n      mechanism: scram-sha-256\n      password: env:X\n", "scram-sha-256 needs a username"},
		{"kafka bad mech", "connections:\n  - name: a\n    type: kafka\n    brokers: [localhost:9092]\n    sasl:\n      mechanism: gssapi\n", `mechanism "gssapi"`},
		{"type error", "connections:\n  - name: a\n    type: redis\n    url: redis://localhost\n    readonly: maybe\n", "error: a:"},
		{"bad keychain", "connections:\n  - name: a\n    type: redis\n    url: redis://localhost\n    password: keychain:onlyservice\n", "keychain:<service>/<account>"},
		{"password twice", "connections:\n  - name: a\n    type: redis\n    url: redis://u:p@localhost\n    password: env:X\n", "password is set both"},
		{"user twice", "connections:\n  - name: a\n    type: postgres\n    url: postgres://app@localhost/x\n    username: env:U\n", "error: a: username is set both in the url and in username:"},
		{"bad user source", "connections:\n  - name: a\n    type: mysql\n    url: mysql://localhost/x\n    username: 'cmd: '\n", "error: a: username: cmd: needs a command"},
		{"bad redis user source", "connections:\n  - name: a\n    type: redis\n    url: redis://localhost\n    username: keychain:x\n", "error: a: username: keychain: source must be"},
		{"bad sasl user source", "connections:\n  - name: a\n    type: kafka\n    brokers: [localhost:9092]\n    tls: true\n    sasl:\n      mechanism: plain\n      username: 'env:'\n      password: env:X\n", "error: a: sasl.username: env: needs a variable name"},
		{"duplicate", "connections:\n  - name: a\n    type: redis\n    url: redis://localhost\n  - name: a\n    type: redis\n    url: redis://localhost\n", "duplicate connection name"},
		{"bad defaults", "defaults:\n  timeout: -1s\nconnections: []\n", "timeout must be a positive duration"},
		{"not a list", "connections: foo\n", "connections must be a list"},
		{"bad yaml", "connections:\n  - name: a\n   type: [\n", "invalid YAML"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requireProblem(t, parse(t, tc.yml), tc.want)
		})
	}
}

func TestInvalidConnectionKeptButNotValid(t *testing.T) {
	c := parse(t, `
connections:
  - name: good
    type: redis
    url: redis://localhost
  - name: bad
    type: postgres
`)
	good, _ := c.Lookup("good")
	bad, ok := c.Lookup("bad")
	if !ok || !good.Valid || bad.Valid {
		t.Fatalf("good.Valid=%v bad found=%v bad.Valid=%v", good.Valid, ok, bad != nil && bad.Valid)
	}
	if bad.Line != 6 {
		t.Errorf("bad.Line = %d, want 6", bad.Line)
	}
	if got := c.ProblemsFor("bad"); len(got) != 1 || got[0].Line != 6 {
		t.Errorf("ProblemsFor(bad) = %+v", got)
	}
}

func TestDuplicateNamesStayDistinct(t *testing.T) {
	c := parse(t, "connections:\n  - name: a\n    type: redis\n    url: redis://localhost\n  - name: a\n    type: redis\n    url: redis://localhost\n")
	if len(c.Connections) != 2 || c.Connections[0].Name == c.Connections[1].Name {
		t.Fatalf("names: %q %q", c.Connections[0].Name, c.Connections[1].Name)
	}
	if !c.Connections[0].Valid || c.Connections[1].Valid {
		t.Fatal("first duplicate should stay valid, the second not")
	}
}

func TestWarnings(t *testing.T) {
	c := parse(t, `
colour: red
conections: []
defaults:
  timeot: 3s
connections:
  - name: plain
    type: postgres
    url: postgres://app@localhost/db
    password: hunter2
    pasword: typo
  - name: inurl
    type: redis
    url: redis://user:secret@localhost/0
  - name: clusterdb
    type: redis
    url: redis://localhost/3
    mode: cluster
  - name: msk
    type: kafka
    brokers: [localhost:9098]
    sasl:
      mechanism: aws-msk-iam
  - name: plainsasl
    type: kafka
    brokers: [localhost:9092]
    url: kafka://x
    sasl:
      mechanism: plain
      username: u
      password: env:P
      regoin: eu-west-1
`)
	for _, want := range []string{
		// An unknown key names the closest known one, in each of the four
		// scopes that report unknown keys.
		`warning: unknown key "colour"`,
		`warning: unknown key "conections"; did you mean "connections"?`,
		`warning: defaults: unknown key "timeot"; did you mean "timeout"?`,
		"warning: plain: plain-text password",
		`warning: plain: unknown key "pasword"; did you mean "password"?`,
		"warning: inurl: plain-text password in url",
		"warning: clusterdb: cluster mode always uses DB 0",
		"warning: msk: aws-msk-iam requires tls: true",
		"warning: plainsasl: url is not used by type kafka",
		"warning: plainsasl: sasl plain without tls",
		`warning: plainsasl: sasl: unknown key "regoin"; did you mean "region"?`,
	} {
		requireProblem(t, c, want)
	}
	if n := c.Count(SeverityError); n != 0 {
		t.Fatalf("unexpected errors:\n%s", strings.Join(problems(c), "\n"))
	}
	for _, conn := range c.Connections {
		if !conn.Valid {
			t.Errorf("%s should be valid (warnings only)", conn.Name)
		}
	}
}

func TestProblemsNeverContainSecrets(t *testing.T) {
	c := parse(t, `
connections:
  - name: a
    type: postgres
    url: postgres://app:topsecret@localhost/db
    password: env:X
  - name: b
    type: postgres
    url: "postgres://app:topsecret@local host/db"
`)
	for _, p := range problems(c) {
		if strings.Contains(p, "topsecret") {
			t.Fatalf("problem leaks secret: %s", p)
		}
	}
	a, _ := c.Lookup("a")
	if strings.Contains(a.RedactedURL(), "topsecret") {
		t.Fatalf("RedactedURL leaks secret: %s", a.RedactedURL())
	}
}

func TestLoadMissingFile(t *testing.T) {
	c := Load(filepath.Join(t.TempDir(), "nope.yaml"))
	requireProblem(t, c, "config file not found")
	if len(c.Connections) != 0 {
		t.Fatal("expected no connections")
	}
}

func TestLoadEmptyFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(p, []byte("# nothing\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	requireProblem(t, Load(p), "config file is empty")
}

func TestYAMLAnchors(t *testing.T) {
	c := parse(t, `
x-common: &pg
  type: postgres
  env: dev
connections:
  - <<: *pg
    name: a
    url: postgres://localhost/a
`)
	// x-common is an unknown top-level key: a warning, not an error.
	if c.Count(SeverityError) != 0 {
		t.Fatalf("errors: %v", problems(c))
	}
	a, ok := c.Lookup("a")
	if !ok || a.Type != TypePostgres || a.Env != EnvDev {
		t.Fatalf("anchor merge failed: %+v", a)
	}
}

func TestPath(t *testing.T) {
	t.Setenv(EnvVar, "")
	home := t.TempDir()
	t.Setenv("HOME", home)

	p, err := Path("")
	if err != nil || p != filepath.Join(home, ".config", "lode", "config.yaml") {
		t.Fatalf("default path = %q, %v", p, err)
	}
	t.Setenv(EnvVar, "/env/config.yaml")
	if p, _ := Path(""); p != "/env/config.yaml" {
		t.Fatalf("env path = %q", p)
	}
	if p, _ := Path("/flag/config.yaml"); p != "/flag/config.yaml" {
		t.Fatalf("flag path = %q", p)
	}
}

func TestEnsureFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "config.yaml")
	created, err := EnsureFile(p)
	if err != nil || !created {
		t.Fatalf("created=%v err=%v", created, err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", fi.Mode().Perm())
	}
	// The template must load without errors.
	if c := Load(p); c.Count(SeverityError) != 0 {
		t.Fatalf("template has errors: %v", problems(c))
	}
	created, err = EnsureFile(p)
	if err != nil || created {
		t.Fatalf("second call: created=%v err=%v", created, err)
	}
}

func TestExampleConfigIsValid(t *testing.T) {
	c := Load(filepath.Join("..", "..", "example.config.yaml"))
	requireNoProblems(t, c)
	for _, conn := range c.Connections {
		for _, s := range []string{conn.URL, strings.Join(conn.Brokers, ",")} {
			if s != "" && !strings.Contains(s, "localhost") {
				t.Errorf("%s: example config must use localhost only: %s", conn.Name, s)
			}
		}
		if src := conn.PasswordSource(); src != "" && !strings.HasPrefix(src, "env:") && !strings.HasPrefix(src, "cmd:") {
			t.Errorf("%s: example config must use env: or cmd: passwords", conn.Name)
		}
	}
}

func TestUserSources(t *testing.T) {
	c := parse(t, `
connections:
  - name: pg
    type: postgres
    url: postgres://localhost:5432/orders
    username: env:PGUSER
    password: env:PGPW
  - name: cache
    type: redis
    url: redis://localhost:6379/0
    username: keychain:lode/cache-user
  - name: events
    type: kafka
    brokers: [localhost:9092]
    tls: true
    sasl:
      mechanism: scram-sha-512
      username: cmd:printenv KAFKA_USER
      password: env:KAFKA_PW
  - name: literal
    type: mysql
    url: mysql://localhost:3306/app
    username: root
  - name: url-user
    type: mysql
    url: mysql://root@localhost:3306/app
`)
	requireNoProblems(t, c)
	want := map[string]string{
		"pg":       "env:PGUSER",
		"cache":    "keychain:lode/cache-user",
		"events":   "cmd:printenv KAFKA_USER",
		"literal":  "root",
		"url-user": "root",
	}
	for name, src := range want {
		conn, _ := c.Lookup(name)
		if got := conn.UserSource(); got != src {
			t.Errorf("%s: UserSource = %q, want %q", name, got, src)
		}
	}

	// A user name on a Kafka connection belongs in sasl.
	k := parse(t, "connections:\n  - name: k\n    type: kafka\n    brokers: [localhost:9092]\n    username: env:U\n")
	requireProblem(t, k, "warning: k: username is not used by type kafka")
}

func TestWithUser(t *testing.T) {
	c := parse(t, `
connections:
  - name: pg
    type: postgres
    url: postgres://localhost:5432/orders?sslmode=disable
    username: env:PGUSER
  - name: pw-in-url
    type: redis
    url: redis://:p%40ss@localhost:6379/2
    username: env:RUSER
  - name: events
    type: kafka
    brokers: [localhost:9092]
    tls: true
    sasl:
      mechanism: plain
      username: env:KUSER
      password: env:KPW
`)
	pg, _ := c.Lookup("pg")
	got := pg.WithUser("ops@corp/1")
	if got.URL != "postgres://ops%40corp%2F1@localhost:5432/orders?sslmode=disable" || got.Username != "" {
		t.Errorf("postgres: url %q username %q", got.URL, got.Username)
	}
	if got.UserSource() != "ops@corp/1" || got.Database() != "orders" || got.Host() != "localhost:5432" {
		t.Errorf("postgres copy: user %q db %q host %q", got.UserSource(), got.Database(), got.Host())
	}
	if pg.Username != "env:PGUSER" || pg.URL != "postgres://localhost:5432/orders?sslmode=disable" {
		t.Errorf("original changed: %+v", pg)
	}

	r, _ := c.Lookup("pw-in-url")
	got = r.WithUser("reader")
	if got.URLUser() != "reader" || got.URLPassword() != "p@ss" || got.RedisDB() != 2 {
		t.Errorf("redis: url %q", got.URL)
	}

	k, _ := c.Lookup("events")
	got = k.WithUser("svc-events")
	if got.SASL.Username != "svc-events" || got.SASL.Password != "env:KPW" || k.SASL.Username != "env:KUSER" {
		t.Errorf("kafka: copy %+v original %+v", got.SASL, k.SASL)
	}

	if same := pg.WithUser(""); same.URL != pg.URL || same.Username != pg.Username {
		t.Errorf("empty user changed the connection: %+v", same)
	}
}

func TestSuggestKey(t *testing.T) {
	for _, tc := range []struct {
		name  string
		key   string
		known []string
		want  string
	}{
		{"one edit in a connection key", "pasword", knownConnection, "password"},
		{"transposed letters", "passowrd", knownConnection, "password"},
		{"one edit in a defaults key", "timout", DefaultsKeys, "timeout"},
		{"transposed letters in a defaults key", "timeot", DefaultsKeys, "timeout"},
		{"singular top-level key", "default", knownTopLevel, "defaults"},
		{"singular connections key", "connection", knownTopLevel, "connections"},
		{"a separator too many", "read_only", knownConnection, "readonly"},
		{"capitalised key", "Password", knownConnection, "password"},
		{"exact match is its own suggestion", "password", knownConnection, "password"},
		{"unrelated key suggests nothing", "colour", knownTopLevel, ""},
		{"anchor holder suggests nothing", "x-common", knownTopLevel, ""},
		{"short unrelated key suggests nothing", "host", knownConnection, ""},
		{"too far to be a typo", "brokerz_list_v2", knownConnection, ""},
		{"a short key allows only one edit", "pass", knownConnection, ""},
		{"a transposition is one edit even when short", "sals", knownConnection, "sasl"},
		{"a long key allows two edits", "mechansm", knownSASL, "mechanism"},
		{"empty candidate list", "whatever", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := suggestKey(tc.key, tc.known); got != tc.want {
				t.Errorf("suggestKey(%q) = %q, want %q", tc.key, got, tc.want)
			}
		})
	}
}

func TestUnknownKeyMsg(t *testing.T) {
	got := unknownKeyMsg("pasword", knownConnection)
	if want := `unknown key "pasword"; did you mean "password"?`; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	got = unknownKeyMsg("colour", knownTopLevel)
	if want := `unknown key "colour"`; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestEditDistance(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"", "", 0},
		{"", "abc", 3},
		{"abc", "", 3},
		{"password", "password", 0},
		{"pasword", "password", 1},
		// Two neighbouring letters swapped is one edit, not two.
		{"ab", "ba", 1},
		{"usernmae", "username", 1},
		{"passowrd", "password", 1},
		{"kitten", "sitting", 3},
		{"héllo", "hello", 1},
	} {
		if got := editDistance(tc.a, tc.b); got != tc.want {
			t.Errorf("editDistance(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}
