package handoff

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/aurelius15/lode/internal/backend/kafka"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

// testSecret is a fake password; it must only ever show up where a test
// says it may.
const testSecret = "s3cret-test"

// baseEnv is the user's environment in the tests, with stale copies of
// every variable a launch sets or removes.
var baseEnv = []string{
	"HOME=/home/lode", "PATH=/usr/bin:/bin",
	"PGPASSWORD=stale", "PGPASSFILE=/stale/pgpass", "USQL_DSN=stale",
	"REDISCLI_AUTH=stale", "VALKEYCLI_AUTH=stale",
}

// testEnv installs the given tools (at /opt/bin/<tool>) and uses a fresh
// temporary directory.
func testEnv(t *testing.T, tools ...string) Env {
	t.Helper()
	return Env{
		LookPath: func(file string) (string, error) {
			if slices.Contains(tools, file) {
				return "/opt/bin/" + file, nil
			}
			return "", &exec.Error{Name: file, Err: exec.ErrNotFound}
		},
		TempDir: t.TempDir(),
		Environ: slices.Clone(baseEnv),
	}
}

// conn parses a one-connection config and fails on errors.
func conn(t *testing.T, yaml string) *config.Connection {
	t.Helper()
	cfg := config.Parse("c.yaml", []byte("connections:\n"+yaml))
	for _, p := range cfg.Problems {
		if p.Severity == config.SeverityError {
			t.Fatalf("config: %s", p)
		}
	}
	return &cfg.Connections[0]
}

// envOf returns the values of name in the launch's environment.
func envOf(l *Launch, name string) []string {
	var out []string
	for _, kv := range l.Cmd.Env {
		if k, v, _ := strings.Cut(kv, "="); k == name {
			out = append(out, v)
		}
	}
	return out
}

// noSecret fails when secret is in argv or in any variable but allowed.
func noSecret(t *testing.T, l *Launch, secret string, allowed ...string) {
	t.Helper()
	for _, a := range l.Cmd.Args {
		if strings.Contains(a, secret) {
			t.Fatalf("secret in argv: %q", l.Cmd.Args)
		}
	}
	for _, kv := range l.Cmd.Env {
		k, v, _ := strings.Cut(kv, "=")
		if strings.Contains(v, secret) && !slices.Contains(allowed, k) {
			t.Fatalf("secret in %s", k)
		}
	}
	var log bytes.Buffer
	slog.New(slog.NewTextHandler(&log, nil)).Info("launch", "launch", l)
	if strings.Contains(log.String(), secret) {
		t.Fatalf("secret in the log: %s", log.String())
	}
}

// keepsBase checks that every other variable of the base environment is
// kept and the dropped ones are gone.
func keepsBase(t *testing.T, l *Launch, dropped ...string) {
	t.Helper()
	for _, kv := range baseEnv {
		k, _, _ := strings.Cut(kv, "=")
		has := slices.Contains(l.Cmd.Env, kv)
		if slices.Contains(dropped, k) == has {
			t.Fatalf("%s: kept %v, want %v (env %q)", k, has, !slices.Contains(dropped, k), l.Cmd.Env)
		}
	}
}

// checkTempFile checks a launch's temporary file: in a 0700 directory
// under the Env's TempDir, mode 0600, with content want.
func checkTempFile(t *testing.T, e Env, l *Launch, path, want string) {
	t.Helper()
	dir := l.TempDir()
	if dir == "" || filepath.Dir(path) != dir || filepath.Dir(dir) != e.TempDir {
		t.Fatalf("file %s, dir %s, parent %s", path, dir, e.TempDir)
	}
	if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v %v", st.Mode(), err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v %v", st.Mode(), err)
	}
	b, err := os.ReadFile(path)
	if err != nil || string(b) != want {
		t.Fatalf("file content\n got %q\nwant %q", b, want)
	}
}

// empty fails unless dir has no entries (no temporary files left).
func empty(t *testing.T, dir string) {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil || len(es) != 0 {
		t.Fatalf("%s: %v %v", dir, es, err)
	}
}

