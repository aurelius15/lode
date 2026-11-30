//go:build integration

// Integration tests against testdata/docker-compose.yml (`make it`).
// LODE_TEST_PASSWORD must match the compose services (Makefile sets it).

package backend

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aurelius15/lode/internal/secret"
)

func itPassword(t *testing.T) {
	t.Helper()
	if os.Getenv("LODE_TEST_PASSWORD") == "" {
		t.Skip("LODE_TEST_PASSWORD not set (run via make it)")
	}
}

func TestIntegrationCheck(t *testing.T) {
	itPassword(t)
	cases := []struct {
		yml         string
		wantVersion string
	}{
		{"  - {name: pg, type: postgres, url: 'postgres://lode@localhost:15432/lode?sslmode=disable', password: 'env:LODE_TEST_PASSWORD'}\n", "17."},
		{"  - {name: pg-ro, type: postgres, url: 'postgres://lode@localhost:15432/lode?sslmode=disable', password: 'cmd:printenv LODE_TEST_PASSWORD', env: prod}\n", "17."},
		{"  - {name: my, type: mysql, url: 'mysql://root@localhost:13306/lode', password: 'env:LODE_TEST_PASSWORD'}\n", "8.4"},
		{"  - {name: my-ro, type: mysql, url: 'mysql://root@localhost:13306/lode', password: 'env:LODE_TEST_PASSWORD', env: prod}\n", "8.4"},
		{"  - {name: maria, type: mariadb, url: 'mariadb://root@localhost:13307/lode', password: 'env:LODE_TEST_PASSWORD'}\n", "11.4"},
		{"  - {name: maria-ro, type: mariadb, url: 'mariadb://root@localhost:13307/lode', password: 'env:LODE_TEST_PASSWORD', env: prod}\n", "11.4"},
		{"  - {name: redis, type: redis, url: 'redis://localhost:16379/0'}\n", "7.4"},
		{"  - {name: valkey, type: redis, url: 'redis://default@localhost:16380/0', password: 'env:LODE_TEST_PASSWORD'}\n", "valkey 8"},
		{"  - {name: cluster, type: redis, url: 'redis://localhost:17000', mode: cluster}\n", "7.4"},
		{"  - {name: kafka, type: kafka, brokers: ['localhost:19092']}\n", "3."},
	}
	ch := NewChecker(secret.NewResolver(false), 10*time.Second)
	for _, tc := range cases {
		c := conn(t, tc.yml)
		t.Run(c.Name, func(t *testing.T) {
			r := ch.Check(context.Background(), c)
			if !r.OK {
				t.Fatalf("check failed: %v", r.Err)
			}
			if !strings.HasPrefix(r.Version, tc.wantVersion) {
				t.Errorf("version = %q, want prefix %q", r.Version, tc.wantVersion)
			}
		})
	}
}

func TestIntegrationWrongPassword(t *testing.T) {
	itPassword(t)
	t.Setenv("LODE_WRONG", "definitely-wrong")
	for _, yml := range []string{
		"  - {name: pg, type: postgres, url: 'postgres://lode@localhost:15432/lode?sslmode=disable', password: 'env:LODE_WRONG'}\n",
		"  - {name: my, type: mysql, url: 'mysql://root@localhost:13306/lode', password: 'env:LODE_WRONG'}\n",
		"  - {name: valkey, type: redis, url: 'redis://localhost:16380', password: 'env:LODE_WRONG'}\n",
	} {
		c := conn(t, yml)
		r := NewChecker(secret.NewResolver(false), 5*time.Second).Check(context.Background(), c)
		if r.OK {
			t.Errorf("%s: wrong password accepted", c.Name)
		}
		if r.Err != nil && strings.Contains(r.Err.Error(), "definitely-wrong") {
			t.Errorf("%s: error leaks password: %v", c.Name, r.Err)
		}
	}
}
