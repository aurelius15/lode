package backend

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/twmb/franz-go/pkg/kfake"

	"github.com/aurelius15/lode/internal/backend/kafka"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

func resolver(env map[string]string) *secret.Resolver {
	r := secret.NewResolver(false)
	r.LookupEnv = func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}
	return r
}

func conn(t *testing.T, yml string) *config.Connection {
	t.Helper()
	cfg := config.Parse("test.yaml", []byte("connections:\n"+yml))
	if len(cfg.Connections) != 1 {
		t.Fatalf("want one connection, got %d (%v)", len(cfg.Connections), cfg.Problems)
	}
	return &cfg.Connections[0]
}

func check(t *testing.T, c *config.Connection, env map[string]string) Result {
	t.Helper()
	ch := NewChecker(resolver(env), 2*time.Second)
	return ch.Check(context.Background(), c)
}

func requireOK(t *testing.T, r Result) {
	t.Helper()
	if !r.OK {
		t.Fatalf("check failed: %v", r.Err)
	}
	if r.Elapsed <= 0 || r.At.IsZero() {
		t.Fatalf("elapsed/at not set: %+v", r)
	}
}

func TestKindOfAndTabs(t *testing.T) {
	cases := map[config.Type]string{
		config.TypePostgres: "Tables Query Activity Info",
		config.TypeMySQL:    "Tables Query Activity Info",
		config.TypeMariaDB:  "Tables Query Activity Info",
		config.TypeRedis:    "Keys Console Activity Info",
		config.TypeKafka:    "Topics Messages Groups Brokers",
	}
	for typ, want := range cases {
		if got := strings.Join(KindOf(typ).Tabs(), " "); got != want {
			t.Errorf("%s tabs = %q, want %q", typ, got, want)
		}
	}
}

func TestCheckRedisStandalone(t *testing.T) {
	s := miniredis.RunT(t)
	r := check(t, conn(t, "  - {name: r, type: redis, url: 'redis://"+s.Addr()+"/0'}\n"), nil)
	requireOK(t, r)
	if r.Latency <= 0 {
		t.Errorf("latency = %v", r.Latency)
	}
}

func TestCheckRedisPassword(t *testing.T) {
	s := miniredis.RunT(t)
	s.RequireAuth("pw")
	c := conn(t, "  - {name: r, type: redis, url: 'redis://"+s.Addr()+"', password: 'env:REDIS_PW'}\n")

	requireOK(t, check(t, c, map[string]string{"REDIS_PW": "pw"}))

	r := check(t, c, map[string]string{"REDIS_PW": "wrong"})
	if r.OK || r.Err == nil {
		t.Fatal("wrong password should fail")
	}
	if strings.Contains(r.Err.Error(), "wrong") {
		t.Fatalf("error leaks the password: %v", r.Err)
	}
}

func TestCheckRedisACLUser(t *testing.T) {
	s := miniredis.RunT(t)
	s.RequireUserAuth("reader", "pw")
	c := conn(t, "  - {name: r, type: redis, url: 'redis://reader@"+s.Addr()+"', password: 'env:PW'}\n")
	requireOK(t, check(t, c, map[string]string{"PW": "pw"}))
}

// The ACL user can come from a source instead of the url.
func TestCheckRedisUserSource(t *testing.T) {
	s := miniredis.RunT(t)
	s.RequireUserAuth("reader", "pw")
	c := conn(t, "  - {name: r, type: redis, url: 'redis://"+s.Addr()+"', username: 'env:RUSER', password: 'env:PW'}\n")
	requireOK(t, check(t, c, map[string]string{"RUSER": "reader", "PW": "pw"}))
	if r := check(t, c, map[string]string{"RUSER": "writer", "PW": "pw"}); r.OK {
		t.Fatal("the wrong user should fail")
	}
	if r := check(t, c, map[string]string{"PW": "pw"}); r.OK || r.Err == nil || !strings.Contains(r.Err.Error(), "username: env:RUSER") {
		t.Fatalf("missing user source: %+v", r)
	}
}

