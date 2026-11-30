package kafka

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kfake"

	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

// selfSigned returns a server certificate for 127.0.0.1 and a pool that
// trusts it.
func selfSigned(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "lode-test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:              []string{"localhost"},
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool
}

func ping(t *testing.T, c *config.Connection, o Options) error {
	t.Helper()
	if o.Timeout == 0 {
		o.Timeout = 2 * time.Second
	}
	cl, err := Open(c, o)
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := cl.Ping(ctx); err != nil {
		return err
	}
	v, err := cl.Version(ctx)
	if err != nil {
		return err
	}
	if v == "" {
		t.Error("empty version")
	}
	return nil
}

func TestTLSAndSCRAM(t *testing.T) {
	cert, pool := selfSigned(t)
	cl := kfake.MustCluster(
		kfake.NumBrokers(1),
		kfake.TLS(&tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}),
		kfake.EnableSASL(),
		kfake.Superuser("SCRAM-SHA-512", "lode", "pw"),
	)
	t.Cleanup(cl.Close)
	c := &config.Connection{
		Name: "k", Type: config.TypeKafka, Brokers: cl.ListenAddrs(), TLS: true, Valid: true,
		SASL: &config.SASL{Mechanism: config.SASLScramSHA512, Username: "lode", Password: "env:X"},
	}
	trusted := &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	if err := ping(t, c, Options{Password: secret.New("pw"), TLSConfig: trusted}); err != nil {
		t.Fatalf("TLS + SCRAM: %v", err)
	}
	// Without trusting the test CA the handshake must fail.
	if err := ping(t, c, Options{Password: secret.New("pw"), Timeout: 500 * time.Millisecond}); err == nil {
		t.Fatal("untrusted certificate accepted")
	}
}

func TestPlaintext(t *testing.T) {
	cl := kfake.MustCluster(kfake.NumBrokers(3))
	t.Cleanup(cl.Close)
	c := &config.Connection{Name: "k", Type: config.TypeKafka, Brokers: cl.ListenAddrs(), Valid: true}
	if err := ping(t, c, Options{}); err != nil {
		t.Fatal(err)
	}
}

func TestMechanism(t *testing.T) {
	cases := map[string]string{
		config.SASLPlain:       "PLAIN",
		config.SASLScramSHA256: "SCRAM-SHA-256",
		config.SASLScramSHA512: "SCRAM-SHA-512",
		config.SASLAWSMSKIAM:   "AWS_MSK_IAM",
	}
	for mech, want := range cases {
		c := &config.Connection{Type: config.TypeKafka, SASL: &config.SASL{Mechanism: mech, Username: "u"}}
		m, err := mechanism(c, Options{Password: secret.New("p")})
		if err != nil || m == nil || m.Name() != want {
			t.Errorf("%s: mechanism = %v, %v", mech, m, err)
		}
	}
	for _, c := range []*config.Connection{
		{Type: config.TypeKafka},
		{Type: config.TypeKafka, SASL: &config.SASL{Mechanism: config.SASLNone}},
	} {
		if m, err := mechanism(c, Options{}); m != nil || err != nil {
			t.Errorf("no SASL: got %v, %v", m, err)
		}
	}
}

func TestFormatGuess(t *testing.T) {
	cases := map[string]string{
		"v3.8":                   "3.8",
		"at least v4.0":          "4.0+",
		"between v2.4 and v2.5":  "between v2.4 and v2.5",
		"unknown custom version": "unknown custom version",
	}
	for in, want := range cases {
		if got := formatGuess(in); got != want {
			t.Errorf("formatGuess(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseProcessCredentials(t *testing.T) {
	c, err := parseProcessCredentials([]byte(`{"Version":1,"AccessKeyId":"AKIDEXAMPLE","SecretAccessKey":"sk","SessionToken":"tok","Expiration":"2026-11-30T20:00:00Z"}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Auth.AccessKey != "AKIDEXAMPLE" || c.Auth.SecretKey != "sk" || c.Auth.SessionToken != "tok" {
		t.Fatalf("auth = %+v", c.Auth)
	}
	if !c.Expiration.Equal(time.Date(2026, 11, 30, 20, 0, 0, 0, time.UTC)) {
		t.Fatalf("expiration = %v", c.Expiration)
	}
	for _, bad := range []string{"not json", `{"Version":1}`} {
		_, err := parseProcessCredentials([]byte(bad))
		if err == nil {
			t.Errorf("%q: expected error", bad)
		}
		if err != nil && strings.Contains(err.Error(), "sk") {
			t.Errorf("error leaks output: %v", err)
		}
	}
}

func TestAWSCLICredentials(t *testing.T) {
	orig := lookPath
	t.Cleanup(func() { lookPath = orig })
	lookPath = func(string) (string, error) { return "/usr/local/bin/aws", nil }

	var gotArgs, gotEnv []string
	run := func(_ context.Context, env []string, name string, args ...string) ([]byte, error) {
		gotArgs, gotEnv = append([]string{name}, args...), env
		return []byte(`{"Version":1,"AccessKeyId":"AK","SecretAccessKey":"SK"}`), nil
	}
	c, err := AWSCLICredentials(run)(context.Background(), "prod", "eu-central-1")
	if err != nil {
		t.Fatal(err)
	}
	if c.Auth.AccessKey != "AK" || !c.Expiration.IsZero() {
		t.Fatalf("creds = %+v", c)
	}
	if got := strings.Join(gotArgs, " "); got != "aws configure export-credentials --format process --profile prod" {
		t.Fatalf("args = %q", got)
	}
	if len(gotEnv) != 1 || gotEnv[0] != "AWS_REGION=eu-central-1" {
		t.Fatalf("env = %v", gotEnv)
	}

	lookPath = func(string) (string, error) { return "", errors.New("not found") }
	if _, err := AWSCLICredentials(run)(context.Background(), "", ""); err == nil || !strings.Contains(err.Error(), "brew install awscli") {
		t.Fatalf("missing CLI: err = %v", err)
	}
}

func TestCredCacheRefreshesBeforeExpiry(t *testing.T) {
	calls := 0
	exp := time.Now().Add(time.Hour)
	cc := &credCache{fn: func(context.Context, string, string) (Credentials, error) {
		calls++
		c := Credentials{Expiration: exp}
		c.Auth.AccessKey = "AK"
		return c, nil
	}}
	ctx := context.Background()
	for range 3 {
		if _, err := cc.get(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	exp = time.Now().Add(time.Minute) // inside the refresh margin
	cc.cur.Expiration = exp
	if _, err := cc.get(ctx); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2 (refresh near expiry)", calls)
	}
}
