package redis

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

func TestParseVersion(t *testing.T) {
	cases := map[string]string{
		"# Server\r\nredis_version:7.4.1\r\nredis_mode:standalone\r\n":                      "7.4.1",
		"# Server\r\nredis_version:7.2.4\r\nserver_name:valkey\r\nvalkey_version:8.0.1\r\n": "valkey 8.0.1",
		"": "",
	}
	for info, want := range cases {
		if got := parseVersion(info); got != want {
			t.Errorf("parseVersion(%q) = %q, want %q", info, got, want)
		}
	}
}

func TestOpenStandaloneSelectsDB(t *testing.T) {
	s := miniredis.RunT(t)
	c := &config.Connection{Name: "r", Type: config.TypeRedis, URL: "redis://" + s.Addr() + "/3", Valid: true}
	cl, err := Open(c, Options{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	ctx := context.Background()
	if err := cl.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	if err := cl.c.Set(ctx, "k", "v", 0).Err(); err != nil {
		t.Fatal(err)
	}
	s.Select(3)
	if !s.Exists("k") {
		t.Fatal("key was not written to DB 3")
	}
	if cl.IsCluster() {
		t.Fatal("standalone client reports cluster")
	}
}

func TestOpenClusterClient(t *testing.T) {
	c := &config.Connection{Name: "r", Type: config.TypeRedis, URL: "rediss://user@localhost:7000", Mode: config.ModeCluster, Valid: true}
	cl, err := Open(c, Options{Password: secret.New("pw"), Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	if !cl.IsCluster() {
		t.Fatal("expected a cluster client")
	}
}

func TestOpenBadURLDoesNotEchoIt(t *testing.T) {
	c := &config.Connection{Name: "r", Type: config.TypeRedis, URL: "redis://u:topsecret@localhost/notanumber", Valid: true}
	_, err := Open(c, Options{Timeout: time.Second})
	if err == nil {
		t.Fatal("expected an error")
	}
	if got := err.Error(); got == "" || strings.Contains(got, "topsecret") {
		t.Fatalf("err = %q", got)
	}
}