// script writes an executable shell script and returns its path.
func script(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "tool.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func pw(s string) secret.Value { return secret.New(s) }

// --- usql ---

func TestUsqlPostgresPassfile(t *testing.T) {
	e := testEnv(t, ToolUsql)
	c := conn(t, `  - name: orders-prod
    type: postgres
    url: postgres://app@localhost:5432/orders?sslmode=disable&options=-c%20statement_timeout%3D5s
    password: env:LODE_TEST_PASSWORD
    env: prod
`)
	l, err := Usql(e, c, pw(testSecret))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"usql", "postgres://app@localhost:5432/orders?options=-c%20statement_timeout%3D5s%20-c%20default_transaction_read_only%3Don&sslmode=disable"}
	if !slices.Equal(l.Cmd.Args, want) || l.Cmd.Path != "/opt/bin/usql" || l.Tool != ToolUsql || l.Warning != "" {
		t.Fatalf("args %q path %s", l.Cmd.Args, l.Cmd.Path)
	}
	noSecret(t, l, testSecret)
	keepsBase(t, l, "PGPASSWORD", "PGPASSFILE")
	files := envOf(l, "PGPASSFILE")
	if len(files) != 1 {
		t.Fatalf("PGPASSFILE %q", files)
	}
	checkTempFile(t, e, l, files[0], "localhost:5432:*:app:"+testSecret+"\n")
	if !slices.Equal(l.Vars(), []string{"PGPASSFILE"}) {
		t.Fatalf("vars %q", l.Vars())
	}

	// The file is gone when the tool exits.
	l.Cmd.Path = script(t, "exit 0")
	if err := l.Run(); err != nil {
		t.Fatal(err)
	}
	empty(t, e.TempDir)
	if err := l.Cleanup(); err != nil {
		t.Fatal("Cleanup after Run:", err)
	}
}

// A password in the config URL (or its query) moves to the passfile; the
// default port and a missing user are written so pgx finds the line.
func TestUsqlPostgresURLPassword(t *testing.T) {
	e := testEnv(t, ToolUsql)
	c := conn(t, `  - name: legacy
    type: postgres
    url: pg://legacy:url%3As3cret%5C@localhost/legacy
    env: dev
`)
	l, err := Usql(e, c, secret.Value{})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"usql", "postgres://legacy@localhost/legacy"}; !slices.Equal(l.Cmd.Args, want) {
		t.Fatalf("args %q", l.Cmd.Args)
	}
	noSecret(t, l, "url:s3cret")
	checkTempFile(t, e, l, envOf(l, "PGPASSFILE")[0], `localhost:5432:*:legacy:url\:s3cret\\`+"\n")
	_ = l.Cleanup()
	empty(t, e.TempDir)

	c = conn(t, `  - name: q
    type: postgres
    url: postgresql://localhost:5433/db?password=q-s3cret&passfile=/home/lode/.pgpass
`)
	l, err = Usql(e, c, secret.Value{})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"usql", "postgres://localhost:5433/db"}; !slices.Equal(l.Cmd.Args, want) {
		t.Fatalf("args %q", l.Cmd.Args)
	}
	checkTempFile(t, e, l, envOf(l, "PGPASSFILE")[0], "localhost:5433:*:*:q-s3cret\n")
	_ = l.Cleanup()
}