// A secret that was missing or wrong when first read (an empty `cmd:`
// output is cached like any value) is read again by the next check, which
// reports the change; workspaces then reuse the new value from the cache.
func TestCheckRereadsSecrets(t *testing.T) {
	s := miniredis.RunT(t)
	s.RequireUserAuth("reader", "s3cret-1")
	env := map[string]string{"RUSER": "reader", "PW": ""}
	res := secret.NewResolver(true)
	res.LookupEnv = func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}
	ch := NewChecker(res, 2*time.Second)
	c := conn(t, "  - {name: r, type: redis, url: 'redis://"+s.Addr()+"', username: 'env:RUSER', password: 'env:PW'}\n")
	ctx := context.Background()

	if r := ch.Check(ctx, c); r.OK || len(r.SecretsChanged) != 0 {
		t.Fatalf("empty password: %+v", r)
	}
	env["PW"] = "s3cret-1"
	r := ch.Check(ctx, c)
	requireOK(t, r)
	if fmt.Sprint(r.SecretsChanged) != "[env:PW]" {
		t.Fatalf("SecretsChanged = %v, want [env:PW]", r.SecretsChanged)
	}
	if strings.Contains(fmt.Sprintf("%+v", r), "s3cret") {
		t.Fatalf("result holds a value: %+v", r)
	}
	if _, pw, err := Credentials(ctx, res, c); err != nil || pw.Reveal() != "s3cret-1" {
		t.Fatalf("the cache should hold the new password: %v", err)
	}
	if r := ch.Check(ctx, c); !r.OK || len(r.SecretsChanged) != 0 {
		t.Fatalf("unchanged secret: %+v", r)
	}
	// Both sources change at once.
	s.RequireUserAuth("writer", "s3cret-2")
	env["RUSER"], env["PW"] = "writer", "s3cret-2"
	r = ch.Check(ctx, c)
	requireOK(t, r)
	if fmt.Sprint(r.SecretsChanged) != "[env:RUSER env:PW]" {
		t.Fatalf("SecretsChanged = %v", r.SecretsChanged)
	}
	// A source that fails now keeps the last value for workspaces; the
	// check reports the error.
	delete(env, "PW")
	if r := ch.Check(ctx, c); r.OK || r.Err == nil || len(r.SecretsChanged) != 0 {
		t.Fatalf("missing source: %+v", r)
	}
	if _, pw, err := Credentials(ctx, res, c); err != nil || pw.Reveal() != "s3cret-2" {
		t.Fatalf("a failed re-read dropped the cached password: %v", err)
	}
}

func TestSecretSources(t *testing.T) {
	cases := map[string]string{
		"  - {name: r, type: redis, url: 'redis://localhost', username: 'env:U', password: 'keychain:lode/r'}\n":             "[env:U keychain:lode/r]",
		"  - {name: r, type: redis, url: 'redis://ops@localhost', password: 'cmd:op read x'}\n":                              "[cmd:op read x]",
		"  - {name: r, type: redis, url: 'redis://localhost', username: 'env:P', password: 'env:P'}\n":                       "[env:P]",
		"  - {name: r, type: redis, url: 'redis://localhost', password: 'plain-text'}\n":                                     "[]",
		"  - {name: k, type: kafka, brokers: ['localhost:1'], sasl: {mechanism: plain, username: svc, password: 'env:K'}}\n": "[env:K]",
	}
	for yml, want := range cases {
		if got := fmt.Sprint(SecretSources(conn(t, yml))); got != want {
			t.Errorf("%s: got %s, want %s", yml, got, want)
		}
	}
}

func TestCheckRedisURLPassword(t *testing.T) {
	s := miniredis.RunT(t)
	s.RequireAuth("pw")
	c := conn(t, "  - {name: r, type: redis, url: 'redis://:pw@"+s.Addr()+"'}\n")
	requireOK(t, check(t, c, nil))
}

func TestCheckUnreachable(t *testing.T) {
	c := conn(t, "  - {name: r, type: redis, url: 'redis://localhost:1'}\n")
	start := time.Now()
	r := check(t, c, nil)
	if r.OK || r.Err == nil {
		t.Fatal("unreachable host should fail")
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("check took %v", time.Since(start))
	}
}

func TestCheckTimeout(t *testing.T) {
	// A local listener that accepts connections and never answers: the
	// handshake hangs until the timeout.
	ln, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		var held []net.Conn
		defer func() {
			for _, c := range held {
				_ = c.Close()
			}
		}()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			held = append(held, c)
		}
	}()
	c := conn(t, "  - {name: r, type: redis, url: 'redis://"+ln.Addr().String()+"'}\n")
	ch := NewChecker(resolver(nil), 200*time.Millisecond)
	start := time.Now()
	r := ch.Check(context.Background(), c)
	if r.OK {
		t.Fatal("expected failure")
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("timeout not enforced: %v", time.Since(start))
	}
}

func TestCheckInvalidConfig(t *testing.T) {
	c := conn(t, "  - {name: r, type: redis}\n")
	r := check(t, c, nil)
	if r.OK || !errors.Is(r.Err, ErrInvalidConfig) {
		t.Fatalf("got %+v", r)
	}
}

