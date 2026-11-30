//go:build integration

package sqldb

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

// TestIntegrationReadOnly checks that env: prod connections cannot write,
// enforced by the server (SPEC §7.1).
func TestIntegrationReadOnly(t *testing.T) {
	pw := os.Getenv("LODE_TEST_PASSWORD")
	if pw == "" {
		t.Skip("LODE_TEST_PASSWORD not set (run via make it)")
	}
	cases := []struct {
		typ config.Type
		url string
	}{
		{config.TypePostgres, "postgres://lode@localhost:15432/lode?sslmode=disable"},
		{config.TypeMySQL, "mysql://root@localhost:13306/lode"},
		{config.TypeMariaDB, "mariadb://root@localhost:13307/lode"},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, tc := range cases {
		t.Run(string(tc.typ), func(t *testing.T) {
			rw := &config.Connection{Name: "rw", Type: tc.typ, URL: tc.url, Env: config.EnvDev, Valid: true}
			ro := &config.Connection{Name: "ro", Type: tc.typ, URL: tc.url, Env: config.EnvProd, Valid: true}

			w, err := Open(rw, secret.New(pw), 5*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer w.Close()
			if _, err := w.db.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS lode_it_probe (id int)"); err != nil {
				t.Fatal(err)
			}
			defer func() { _, _ = w.db.ExecContext(context.Background(), "DROP TABLE lode_it_probe") }()

			r, err := Open(ro, secret.New(pw), 5*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			if _, err := r.db.ExecContext(ctx, "INSERT INTO lode_it_probe (id) VALUES (1)"); err == nil {
				t.Fatal("read-only connection could write")
			}
			if _, err := w.db.ExecContext(ctx, "INSERT INTO lode_it_probe (id) VALUES (1)"); err != nil {
				t.Fatalf("read-write connection could not write: %v", err)
			}
		})
	}
}
