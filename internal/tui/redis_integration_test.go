//go:build integration

package tui

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/backend/redis"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

// TestIntegrationRedisWorkspaces drives the real app against the seeded
// Redis, Valkey and cluster (make it) through example.config.yaml: keys
// load page by page, the tree groups them, the side panel shows a large
// hash and a stream with its group, and the Console runs commands.
func TestIntegrationRedisWorkspaces(t *testing.T) {
	if os.Getenv("LODE_TEST_PASSWORD") == "" {
		t.Skip("LODE_TEST_PASSWORD not set (run via make it)")
	}
	old := cmdTimeout
	cmdTimeout = 10 * time.Second
	t.Cleanup(func() { cmdTimeout = old })

	cfg := config.Load("../../example.config.yaml")
	secrets := secret.NewResolver(true)
	checker := backend.NewChecker(secrets, 5*time.Second)
	check := func(ctx context.Context, c *config.Connection) backend.Result {
		if c.Type != config.TypeRedis {
			return backend.Result{}
		}
		return checker.Check(ctx, c)
	}
	open := func(ctx context.Context, c config.Connection, timeout time.Duration) (redis.Redis, error) {
		return backend.OpenRedis(ctx, secrets, &c, timeout)
	}
	for _, name := range []string{"redis-local", "valkey-local", "redis-cluster"} {
		t.Run(name, func(t *testing.T) {
			m := newModel(t, Options{Config: cfg, Checker: check, OpenRedis: open, StateDir: t.TempDir()}, 140, 40)
			defer func() { _, _ = m.quit() }()
			m = openByFilter(t, m, name)
			requireView(t, m, "keys · match * · ", " scanned · more")
			// The big hash, by pattern.
			m = drive(t, m, keyMsg("/"))
			m = drive(t, m, typeKeys("big:*")...)
			m = drive(t, m, keyMsg("enter"))
			requireView(t, m, "keys · match big:* · 4 scanned")
			for range 4 {
				if strings.Contains(view(m), "▸ big:hash") {
					break
				}
				m = drive(t, m, keyMsg("j"))
			}
			requireView(t, m, "hash · 12,000 fields", "field:", "enter shows all")
			m = drive(t, m, keyMsg("enter"))
			requireView(t, m, "big:hash · ", " of 12,000 loaded")
			m = drive(t, m, keyMsg("esc"), keyMsg("esc"))
			// The tree groups the keys (opened down to the selected one).
			// Which key is selected depends on SCAN order; jump to the top
			// so the branch rows are on screen whichever it is.
			m = drive(t, m, keyMsg("t"), keyMsg("g"))
			requireView(t, m, "· tree", "− ", "+ ", "  (")
			// The stream and its consumer group.
			m = drive(t, m, keyMsg("t"), keyMsg("/"))
			m = drive(t, m, typeKeys("events:*")...)
			m = drive(t, m, keyMsg("enter"))
			requireView(t, m, "stream · 1,000 entries", "lode-seed-workers", "60", "900")
			// The Console.
			m = drive(t, m, keyMsg("2"), paste("HGETALL user:3:session"), keyMsg("enter"))
			requireView(t, m, `"user_id" => "3"`, `"device" => "ios"`)
			m = drive(t, m, paste("KEYS *"), keyMsg("enter"))
			requireView(t, m, "(refused) KEYS is blocked")
		})
	}
}