func TestCheckSecretError(t *testing.T) {
	s := miniredis.RunT(t)
	c := conn(t, "  - {name: r, type: redis, url: 'redis://"+s.Addr()+"', password: 'env:MISSING'}\n")
	r := check(t, c, nil)
	if r.OK || r.Err == nil || !strings.Contains(r.Err.Error(), "password: env:MISSING") {
		t.Fatalf("got %+v", r)
	}
}

func TestCheckKafka(t *testing.T) {
	cl := kfake.MustCluster(kfake.NumBrokers(1))
	t.Cleanup(cl.Close)
	c := conn(t, "  - {name: k, type: kafka, brokers: ['"+cl.ListenAddrs()[0]+"']}\n")
	r := check(t, c, nil)
	requireOK(t, r)
	if r.Version == "" {
		t.Error("kafka version guess is empty")
	}
}

func TestCheckKafkaSASL(t *testing.T) {
	for _, mech := range []struct{ kfake, config string }{
		{"PLAIN", config.SASLPlain},
		{"SCRAM-SHA-256", config.SASLScramSHA256},
		{"SCRAM-SHA-512", config.SASLScramSHA512},
	} {
		t.Run(mech.config, func(t *testing.T) {
			cl := kfake.MustCluster(kfake.NumBrokers(1), kfake.EnableSASL(), kfake.Superuser(mech.kfake, "lode", "pw"))
			t.Cleanup(cl.Close)
			c := conn(t, "  - name: k\n    type: kafka\n    brokers: ['"+cl.ListenAddrs()[0]+"']\n"+
				"    sasl: {mechanism: "+mech.config+", username: lode, password: 'env:KPW'}\n")

			requireOK(t, check(t, c, map[string]string{"KPW": "pw"}))
			if r := check(t, c, map[string]string{"KPW": "nope"}); r.OK {
				t.Fatal("wrong SASL password should fail")
			}
		})
	}
}

// The SASL user name can come from a source.
func TestCheckKafkaSASLUserSource(t *testing.T) {
	cl := kfake.MustCluster(kfake.NumBrokers(1), kfake.EnableSASL(), kfake.Superuser("SCRAM-SHA-512", "svc-events", "pw"))
	t.Cleanup(cl.Close)
	c := conn(t, "  - name: k\n    type: kafka\n    brokers: ['"+cl.ListenAddrs()[0]+"']\n"+
		"    sasl: {mechanism: scram-sha-512, username: 'env:KUSER', password: 'env:KPW'}\n")
	requireOK(t, check(t, c, map[string]string{"KUSER": "svc-events", "KPW": "pw"}))
	if r := check(t, c, map[string]string{"KUSER": "someone-else", "KPW": "pw"}); r.OK {
		t.Fatal("the wrong SASL user should fail")
	}
}

func TestCredentials(t *testing.T) {
	ctx := context.Background()
	res := resolver(map[string]string{"PGUSER": "ops", "PW": "pw", "EMPTY": "", "KUSER": "svc"})

	pg := conn(t, "  - {name: pg, type: postgres, url: 'postgres://localhost:5432/x', username: 'env:PGUSER', password: 'env:PW'}\n")
	rc, pw, err := Credentials(ctx, res, pg)
	if err != nil || rc.URL != "postgres://ops@localhost:5432/x" || pw.Reveal() != "pw" {
		t.Fatalf("postgres: %q %v %v", rc.URL, pw, err)
	}
	if pg.UserSource() != "env:PGUSER" {
		t.Errorf("the config connection changed: %+v", pg)
	}

	// A literal user and no password: nothing to resolve.
	my := conn(t, "  - {name: my, type: mysql, url: 'mysql://root@localhost/app'}\n")
	if rc, pw, err := Credentials(ctx, res, my); err != nil || rc.URL != my.URL || !pw.IsEmpty() {
		t.Fatalf("mysql: %q %v %v", rc.URL, pw, err)
	}

	k := conn(t, "  - {name: k, type: kafka, brokers: ['localhost:1'], tls: true, sasl: {mechanism: plain, username: 'env:KUSER', password: 'env:PW'}}\n")
	if rc, _, err := Credentials(ctx, res, k); err != nil || rc.SASL.Username != "svc" || k.SASL.Username != "env:KUSER" {
		t.Fatalf("kafka: %+v %v", rc.SASL, err)
	}

	for src, want := range map[string]string{
		"env:MISSING": "username: env:MISSING: environment variable MISSING is not set",
		"env:EMPTY":   "username: env:EMPTY is empty",
	} {
		c := conn(t, "  - {name: r, type: redis, url: 'redis://localhost', username: '"+src+"'}\n")
		if _, _, err := Credentials(ctx, res, c); err == nil || err.Error() != want {
			t.Errorf("%s: err = %v, want %q", src, err, want)
		}
	}
}