// pgx (usql's Postgres driver) reads the URL and the pgpass file back:
// the password, escapes included, and the read-only options.
func TestUsqlPostgresPgxReadsItBack(t *testing.T) {
	e := testEnv(t, ToolUsql)
	c := conn(t, `  - name: orders-prod
    type: postgres
    url: postgres://app@localhost/orders?options=-c%20statement_timeout%3D5s
    env: prod
`)
	const tricky = `a:b\c d#e`
	l, err := Usql(e, c, pw(tricky))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Cleanup() }()
	t.Setenv("PGPASSFILE", envOf(l, "PGPASSFILE")[0])
	t.Setenv("PGPASSWORD", "")
	os.Unsetenv("PGPASSWORD")
	cfg, err := pgconn.ParseConfig(l.Cmd.Args[1])
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Password != tricky || cfg.User != "app" || cfg.Database != "orders" ||
		cfg.RuntimeParams["options"] != "-c statement_timeout=5s -c default_transaction_read_only=on" {
		t.Fatalf("pgx read user %q db %q options %q, password ok %v", cfg.User, cfg.Database, cfg.RuntimeParams["options"], cfg.Password == tricky)
	}
}

// A password a pgpass line cannot hold goes into USQL_DSN instead.
func TestUsqlPostgresUnsafePassword(t *testing.T) {
	e := testEnv(t, ToolUsql)
	c := conn(t, `  - name: orders
    type: postgres
    url: postgres://app@localhost:5432/orders
`)
	l, err := Usql(e, c, pw(testSecret+" "))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(l.Cmd.Args, []string{"usql"}) || l.TempDir() != "" {
		t.Fatalf("args %q dir %q", l.Cmd.Args, l.TempDir())
	}
	noSecret(t, l, testSecret, "USQL_DSN")
	keepsBase(t, l, "USQL_DSN")
	if got := envOf(l, "USQL_DSN"); !slices.Equal(got, []string{"postgres://app:s3cret-test%20@localhost:5432/orders"}) {
		t.Fatalf("USQL_DSN %q", got)
	}
	empty(t, e.TempDir)
}

func TestUsqlMySQLAndMariaDB(t *testing.T) {
	for _, tc := range []struct {
		yaml, dsn string
	}{
		{`  - name: shop
    type: mysql
    url: mysql://root@localhost:3306/app?charset=utf8mb4
    readonly: true
`, "mysql://root:" + testSecret + "@localhost:3306/app?charset=utf8mb4&transaction_read_only=1"},
		{`  - name: billing
    type: mariadb
    url: maria://billing@localhost:3307/billing
    env: prod
`, "mariadb://billing:" + testSecret + "@localhost:3307/billing?tx_read_only=1"},
		{`  - name: rw
    type: mariadb
    url: mysql://billing@localhost:3307/billing
    env: dev
`, "mariadb://billing:" + testSecret + "@localhost:3307/billing"},
	} {
		e := testEnv(t, ToolUsql)
		l, err := Usql(e, conn(t, tc.yaml), pw(testSecret))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(l.Cmd.Args, []string{"usql"}) || l.TempDir() != "" {
			t.Fatalf("args %q dir %q", l.Cmd.Args, l.TempDir())
		}
		if got := envOf(l, "USQL_DSN"); !slices.Equal(got, []string{tc.dsn}) {
			t.Fatalf("USQL_DSN\n got %q\nwant %q", got, tc.dsn)
		}
		noSecret(t, l, testSecret, "USQL_DSN")
		keepsBase(t, l, "USQL_DSN")
		empty(t, e.TempDir)
	}
}

// Without a password the URL is the argument and the environment is the
// user's (their own ~/.pgpass or PGPASSWORD still apply).
func TestUsqlWithoutPassword(t *testing.T) {
	e := testEnv(t, ToolUsql)
	l, err := Usql(e, conn(t, `  - name: local
    type: mysql
    url: mysql://root@localhost:3306/app
`), secret.Value{})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"usql", "mysql://root@localhost:3306/app"}; !slices.Equal(l.Cmd.Args, want) || l.TempDir() != "" {
		t.Fatalf("args %q", l.Cmd.Args)
	}
	if !slices.Equal(l.Cmd.Env, baseEnv) || len(l.Vars()) != 0 {
		t.Fatalf("env %q", l.Cmd.Env)
	}
}

