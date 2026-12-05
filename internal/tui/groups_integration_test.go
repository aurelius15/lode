//go:build integration

package tui

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/backend/kafka"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

// TestIntegrationKafkaGroups drives the Groups tab against the compose
// Kafka (M5 done-when): the seeded groups are listed with their lag, and
// an Empty group's offsets are reset through the wizard — dry run, typed
// confirmation — which kadm then reads back.
func TestIntegrationKafkaGroups(t *testing.T) {
	if os.Getenv("LODE_TEST_PASSWORD") == "" {
		t.Skip("LODE_TEST_PASSWORD not set (run via make it)")
	}
	old := cmdTimeout
	// Long enough for local round trips; each refresh also returns a tick
	// (an hour away) that the driver waits this long for before dropping.
	cmdTimeout = 2 * time.Second
	t.Cleanup(func() { cmdTimeout = old })

	cl, err := kgo.NewClient(kgo.SeedBrokers("localhost:19092"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cl.Close) // after the group's deletion below (cleanups run last first)
	adm := kadm.NewClient(cl)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	id := fmt.Sprintf("%swizard-%d", itGroupPrefix, time.Now().UnixNano())
	var offs kadm.Offsets
	for p := range int32(6) {
		offs.AddOffset("lode.orders", p, 10, -1)
	}
	if err := adm.CommitAllOffsets(ctx, id, offs); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = adm.DeleteGroup(context.Background(), id) })

	cfg := config.Load("../../example.config.yaml")
	cfg.Defaults.Refresh = time.Hour // no auto-refresh inside the synchronous driver
	secrets := secret.NewResolver(true)
	open := func(ctx context.Context, c config.Connection, timeout time.Duration) (kafka.Kafka, error) {
		return backend.OpenKafka(ctx, secrets, &c, timeout)
	}
	m := newModel(t, Options{Config: cfg, Checker: func(context.Context, *config.Connection) backend.Result { return backend.Result{} },
		OpenKafka: open, HomeDir: t.TempDir(), Now: time.Now}, 160, 40)
	defer func() { _, _ = m.quit() }()
	m = openByFilter(t, m, "kafka-local")
	m = drive(t, m, keyMsg("3"))
	mustContain(t, m, "groups", "lode-seed-lagging", "Empty")

	m = drive(t, m, append([]tea.Msg{keyMsg("/")}, typeKeys(id)...)...)
	m = drive(t, m, keyMsg("enter"))
	mustContain(t, m, "side panel", "state Empty · 0 members", "lode.orders 0 10")

	// all topics → earliest: a dry run, then the typed confirmation.
	m = drive(t, m, keyMsg("o"), keyMsg("enter"), keyMsg("enter"))
	mustContain(t, m, "dry run", "3/4 dry run", "6 offsets · total delta -60", "nothing is committed yet")
	if got, _ := adm.FetchOffsets(ctx, id); got.Error() != nil || offset(got, 0) != 10 {
		t.Fatalf("the dry run committed: %v", got)
	}
	m = drive(t, m, keyMsg("enter"), paste(id), keyMsg("enter"))
	mustContain(t, m, "done", "✓ committed 6 offsets")
	got, err := adm.FetchOffsets(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	starts, err := adm.ListStartOffsets(ctx, "lode.orders")
	if err != nil {
		t.Fatal(err)
	}
	for p := range int32(6) {
		lo, _ := starts.Lookup("lode.orders", p)
		if offset(got, p) != lo.Offset {
			t.Fatalf("partition %d committed at %d, want the log start %d", p, offset(got, p), lo.Offset)
		}
	}
	// The list shows the new lag after closing the wizard.
	m = drive(t, m, keyMsg("esc"))
	mustContain(t, m, "after", id)
}

func offset(rs kadm.OffsetResponses, p int32) int64 {
	o, ok := rs.Lookup("lode.orders", p)
	if !ok {
		return -1
	}
	return o.At
}