func TestFormatLatency(t *testing.T) {
	cases := map[time.Duration]string{
		0:                          "<1 ms",
		400 * time.Microsecond:     "<1 ms",
		23 * time.Millisecond:      "23 ms",
		1500 * time.Microsecond:    "2 ms",
		1234567 * time.Microsecond: "1235 ms",
	}
	for d, want := range cases {
		if got := FormatLatency(d); got != want {
			t.Errorf("FormatLatency(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestOpenSQL(t *testing.T) {
	ctx := context.Background()
	res := resolver(map[string]string{"PW": "pw"})
	pg := conn(t, "  - {name: pg, type: postgres, url: 'postgres://app@localhost:1/x', password: 'env:PW'}\n")
	db, err := OpenSQL(ctx, res, pg, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if db.DefaultNamespace() != "public" {
		t.Errorf("default namespace = %q", db.DefaultNamespace())
	}
	_ = db.Close()

	my := conn(t, "  - {name: my, type: mysql, url: 'mysql://root@localhost:1/app', password: 'env:PW'}\n")
	db, err = OpenSQL(ctx, res, my, time.Second)
	if err != nil || db.DefaultNamespace() != "app" {
		t.Fatalf("mysql: %v", err)
	}
	_ = db.Close()

	missing := conn(t, "  - {name: my, type: mysql, url: 'mysql://root@localhost/app', password: 'env:MISSING'}\n")
	if _, err := OpenSQL(ctx, res, missing, time.Second); err == nil || !strings.Contains(err.Error(), "password: env:MISSING") {
		t.Errorf("secret error = %v", err)
	}
	redis := conn(t, "  - {name: r, type: redis, url: 'redis://localhost'}\n")
	if _, err := OpenSQL(ctx, res, redis, time.Second); err == nil {
		t.Error("redis connection opened as SQL")
	}
	invalid := conn(t, "  - {name: bad, type: postgres}\n")
	if _, err := OpenSQL(ctx, res, invalid, time.Second); !errors.Is(err, ErrInvalidConfig) {
		t.Errorf("invalid config: %v", err)
	}
	// A driver config error must come back as a nil interface, not a nil
	// *sqldb.DB inside one.
	bad := &config.Connection{Name: "bad", Type: config.TypePostgres, URL: "postgres://app@localhost/x?sslmode=bogus", Valid: true}
	db, err = OpenSQL(ctx, res, bad, time.Second)
	if err == nil || db != nil {
		t.Errorf("bad driver config: db=%v err=%v", db, err)
	}
}

func TestOpenKafka(t *testing.T) {
	ctx := context.Background()
	res := resolver(map[string]string{"PW": "pw"})
	k := conn(t, "  - {name: k, type: kafka, brokers: ['localhost:1'], env: prod, sasl: {mechanism: plain, username: u, password: 'env:PW'}, tls: true}\n")
	cl, err := OpenKafka(ctx, res, k, time.Second)
	if err != nil || cl == nil {
		t.Fatalf("open: %v", err)
	}
	// env: prod is read-only: the backend refuses to produce on its own.
	if _, err := cl.Produce(ctx, kafka.ProduceRecord{Topic: "t", Partition: kafka.AllPartitions}); !errors.Is(err, kafka.ErrReadOnly) {
		t.Errorf("read-only produce: %v", err)
	}
	_ = cl.Close()

	missing := conn(t, "  - {name: k, type: kafka, brokers: ['localhost:1'], sasl: {mechanism: plain, username: u, password: 'env:MISSING'}}\n")
	if _, err := OpenKafka(ctx, res, missing, time.Second); err == nil || !strings.Contains(err.Error(), "password: env:MISSING") {
		t.Errorf("secret error = %v", err)
	}
	redis := conn(t, "  - {name: r, type: redis, url: 'redis://localhost'}\n")
	if _, err := OpenKafka(ctx, res, redis, time.Second); err == nil {
		t.Error("redis connection opened as Kafka")
	}
	invalid := conn(t, "  - {name: bad, type: kafka}\n")
	if _, err := OpenKafka(ctx, res, invalid, time.Second); !errors.Is(err, ErrInvalidConfig) {
		t.Errorf("invalid config: %v", err)
	}
}