func TestUsqlErrors(t *testing.T) {
	e := testEnv(t)
	c := conn(t, `  - name: orders
    type: postgres
    url: postgres://app@localhost:5432/orders
`)
	_, err := Usql(e, c, pw(testSecret))
	var ni *NotInstalledError
	if !errors.As(err, &ni) || err.Error() != "usql is not installed — install with: brew install xo/xo/usql" {
		t.Fatalf("err %v", err)
	}
	if _, err := Usql(testEnv(t, ToolUsql), conn(t, "  - name: r\n    type: redis\n    url: redis://localhost:6379/0\n"), pw(testSecret)); err == nil {
		t.Fatal("usql on Redis")
	}
	// A failing write leaves no temporary files.
	e = testEnv(t, ToolUsql)
	failWrites(t)
	if _, err := Usql(e, c, pw(testSecret)); err == nil || strings.Contains(err.Error(), testSecret) {
		t.Fatalf("err %v", err)
	}
	empty(t, e.TempDir)
}

// failWrites makes temporary file writes fail for the rest of the test.
func failWrites(t *testing.T) {
	t.Helper()
	orig := writeFile
	writeFile = func(path string, data []byte) error {
		// Create the file so a leftover would show.
		_ = os.WriteFile(path, data, 0o600)
		return errors.New("disk full")
	}
	t.Cleanup(func() { writeFile = orig })
}

// --- redis-cli ---

func TestRedisCLIStandalone(t *testing.T) {
	e := testEnv(t, ToolRedisCLI, ToolValkeyCLI)
	l, err := RedisCLI(e, conn(t, `  - name: redis-local
    type: redis
    url: redis://localhost:6379/0
    password: env:LODE_TEST_PASSWORD
    env: local
`), pw(testSecret), 3)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"redis-cli", "-h", "localhost", "-p", "6379", "-n", "3"}; !slices.Equal(l.Cmd.Args, want) ||
		l.Cmd.Path != "/opt/bin/redis-cli" || l.Tool != ToolRedisCLI || l.Warning != "" || l.TempDir() != "" {
		t.Fatalf("args %q path %s warning %q", l.Cmd.Args, l.Cmd.Path, l.Warning)
	}
	if got := envOf(l, "REDISCLI_AUTH"); !slices.Equal(got, []string{testSecret}) {
		t.Fatalf("REDISCLI_AUTH %q", got)
	}
	noSecret(t, l, testSecret, "REDISCLI_AUTH")
	// redis-cli does not read VALKEYCLI_AUTH: a stale copy is removed.
	keepsBase(t, l, "REDISCLI_AUTH", "VALKEYCLI_AUTH")
	empty(t, e.TempDir)
}

// Cluster mode, TLS and an ACL user with valkey-cli; read-only connections
// warn before the tool starts.
func TestRedisCLIClusterTLSValkey(t *testing.T) {
	e := testEnv(t, ToolValkeyCLI)
	l, err := RedisCLI(e, conn(t, `  - name: cache-prod
    type: redis
    url: rediss://reader@localhost:6380/0
    password: env:LODE_TEST_PASSWORD
    mode: cluster
    env: prod
`), pw(testSecret), 5)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"valkey-cli", "-h", "localhost", "-p", "6380", "--user", "reader", "--tls", "--sni", "localhost", "-c"}
	if !slices.Equal(l.Cmd.Args, want) || l.Tool != ToolValkeyCLI {
		t.Fatalf("args %q", l.Cmd.Args)
	}
	for _, v := range []string{"REDISCLI_AUTH", "VALKEYCLI_AUTH"} {
		if got := envOf(l, v); !slices.Equal(got, []string{testSecret}) {
			t.Fatalf("%s %q", v, got)
		}
	}
	noSecret(t, l, testSecret, "REDISCLI_AUTH", "VALKEYCLI_AUTH")
	if l.Warning != "valkey-cli is not read-only — use a read-only ACL user" {
		t.Fatalf("warning %q", l.Warning)
	}
	// The warning reaches the terminal before the tool runs.
	var out bytes.Buffer
	l.Cmd.Path = script(t, `echo "tool ran"`)
	l.SetStdin(strings.NewReader(""))
	l.SetStdout(&out)
	l.SetStderr(&out)
	if err := l.Run(); err != nil {
		t.Fatal(err)
	}
	if out.String() != "valkey-cli is not read-only — use a read-only ACL user\ntool ran\n" {
		t.Fatalf("output %q", out.String())
	}
}

// An IP address gets no SNI; skip_verify maps to --insecure; a URL
// password goes to REDISCLI_AUTH only; without a password stale
// variables are removed.
func TestRedisCLIURLs(t *testing.T) {
	e := testEnv(t, ToolRedisCLI)
	l, err := RedisCLI(e, conn(t, `  - name: tls-ip
    type: redis
    url: rediss://:url-s3cret@127.0.0.1/2?skip_verify=true
`), secret.Value{}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"redis-cli", "-h", "127.0.0.1", "-p", "6379", "--tls", "--insecure", "-n", "2"}; !slices.Equal(l.Cmd.Args, want) {
		t.Fatalf("args %q", l.Cmd.Args)
	}
	if got := envOf(l, "REDISCLI_AUTH"); !slices.Equal(got, []string{"url-s3cret"}) {
		t.Fatalf("REDISCLI_AUTH %q", got)
	}
	noSecret(t, l, "url-s3cret", "REDISCLI_AUTH")

	l, err = RedisCLI(e, conn(t, `  - name: open
    type: redis
    url: redis://default@localhost:6379/0
`), secret.Value{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"redis-cli", "-h", "localhost", "-p", "6379", "--user", "default", "-n", "0"}; !slices.Equal(l.Cmd.Args, want) {
		t.Fatalf("args %q", l.Cmd.Args)
	}
	keepsBase(t, l, "REDISCLI_AUTH", "VALKEYCLI_AUTH")
	if len(l.Vars()) != 0 {
		t.Fatalf("vars %q", l.Vars())
	}
}

func TestRedisCLIErrors(t *testing.T) {
	c := conn(t, "  - name: r\n    type: redis\n    url: redis://localhost:6379/0\n")
	_, err := RedisCLI(testEnv(t), c, pw(testSecret), 0)
	var ni *NotInstalledError
	if !errors.As(err, &ni) || err.Error() != "redis-cli is not installed — install with: brew install redis" {
		t.Fatalf("err %v", err)
	}
	if _, err := RedisCLI(testEnv(t, ToolRedisCLI), c, pw(testSecret), -1); err == nil {
		t.Fatal("negative db")
	}
	kc := conn(t, "  - name: k\n    type: kafka\n    brokers: [localhost:9092]\n")
	if _, err := RedisCLI(testEnv(t, ToolRedisCLI), kc, pw(testSecret), 0); err == nil {
		t.Fatal("redis-cli on Kafka")
	}
}

// --- kcat ---

const kafkaPlain = `  - name: kafka-local
    type: kafka
    brokers: [localhost:9092, localhost:9093]
    env: local
`

func TestKcatPlaintext(t *testing.T) {
	e := testEnv(t, ToolKcat)
	l, err := Kcat(e, conn(t, kafkaPlain), secret.Value{}, KcatSpec{Topic: "orders.events", Partition: kafka.AllPartitions, Start: kafka.Newest})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(l.TempDir(), "kcat.conf")
	if want := []string{"kcat", "-F", file, "-C", "-t", "orders.events", "-o", "end"}; !slices.Equal(l.Cmd.Args, want) ||
		l.Cmd.Path != "/opt/bin/kcat" || l.Tool != ToolKcat || l.Warning != "" {
		t.Fatalf("args %q", l.Cmd.Args)
	}
	checkTempFile(t, e, l, file, "bootstrap.servers=localhost:9092,localhost:9093\nclient.id=lode-kcat\nsecurity.protocol=PLAINTEXT\n")
	if !slices.Equal(l.Cmd.Env, baseEnv) {
		t.Fatalf("env %q", l.Cmd.Env)
	}
	for _, a := range l.Cmd.Args {
		if a == "-b" || a == "-X" {
			t.Fatalf("args %q", l.Cmd.Args)
		}
	}
	// A tool that fails still leaves no files behind.
	l.Cmd.Path = script(t, "exit 3")
	var ee *exec.ExitError
	if err := l.Run(); !errors.As(err, &ee) || ee.ExitCode() != 3 {
		t.Fatalf("err %v", err)
	}
	empty(t, e.TempDir)
}

func TestKcatStartPositions(t *testing.T) {
	at := time.Date(2026, 11, 30, 18, 24, 51, 0, time.UTC)
	for _, tc := range []struct {
		part  int32
		start kafka.Start
		want  []string
	}{
		{kafka.AllPartitions, kafka.Start{Kind: kafka.StartNewest}, []string{"-o", "end"}},
		{kafka.AllPartitions, kafka.Start{Kind: kafka.StartNewestMinus, N: 100}, []string{"-o", "-100"}},
		{2, kafka.Start{Kind: kafka.StartOldest}, []string{"-p", "2", "-o", "beginning"}},
		{3, kafka.Start{Kind: kafka.StartOffset, N: 4123987}, []string{"-p", "3", "-o", "4123987"}},
		{0, kafka.Start{Kind: kafka.StartOffset, N: 0}, []string{"-p", "0", "-o", "0"}},
		{kafka.AllPartitions, kafka.Start{Kind: kafka.StartTimestamp, Time: at, Label: "-15m"}, []string{"-o", fmt.Sprintf("s@%d", at.UnixMilli())}},
	} {
		e := testEnv(t, ToolKcat)
		l, err := Kcat(e, conn(t, kafkaPlain), secret.Value{}, KcatSpec{Topic: "t", Partition: tc.part, Start: tc.start})
		if err != nil {
			t.Fatal(tc.start, err)
		}
		if got := l.Cmd.Args[6:]; !slices.Equal(got, tc.want) {
			t.Fatalf("%v p%d: %q, want %q", tc.start, tc.part, got, tc.want)
		}
		_ = l.Cleanup()
		empty(t, e.TempDir)
	}
}

func TestKcatSecurity(t *testing.T) {
	for _, tc := range []struct {
		yaml, want string
	}{
		{`  - name: tls
    type: kafka
    brokers: [localhost:9093]
    tls: true
`, "bootstrap.servers=localhost:9093\nclient.id=lode-kcat\nsecurity.protocol=SSL\n"},
		{`  - name: plain
    type: kafka
    brokers: [localhost:9093]
    sasl: {mechanism: plain, username: lode, password: "env:LODE_TEST_PASSWORD"}
`, "bootstrap.servers=localhost:9093\nclient.id=lode-kcat\nsecurity.protocol=SASL_PLAINTEXT\nsasl.mechanisms=PLAIN\nsasl.username=lode\nsasl.password=" + testSecret + "\n"},
		{`  - name: scram256
    type: kafka
    brokers: [localhost:9093]
    tls: true
    sasl: {mechanism: scram-sha-256, username: lode, password: "env:LODE_TEST_PASSWORD"}
`, "bootstrap.servers=localhost:9093\nclient.id=lode-kcat\nsecurity.protocol=SASL_SSL\nsasl.mechanisms=SCRAM-SHA-256\nsasl.username=lode\nsasl.password=" + testSecret + "\n"},
		{`  - name: events-stage
    type: kafka
    brokers: [localhost:9093]
    tls: true
    sasl: {mechanism: scram-sha-512, username: lode, password: "env:LODE_TEST_PASSWORD"}
    env: stage
`, "bootstrap.servers=localhost:9093\nclient.id=lode-kcat\nsecurity.protocol=SASL_SSL\nsasl.mechanisms=SCRAM-SHA-512\nsasl.username=lode\nsasl.password=" + testSecret + "\n"},
	} {
		e := testEnv(t, ToolKcat)
		l, err := Kcat(e, conn(t, tc.yaml), pw(testSecret), KcatSpec{Topic: "t", Partition: kafka.AllPartitions})
		if err != nil {
			t.Fatal(err)
		}
		checkTempFile(t, e, l, filepath.Join(l.TempDir(), "kcat.conf"), tc.want)
		noSecret(t, l, testSecret)
		if !slices.Equal(l.Cmd.Env, baseEnv) {
			t.Fatalf("env %q", l.Cmd.Env)
		}
		// Cleanup removes the files and may run again.
		if err := l.Cleanup(); err != nil {
			t.Fatal(err)
		}
		if err := l.Cleanup(); err != nil {
			t.Fatal(err)
		}
		empty(t, e.TempDir)
	}
}

// Many brokers: only as many as fit one kcat config line.
func TestKcatBootstrapFitsALine(t *testing.T) {
	var brokers []string
	for i := range 40 {
		brokers = append(brokers, fmt.Sprintf("b-%d.events.example.internal:9092", i))
	}
	got := bootstrap(brokers)
	if !strings.HasPrefix(got, brokers[0]+","+brokers[1]) || len("bootstrap.servers=")+len(got) > kcatLineMax || strings.HasSuffix(got, ",") {
		t.Fatalf("bootstrap %d bytes: %s", len(got), got)
	}
}

func TestKcatErrors(t *testing.T) {
	spec := KcatSpec{Topic: "t", Partition: kafka.AllPartitions}
	e := testEnv(t)
	_, err := Kcat(e, conn(t, kafkaPlain), secret.Value{}, spec)
	var ni *NotInstalledError
	if !errors.As(err, &ni) || err.Error() != "kcat is not installed — install with: brew install kcat" {
		t.Fatalf("err %v", err)
	}
	msk := conn(t, `  - name: events-msk
    type: kafka
    brokers: [localhost:9098]
    tls: true
    sasl: {mechanism: aws-msk-iam, region: eu-central-1}
`)
	scram := conn(t, `  - name: scram
    type: kafka
    brokers: [localhost:9093]
    sasl: {mechanism: scram-sha-512, username: lode, password: "env:LODE_TEST_PASSWORD"}
`)
	for name, call := range map[string]func(Env) (*Launch, error){
		"aws-msk-iam": func(e Env) (*Launch, error) { return Kcat(e, msk, secret.Value{}, spec) },
		"offset without partition": func(e Env) (*Launch, error) {
			return Kcat(e, conn(t, kafkaPlain), secret.Value{}, KcatSpec{Topic: "t", Partition: kafka.AllPartitions, Start: kafka.Start{Kind: kafka.StartOffset, N: 5}})
		},
		"newest-0": func(e Env) (*Launch, error) {
			return Kcat(e, conn(t, kafkaPlain), secret.Value{}, KcatSpec{Topic: "t", Partition: kafka.AllPartitions, Start: kafka.Start{Kind: kafka.StartNewestMinus}})
		},
		"no timestamp": func(e Env) (*Launch, error) {
			return Kcat(e, conn(t, kafkaPlain), secret.Value{}, KcatSpec{Topic: "t", Partition: kafka.AllPartitions, Start: kafka.Start{Kind: kafka.StartTimestamp}})
		},
		"bad partition": func(e Env) (*Launch, error) {
			return Kcat(e, conn(t, kafkaPlain), secret.Value{}, KcatSpec{Topic: "t", Partition: -2})
		},
		"no topic":            func(e Env) (*Launch, error) { return Kcat(e, conn(t, kafkaPlain), secret.Value{}, KcatSpec{}) },
		"password line break": func(e Env) (*Launch, error) { return Kcat(e, scram, pw(testSecret+"\nx"), spec) },
		"password \\:":        func(e Env) (*Launch, error) { return Kcat(e, scram, pw(`s3cret\:test`), spec) },
		"password too long":   func(e Env) (*Launch, error) { return Kcat(e, scram, pw(strings.Repeat("s", 500)), spec) },
		"not kafka": func(e Env) (*Launch, error) {
			return Kcat(e, conn(t, "  - name: r\n    type: redis\n    url: redis://localhost:6379/0\n"), secret.Value{}, spec)
		},
	} {
		e := testEnv(t, ToolKcat)
		l, err := call(e)
		if err == nil || l != nil {
			t.Fatalf("%s: no error", name)
		}
		if strings.Contains(err.Error(), "s3cret") {
			t.Fatalf("%s: secret in the error: %v", name, err)
		}
		if name == "aws-msk-iam" && !strings.Contains(err.Error(), "aws-msk-iam") {
			t.Fatalf("aws-msk-iam: %v", err)
		}
		empty(t, e.TempDir)
	}
	// A failing write removes the directory it was written to.
	e = testEnv(t, ToolKcat)
	failWrites(t)
	if _, err := Kcat(e, scram, pw(testSecret), spec); err == nil || strings.Contains(err.Error(), testSecret) {
		t.Fatalf("err %v", err)
	}
	empty(t, e.TempDir)
}

// Run removes the files also when the tool cannot start.
func TestRunToolMissing(t *testing.T) {
	e := testEnv(t, ToolKcat)
	l, err := Kcat(e, conn(t, kafkaPlain), secret.Value{}, KcatSpec{Topic: "t", Partition: kafka.AllPartitions})
	if err != nil {
		t.Fatal(err)
	}
	l.Cmd.Path = filepath.Join(t.TempDir(), "gone")
	if err := l.Run(); err == nil {
		t.Fatal("ran a missing tool")
	}
	empty(t, e.TempDir)
}

// Installed reports a missing tool before any password is resolved, with
// valkey-cli standing in for redis-cli.
func TestInstalled(t *testing.T) {
	cases := []struct {
		typ   config.Type
		tools []string
		tool  string // the tool that starts
		want  string // "" = installed
	}{
		{config.TypePostgres, []string{ToolUsql}, ToolUsql, ""},
		{config.TypeMariaDB, nil, ToolUsql, "usql is not installed — install with: brew install " + UsqlFormula},
		{config.TypeRedis, []string{ToolValkeyCLI}, ToolValkeyCLI, ""},
		{config.TypeRedis, []string{ToolValkeyCLI, ToolRedisCLI}, ToolRedisCLI, ""},
		{config.TypeRedis, nil, ToolRedisCLI, "redis-cli is not installed — install with: brew install " + RedisFormula},
		{config.TypeKafka, []string{ToolKcat}, ToolKcat, ""},
		{config.TypeKafka, []string{ToolUsql}, ToolKcat, "kcat is not installed — install with: brew install " + KcatFormula},
	}
	for _, tc := range cases {
		tool, err := Installed(testEnv(t, tc.tools...), tc.typ)
		switch {
		case tool != tc.tool:
			t.Errorf("%s with %v: tool %s, want %s", tc.typ, tc.tools, tool, tc.tool)
		case tc.want == "" && err != nil:
			t.Errorf("%s with %v: %v", tc.typ, tc.tools, err)
		case tc.want != "" && (err == nil || err.Error() != tc.want):
			t.Errorf("%s with %v: got %v, want %s", tc.typ, tc.tools, err, tc.want)
		}
	}
}

func TestNotInstalledMessages(t *testing.T) {
	for _, tc := range []struct{ tool, formula string }{
		{ToolUsql, UsqlFormula}, {ToolRedisCLI, RedisFormula}, {ToolValkeyCLI, ValkeyFormula}, {ToolKcat, KcatFormula},
	} {
		_, err := (Env{LookPath: func(string) (string, error) { return "", exec.ErrNotFound }}).find(tc.tool, tc.formula)
		want := tc.tool + " is not installed — install with: brew install " + tc.formula
		if err == nil || err.Error() != want {
			t.Fatalf("got %v, want %s", err, want)
		}
	}
}
