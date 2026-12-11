package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/exp/golden"
	"github.com/charmbracelet/x/exp/teatest"
	"github.com/muesli/termenv"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/aurelius15/lode/internal/backend/kafka"
	"github.com/aurelius15/lode/internal/backend/kafka/kafkatest"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/tui/kafkaws"
)

func init() {
	// Synchronous tests: no debounce, batches hand over what is there.
	kafkaws.DetailDelay = 0
	kafkaws.BatchWindow = 0
	// Message times render in the local zone; pin it for the goldens.
	time.Local = time.UTC
}

// kafkaFakes opens in-memory Kafka backends and remembers them per
// connection.
type kafkaFakes struct {
	mu    sync.Mutex
	byCon map[string][]*kafkatest.Fake
}

func newKafkaFakes() *kafkaFakes { return &kafkaFakes{byCon: map[string][]*kafkatest.Fake{}} }

func (f *kafkaFakes) open(_ context.Context, c config.Connection, _ time.Duration) (kafka.Kafka, error) {
	fk := kafkatest.New()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.byCon[c.Name] = append(f.byCon[c.Name], fk)
	return fk, nil
}

// last returns the newest backend opened for name.
func (f *kafkaFakes) last(t *testing.T, name string) *kafkatest.Fake {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	fs := f.byCon[name]
	if len(fs) == 0 {
		t.Fatalf("no backend opened for %s", name)
	}
	return fs[len(fs)-1]
}

// prodKafka is a config with a read-only (env: prod) Kafka connection.
func prodKafka(t *testing.T, extra string) *config.Config {
	t.Helper()
	cfg := config.Parse("c.yaml", []byte(extra+`connections:
  - name: events-prod
    type: kafka
    brokers: [localhost:9094]
    env: prod
`))
	for _, p := range cfg.Problems {
		if p.Severity == config.SeverityError {
			t.Fatalf("config: %s", p)
		}
	}
	return cfg
}

// --- golden tests (teatest, 120x30, dark theme) ---

func openKafkaGolden(t *testing.T, opts Options, name, ready string) *teatest.TestModel {
	t.Helper()
	opts.HomeDir, opts.Now = fakeHome, fixedNow
	if opts.OpenKafka == nil {
		opts.OpenKafka = newKafkaFakes().open
	}
	tm := newTestModel(t, opts)
	waitFor(t, tm, "checked")
	tm.Send(keyMsg("/"))
	for _, m := range typeKeys(name) {
		tm.Send(m)
	}
	tm.Send(keyMsg("enter"))
	tm.Send(keyMsg("enter"))
	waitFor(t, tm, ready)
	return tm
}

// waitForAll waits until one frame batch contains every string.
func waitForAll(t *testing.T, tm *teatest.TestModel, ss ...string) {
	t.Helper()
	teatest.WaitFor(t, tm.Output(), func(b []byte) bool {
		for _, s := range ss {
			if !bytes.Contains(b, []byte(s)) {
				return false
			}
		}
		return true
	}, teatest.WithDuration(5*time.Second), teatest.WithCheckInterval(10*time.Millisecond))
}

func sendKeys(tm *teatest.TestModel, ks ...string) {
	for _, k := range ks {
		tm.Send(keyMsg(k))
	}
}

func TestKafkaTopicsGolden(t *testing.T) {
	tm := openKafkaGolden(t, Options{}, "events-stage", "under-replicated")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

// openOldest opens orders.events in the Messages tab from oldest.
func openOldest(t *testing.T, tm *teatest.TestModel) {
	t.Helper()
	sendKeys(tm, "enter")
	waitFor(t, tm, "following ●")
	sendKeys(tm, "o", "right", "right", "enter")
	waitFor(t, tm, "from: oldest · following ● · 12 buffered")
}

func TestKafkaMessagesGolden(t *testing.T) {
	tm := openKafkaGolden(t, Options{}, "events-stage", "under-replicated")
	openOldest(t, tm)
	sendKeys(tm, "j")
	waitFor(t, tm, "p1 @ 3")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestKafkaStartPickerGolden(t *testing.T) {
	tm := openKafkaGolden(t, Options{}, "events-stage", "under-replicated")
	sendKeys(tm, "enter")
	waitFor(t, tm, "following ●")
	sendKeys(tm, "o", "left", "tab")
	tm.Send(paste("-15m"))
	waitFor(t, tm, "-15m")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestKafkaProduceGolden(t *testing.T) {
	tm := openKafkaGolden(t, Options{}, "events-stage", "under-replicated")
	sendKeys(tm, "p")
	waitFor(t, tm, "Produce to orders.events")
	tm.Send(paste("order-88213"))
	sendKeys(tm, "tab")
	tm.Send(paste("{\"type\":\"paid\",\n \"amount\": 129.90}"))
	sendKeys(tm, "tab")
	tm.Send(paste("trace-id=9f2c")) // processed before finalView's quit
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestKafkaReadOnlyGolden(t *testing.T) {
	tm := openKafkaGolden(t, Options{Config: prodKafka(t, "")}, "events-prod", "under-replicated")
	sendKeys(tm, "p")
	waitFor(t, tm, "producing is disabled")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

// Review finding: the Messages tab drives the real client too (kfake):
// the default newest + follow tails new records instead of stopping, a
// bounded read ends, and f after ctrl+c resumes the tail at once.
func TestKafkaRealClientTail(t *testing.T) {
	kc := kfake.MustCluster(kfake.NumBrokers(1), kfake.SeedTopics(2, "orders.events"))
	t.Cleanup(kc.Close)
	pro, err := kgo.NewClient(kgo.SeedBrokers(kc.ListenAddrs()...), kgo.RecordPartitioner(kgo.ManualPartitioner()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pro.Close)
	produce := func(p int32, key string) {
		t.Helper()
		r := &kgo.Record{Topic: "orders.events", Partition: p, Key: []byte(key), Value: []byte(`{"k":"` + key + `"}`)}
		if err := pro.ProduceSync(context.Background(), r).FirstErr(); err != nil {
			t.Fatal(err)
		}
	}
	produce(0, "before-1")
	produce(1, "before-2")
	open := func(_ context.Context, c config.Connection, timeout time.Duration) (kafka.Kafka, error) {
		c.Brokers = kc.ListenAddrs()
		return kafka.Open(&c, kafka.Options{Timeout: timeout})
	}
	tm := openKafkaGolden(t, Options{OpenKafka: open}, "kafka-local", "topics · 1")
	sendKeys(tm, "enter")
	waitFor(t, tm, "from: newest · following ● · 0 buffered")
	produce(1, "live-1")
	waitForAll(t, tm, "following ● · 1 buffered", "live-1")
	// ctrl+c stops the tail; one f resumes it from the next offsets.
	sendKeys(tm, "ctrl+c")
	waitFor(t, tm, "· stopped ·")
	produce(0, "while-stopped")
	sendKeys(tm, "f")
	waitForAll(t, tm, "following ● · 2 buffered", "while-stopped")
	// Follow off + oldest: a bounded read that ends.
	sendKeys(tm, "f")
	waitFor(t, tm, "· stopped ·")
	sendKeys(tm, "o", "right", "right", "enter")
	waitFor(t, tm, "from: oldest · end reached · 4 buffered")
	sendKeys(tm, "q")
	tm.WaitFinished(t, teatest.WithFinalTimeout(5*time.Second))
}

// A live tail shows messages produced after it started.
func TestKafkaFollowLive(t *testing.T) {
	kf := newKafkaFakes()
	tm := openKafkaGolden(t, Options{OpenKafka: kf.open}, "events-stage", "under-replicated")
	sendKeys(tm, "enter")
	waitFor(t, tm, "from: newest · following ● · 0 buffered")
	fk := kf.last(t, "events-stage")
	fk.Append("orders.events", 2, kafka.Record{Key: []byte("live-1"), Value: []byte(`{"live":true}`), Timestamp: kafkatest.Base})
	waitForAll(t, tm, "1 buffered", "live-1")
	// space pauses rendering; messages keep arriving into the buffer.
	sendKeys(tm, " ")
	waitFor(t, tm, "paused ‖")
	fk.Append("orders.events", 0, kafka.Record{Key: []byte("live-2"), Value: []byte("x"), Timestamp: kafkatest.Base})
	waitFor(t, tm, "paused ‖ +1")
	sendKeys(tm, " ")
	waitFor(t, tm, "live-2")
	// f stops following; f again resumes from the next offsets.
	sendKeys(tm, "f")
	waitFor(t, tm, "· stopped ·")
	fk.Append("orders.events", 1, kafka.Record{Key: []byte("while-stopped"), Value: []byte("x"), Timestamp: kafkatest.Base})
	sendKeys(tm, "f")
	waitFor(t, tm, "while-stopped")
	// q closes every workspace before the program exits.
	sendKeys(tm, "q")
	tm.WaitFinished(t, teatest.WithFinalTimeout(5*time.Second))
	deadline := time.Now().Add(3 * time.Second)
	for fk.Consumers() > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := fk.Consumers(); n != 0 || !fk.Closed() {
		t.Fatalf("after quit: %d consumers running, closed %v", n, fk.Closed())
	}
}

// --- behaviour (synchronous) ---

func kafkaModel(t *testing.T, opts Options, name string, w, h int) Model {
	t.Helper()
	if opts.Now == nil {
		opts.Now = fixedNow
	}
	if opts.HomeDir == "" {
		opts.HomeDir = t.TempDir()
	}
	m := newModel(t, opts, w, h)
	return openByFilter(t, m, name)
}

func TestKafkaTopicsTab(t *testing.T) {
	m := kafkaModel(t, Options{}, "events-stage", 120, 30)
	v := view(m)
	for _, want := range []string{"topics · 4", "orders.events", "payments.events", "users.cdc", "compact", "audit", "∞",
		"partitions 3 · RF 3 · cleanup delete", "retention.ms 604800000 (7d)", "1 under-replicated partition(s)",
		"enter messages", "p produce"} {
		if !strings.Contains(v, want) {
			t.Errorf("missing %q:\n%s", want, v)
		}
	}
	if strings.Contains(v, "__consumer_offsets") {
		t.Fatal("internal topic shown by default")
	}
	m = drive(t, m, keyMsg("a"))
	if v := view(m); !strings.Contains(v, "__consumer_offsets") || !strings.Contains(v, "_schemas") || !strings.Contains(v, "internal shown") {
		t.Fatalf("a did not show internal topics:\n%s", v)
	}
	// Selecting another topic loads its details.
	m = drive(t, m, keyMsg("a"), keyMsg("j"))
	if v := view(m); !strings.Contains(v, "min.insync.replicas") || !strings.Contains(v, "payments.events ") {
		t.Fatalf("payments.events details:\n%s", v)
	}
}

func TestKafkaMessagesFlow(t *testing.T) {
	var copied string
	m := kafkaModel(t, Options{Copy: func(s string) error { copied = s; return nil }}, "events-stage", 120, 30)
	m = drive(t, m, keyMsg("enter"))
	if ws := m.Workspace("events-stage"); ws.Active() != 1 {
		t.Fatalf("enter did not open Messages (tab %d)", ws.Active())
	}
	if v := view(m); !strings.Contains(v, "orders.events · from: newest · following ● · 0 buffered") || !strings.Contains(v, "waiting for new messages") {
		t.Fatalf("messages tab:\n%s", v)
	}
	// Start from oldest: all 12 messages, newest first, JSON in the panel.
	m = drive(t, m, keyMsg("o"), tea.KeyMsg{Type: tea.KeyRight}, tea.KeyMsg{Type: tea.KeyRight}, keyMsg("enter"))
	v := view(m)
	for _, want := range []string{"from: oldest · following ● · 12 buffered", "order-88211", `{"type":"shipped","order":`, "p2 @ 3",
		"trace-id", `"type": "shipped",`, "json · 48 B"} {
		if !strings.Contains(v, want) {
			t.Errorf("missing %q:\n%s", want, v)
		}
	}
	// y copies the value.
	m = drive(t, m, keyMsg("y"))
	if copied != `{"type":"shipped","order":88211,"amount":111.90}` {
		t.Fatalf("copied %q", copied)
	}
	// Filter: substring, case-insensitive, on key, value or a header
	// as key=value; re: regex.
	m = drive(t, m, append([]tea.Msg{keyMsg("/")}, typeKeys("PAID")...)...)
	if v := view(m); !strings.Contains(v, "4 of 12 buffered") || strings.Contains(v, `"shipped"`) {
		t.Fatalf("filter paid:\n%s", v)
	}
	m = drive(t, m, keyMsg("esc"))
	m = drive(t, m, append([]tea.Msg{keyMsg("/")}, typeKeys("TRACE-ID=9f2c000a")...)...)
	if v := view(m); !strings.Contains(v, "1 of 12 buffered") || !strings.Contains(v, "order-88210") {
		t.Fatalf("header filter:\n%s", v)
	}
	m = drive(t, m, keyMsg("esc"))
	m = drive(t, m, append([]tea.Msg{keyMsg("/")}, typeKeys(`re:order-8820[0-2]$`)...)...)
	m = drive(t, m, keyMsg("enter"))
	if v := view(m); !strings.Contains(v, "3 of 12 buffered") {
		t.Fatalf("regex filter:\n%s", v)
	}
	m = drive(t, m, keyMsg("esc"))
	// enter shows the whole message; esc returns.
	m = drive(t, m, keyMsg("enter"))
	if v := view(m); !strings.Contains(v, "orders.events · partition 2 · offset 3") || !strings.Contains(v, "HEADERS") {
		t.Fatalf("message view:\n%s", v)
	}
	m = drive(t, m, keyMsg("esc"))
	// Partition filter: newest − 1 on partition 1 only.
	m = drive(t, m, keyMsg("o"), tea.KeyMsg{Type: tea.KeyLeft}, keyMsg("tab"))
	m = drive(t, m, typeKeys("1")...)
	m = drive(t, m, keyMsg("tab"), tea.KeyMsg{Type: tea.KeyCtrlU})
	m = drive(t, m, typeKeys("1")...)
	m = drive(t, m, keyMsg("enter"))
	if v := view(m); !strings.Contains(v, "orders.events · p1 · from: newest-1 · following ● · 1 buffered") || !strings.Contains(v, "order-88210") {
		t.Fatalf("newest-1 on p1:\n%s", v)
	}
	// P back to all partitions.
	m = drive(t, m, keyMsg("P"), tea.KeyMsg{Type: tea.KeyCtrlU})
	m = drive(t, m, typeKeys("all")...)
	m = drive(t, m, keyMsg("enter"))
	if v := view(m); !strings.Contains(v, "from: newest-1 · following ● · 3 buffered") {
		t.Fatalf("P all:\n%s", v)
	}
	// An exact offset needs a partition.
	m = drive(t, m, keyMsg("o"), tea.KeyMsg{Type: tea.KeyRight}, tea.KeyMsg{Type: tea.KeyRight}, keyMsg("tab"), tea.KeyMsg{Type: tea.KeyCtrlU})
	m = drive(t, m, typeKeys("2")...)
	m = drive(t, m, keyMsg("enter"))
	if v := view(m); !strings.Contains(v, "an exact offset needs a partition") {
		t.Fatalf("offset without a partition:\n%s", v)
	}
	m = drive(t, m, keyMsg("tab"), tea.KeyMsg{Type: tea.KeyCtrlU})
	m = drive(t, m, typeKeys("0")...)
	m = drive(t, m, keyMsg("enter"))
	if v := view(m); !strings.Contains(v, "p0 · from: offset 2 · following ● · 2 buffered") {
		t.Fatalf("offset 2 on p0:\n%s", v)
	}
	// A relative timestamp: the fake's records are a second apart.
	m = drive(t, m, keyMsg("o"), tea.KeyMsg{Type: tea.KeyRight}, keyMsg("tab"), tea.KeyMsg{Type: tea.KeyCtrlU})
	m = drive(t, m, typeKeys("-3s")...)
	m = drive(t, m, keyMsg("tab"), tea.KeyMsg{Type: tea.KeyCtrlU})
	m = drive(t, m, typeKeys("all")...)
	m = drive(t, m, keyMsg("enter"))
	if v := view(m); !strings.Contains(v, "from: -3s · following ● · 4 buffered") {
		t.Fatalf("-3s:\n%s", v)
	}
	// ctrl+c stops reading instead of quitting.
	m = drive(t, m, keyMsg("ctrl+c"))
	if v := view(m); !strings.Contains(v, "· stopped ·") {
		t.Fatalf("ctrl+c:\n%s", v)
	}
}

func TestKafkaFollowOffBoundedRead(t *testing.T) {
	m := kafkaModel(t, Options{}, "events-stage", 120, 30)
	m = drive(t, m, keyMsg("enter"), keyMsg("f"))
	if v := view(m); !strings.Contains(v, "from: newest · stopped") {
		t.Fatalf("f:\n%s", v)
	}
	// With follow off, oldest reads up to the end and stops.
	m = drive(t, m, keyMsg("o"), tea.KeyMsg{Type: tea.KeyRight}, tea.KeyMsg{Type: tea.KeyRight}, keyMsg("enter"))
	if v := view(m); !strings.Contains(v, "from: oldest · end reached · 12 buffered") {
		t.Fatalf("bounded oldest:\n%s", v)
	}
}

func TestKafkaBufferDropsOldest(t *testing.T) {
	cfg := loadFixture(t)
	cfg.Defaults.KafkaBuffer = 5
	m := kafkaModel(t, Options{Config: cfg}, "events-stage", 200, 30)
	m = drive(t, m, keyMsg("enter"), keyMsg("o"), tea.KeyMsg{Type: tea.KeyRight}, tea.KeyMsg{Type: tea.KeyRight}, keyMsg("enter"))
	v := view(m)
	if !strings.Contains(v, "5 buffered") || !strings.Contains(v, "buffer full: dropped the oldest 7 messages (kafka_buffer 5)") {
		t.Fatalf("ring buffer:\n%s", v)
	}
}

func TestKafkaExport(t *testing.T) {
	home := t.TempDir()
	m := kafkaModel(t, Options{HomeDir: home}, "events-stage", 120, 30)
	m = drive(t, m, keyMsg("enter"), keyMsg("o"), tea.KeyMsg{Type: tea.KeyRight}, tea.KeyMsg{Type: tea.KeyRight}, keyMsg("enter"))
	m = drive(t, m, append([]tea.Msg{keyMsg("/")}, typeKeys("paid")...)...)
	m = drive(t, m, keyMsg("enter"), keyMsg("e"))
	if v := view(m); !strings.Contains(v, "Export as JSON lines") || !strings.Contains(v, `4 messages matching "paid"`) ||
		!strings.Contains(v, "~/Downloads/events-stage-orders.events-20261130-182451.jsonl") {
		t.Fatalf("export prompt:\n%s", v)
	}
	m = drive(t, m, keyMsg("enter"))
	path := filepath.Join(home, "Downloads", "events-stage-orders.events-20261130-182451.jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("export: %v\n%s", err, view(m))
	}
	if n := bytes.Count(data, []byte("\n")); n != 4 || !bytes.Contains(data, []byte(`"headers":[{"key":"trace-id"`)) {
		t.Fatalf("exported %d lines:\n%s", n, data)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	if v := view(m); !strings.Contains(v, "exported 4 messages to ~/Downloads/") {
		t.Fatalf("status:\n%s", v)
	}
	// Never overwrites.
	m = drive(t, m, keyMsg("e"), keyMsg("enter"))
	if v := view(m); !strings.Contains(v, "already exists") {
		t.Fatalf("overwrite:\n%s", v)
	}
}

// TestKafkaExportCopy: ctrl+y in the export dialog copies the filtered
// buffer as JSON lines instead of writing a file.
func TestKafkaExportCopy(t *testing.T) {
	home := t.TempDir()
	var copied string
	m := kafkaModel(t, Options{HomeDir: home, Copy: func(s string) error { copied = s; return nil }}, "events-stage", 120, 30)
	m = drive(t, m, keyMsg("enter"), keyMsg("o"), tea.KeyMsg{Type: tea.KeyRight}, tea.KeyMsg{Type: tea.KeyRight}, keyMsg("enter"))
	m = drive(t, m, append([]tea.Msg{keyMsg("/")}, typeKeys("paid")...)...)
	m = drive(t, m, keyMsg("enter"), keyMsg("e"))
	if v := view(m); !strings.Contains(v, "enter export · ctrl+y copy · esc cancel") {
		t.Fatalf("export prompt:\n%s", v)
	}
	m = drive(t, m, tea.KeyMsg{Type: tea.KeyCtrlY})
	if n := strings.Count(copied, "\n"); n != 4 || !strings.Contains(copied, `"headers":[{"key":"trace-id"`) {
		t.Fatalf("copied %d lines:\n%s", n, copied)
	}
	if v := view(m); !strings.Contains(v, "copied 4 messages as JSON lines") || strings.Contains(v, "Export as JSON lines") {
		t.Fatalf("status:\n%s", v)
	}
	if _, err := os.Stat(filepath.Join(home, "Downloads")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a copy wrote to Downloads: %v", err)
	}
}

func TestKafkaProduce(t *testing.T) {
	kf := newKafkaFakes()
	m := kafkaModel(t, Options{OpenKafka: kf.open}, "events-stage", 120, 30)
	m = drive(t, m, keyMsg("p"))
	if v := view(m); !strings.Contains(v, "Produce to orders.events") {
		t.Fatalf("produce form:\n%s", v)
	}
	m = drive(t, m, paste("order-1"), keyMsg("tab"), paste("{\"a\": 1}"), keyMsg("tab"), paste("trace-id=9f2c\nsource=lode"), keyMsg("tab"), paste("2"))
	m = drive(t, m, tea.KeyMsg{Type: tea.KeyCtrlS})
	fk := kf.last(t, "events-stage")
	got := fk.Produced()
	if len(got) != 1 {
		t.Fatalf("produced %d records\n%s", len(got), view(m))
	}
	r := got[0]
	if r.Topic != "orders.events" || r.Partition != 2 || string(r.Key) != "order-1" || string(r.Value) != `{"a": 1}` ||
		len(r.Headers) != 2 || r.Headers[1].Key != "source" || string(r.Headers[1].Value) != "lode" {
		t.Fatalf("record = %+v", r)
	}
	if v := view(m); !strings.Contains(v, "sent to orders.events p2 @ 4") {
		t.Fatalf("result:\n%s", v)
	}
	// Bad input is refused in the form.
	m = drive(t, m, tea.KeyMsg{Type: tea.KeyShiftTab}, paste("\noops"), tea.KeyMsg{Type: tea.KeyCtrlS})
	if v := view(m); !strings.Contains(v, "headers line 3: want key=value") || len(fk.Produced()) != 1 {
		t.Fatalf("bad header:\n%s", v)
	}
	// Review finding: the side panel reloads after a send instead of
	// staying on "loading…".
	m = drive(t, m, keyMsg("esc"))
	if v := view(m); !strings.Contains(v, "partitions 3 · RF 3") || strings.Contains(v, "loading…") {
		t.Fatalf("side panel after produce:\n%s", v)
	}
	// p works from the Messages tab too.
	m = drive(t, m, keyMsg("enter"), keyMsg("p"))
	if v := view(m); !strings.Contains(v, "Produce to orders.events") {
		t.Fatalf("produce from Messages:\n%s", v)
	}
}

// topicMessages returns the messages≈ column of a topic's row.
func topicMessages(t *testing.T, m Model, topic string) string {
	t.Helper()
	for _, l := range strings.Split(view(m), "\n") {
		left := strings.Split(l, "│")
		if len(left) < 2 {
			continue
		}
		f := strings.Fields(strings.TrimPrefix(strings.TrimSpace(left[1]), "▸"))
		if len(f) >= 4 && f[0] == topic {
			return f[3]
		}
	}
	t.Fatalf("no row for %s:\n%s", topic, view(m))
	return ""
}

// M5 Part A: messages≈ follows a produce — from the Topics tab at once,
// from the Messages tab when Topics is shown again.
func TestKafkaTopicsRefreshAfterProduce(t *testing.T) {
	m := kafkaModel(t, Options{}, "events-stage", 120, 30)
	if got := topicMessages(t, m, "orders.events"); got != "12" {
		t.Fatalf("messages≈ = %s, want 12", got)
	}
	m = drive(t, m, keyMsg("p"), paste("x"), tea.KeyMsg{Type: tea.KeyCtrlS}, keyMsg("esc"))
	if got := topicMessages(t, m, "orders.events"); got != "13" {
		t.Fatalf("after produce from Topics: messages≈ = %s, want 13", got)
	}
	m = drive(t, m, keyMsg("enter"), keyMsg("p"), keyMsg("tab"), paste("y"), tea.KeyMsg{Type: tea.KeyCtrlS}, keyMsg("esc"))
	m = drive(t, m, keyMsg("1"))
	if got := topicMessages(t, m, "orders.events"); got != "14" {
		t.Fatalf("after produce from Messages: messages≈ = %s, want 14", got)
	}
}

// M7 follow-up: a produce from Messages that finishes after the user
// switched to Topics reloads messages≈ (and the side panel) at once.
func TestKafkaProduceFinishesOnTopics(t *testing.T) {
	m := kafkaModel(t, Options{}, "events-stage", 120, 30)
	m = drive(t, m, keyMsg("enter"), keyMsg("p"), keyMsg("tab"), paste("late"))
	nm, send := m.Update(tea.KeyMsg{Type: tea.KeyCtrlS}) // the send is still running…
	m = nm.(Model)
	m = drive(t, m, keyMsg("esc"), keyMsg("1")) // …while the user shows Topics
	if got := topicMessages(t, m, "orders.events"); got != "12" {
		t.Fatalf("before the send finished: messages≈ = %s", got)
	}
	for _, msg := range runCmd(send) {
		m = apply(t, m, msg, 0)
	}
	if got := topicMessages(t, m, "orders.events"); got != "13" {
		t.Fatalf("after the send finished on Topics: messages≈ = %s, want 13\n%s", got, view(m))
	}
	if v := view(m); !strings.Contains(v, "partitions 3 · RF 3") || strings.Contains(v, "loading…") {
		t.Fatalf("side panel after the send:\n%s", v)
	}
}

// M7 follow-up: t in the Messages tab picks a topic from the Topics tab's
// list.
func TestKafkaTopicPicker(t *testing.T) {
	m := kafkaModel(t, Options{}, "events-stage", 120, 30)
	m = drive(t, m, keyMsg("2"))
	if v := view(m); !strings.Contains(v, "t chooses one") || !strings.Contains(v, "t topic") {
		t.Fatalf("no topic:\n%s", v)
	}
	m = drive(t, m, keyMsg("t"))
	if v := view(m); !strings.Contains(v, "choose a topic · 4") || !strings.Contains(v, "enter read") {
		t.Fatalf("picker:\n%s", v)
	}
	m = drive(t, m, keyMsg("?"))
	if v := view(m); !strings.Contains(v, "CHOOSE A TOPIC") || !strings.Contains(v, "reload the topics") {
		t.Fatalf("help:\n%s", v)
	}
	m = drive(t, m, keyMsg("esc"), keyMsg("j"), keyMsg("enter"))
	if v := view(m); !strings.Contains(v, "payments.events · from: newest · following ●") {
		t.Fatalf("chosen:\n%s", v)
	}
}

func TestKafkaTopicPickerGolden(t *testing.T) {
	tm := openKafkaGolden(t, Options{}, "events-stage", "under-replicated")
	sendKeys(tm, "enter")
	waitFor(t, tm, "following ●")
	sendKeys(tm, "t")
	waitFor(t, tm, "choose a topic · 4")
	sendKeys(tm, "j")
	waitFor(t, tm, "enter reads it")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

// SPEC §7.1: no produce on read-only connections, and no hint for it.
func TestKafkaReadOnlyRefusesProduce(t *testing.T) {
	kf := newKafkaFakes()
	m := kafkaModel(t, Options{Config: prodKafka(t, ""), OpenKafka: kf.open}, "events-prod", 120, 30)
	if v := view(m); strings.Contains(v, "p produce") || !strings.Contains(v, "READ-ONLY") {
		t.Fatalf("hints:\n%s", v)
	}
	m = drive(t, m, keyMsg("p"))
	if v := view(m); !strings.Contains(v, "read-only connection: producing is disabled") || strings.Contains(v, "Produce to") {
		t.Fatalf("refusal:\n%s", v)
	}
	m = drive(t, m, keyMsg("enter"), keyMsg("p"))
	if v := view(m); !strings.Contains(v, "producing is disabled") || strings.Contains(v, "p produce") {
		t.Fatalf("messages refusal:\n%s", v)
	}
	m = drive(t, m, keyMsg("?"))
	if v := view(m); strings.Contains(v, "produce a message") {
		t.Fatalf("help lists produce:\n%s", v)
	}
	if len(kf.last(t, "events-prod").Produced()) != 0 {
		t.Fatal("a record was produced")
	}
}

// Leaving the tab stops the consumer; coming back resumes it.
func TestKafkaLeavingStopsConsumer(t *testing.T) {
	kf := newKafkaFakes()
	m := kafkaModel(t, Options{OpenKafka: kf.open}, "events-stage", 120, 30)
	m = drive(t, m, keyMsg("enter"))
	fk := kf.last(t, "events-stage")
	waitConsumers := func(n int) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for fk.Consumers() != n && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if fk.Consumers() != n {
			t.Fatalf("%d consumers running, want %d", fk.Consumers(), n)
		}
	}
	waitConsumers(1)
	m = drive(t, m, keyMsg("1"))
	waitConsumers(0)
	m = drive(t, m, keyMsg("2"))
	waitConsumers(1)
	m = drive(t, m, keyMsg("h"))
	waitConsumers(0)
	_ = m
}

func fmtSize(w, h int, name string) string { return fmt.Sprintf("%dx%d %s", w, h, name) }

// TestKafkaViewFitsTerminal extends TestViewFitsTerminal to the Kafka
// workspace.
func TestKafkaViewFitsTerminal(t *testing.T) {
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(termenv.Ascii) })
	for _, sz := range [][2]int{{80, 24}, {99, 30}, {120, 30}, {200, 50}, {60, 10}} {
		w, h := sz[0], sz[1]
		check := func(name string, m Model) Model {
			t.Helper()
			checkFits(t, fmtSize(w, h, name), m, w, h)
			return m
		}
		m := kafkaModel(t, Options{}, "events-stage", w, h)
		check("topics", m)
		check("topics+help", drive(t, m, keyMsg("?")))
		check("topics+internal", drive(t, m, keyMsg("a")))
		check("produce", drive(t, m, keyMsg("p"), paste(strings.Repeat("long value ", 40)), keyMsg("tab"), paste("a\nb\nc\nd\ne\nf\ng\nh")))
		m = kafkaModel(t, Options{}, "events-stage", w, h)
		m = check("messages", drive(t, m, keyMsg("enter")))
		m = check("messages+oldest", drive(t, m, keyMsg("o"), tea.KeyMsg{Type: tea.KeyRight}, tea.KeyMsg{Type: tea.KeyRight}, keyMsg("enter")))
		check("messages+help", drive(t, m, keyMsg("?")))
		check("picker", drive(t, m, keyMsg("o")))
		check("partition", drive(t, m, keyMsg("P")))
		check("export", drive(t, m, keyMsg("e")))
		check("message", drive(t, m, keyMsg("enter")))
		check("message+help", drive(t, m, keyMsg("enter"), keyMsg("?")))
		check("filter", drive(t, m, keyMsg("/"), keyMsg("x")))
		check("paused", drive(t, m, keyMsg(" ")))
		tp := check("topic picker", drive(t, m, keyMsg("t")))
		check("topic picker+help", drive(t, tp, keyMsg("?")))
		check("topic picker+filter", drive(t, tp, keyMsg("/"), keyMsg("u")))
		check("groups", drive(t, m, keyMsg("3")))
		ro := kafkaModel(t, Options{Config: prodKafka(t, "")}, "events-prod", w, h)
		check("read-only", drive(t, ro, keyMsg("p")))
		check("groups read-only", drive(t, ro, keyMsg("3"), keyMsg("o")))

		// M5: the Groups tab, details and every reset wizard step.
		gm := drive(t, kafkaModel(t, Options{Config: slowRefresh(t, nil)}, "events-stage", w, h), keyMsg("3"))
		check("groups", gm)
		check("groups+help", drive(t, gm, keyMsg("?")))
		gm = check("groups+idle", drive(t, gm, keyMsg("a")))
		gm = check("group stable", drive(t, gm, keyMsg("j")))
		gm = check("group details", drive(t, gm, keyMsg("enter")))
		check("details+help", drive(t, gm, keyMsg("?")))
		check("not-empty refusal", drive(t, gm, keyMsg("o")))
		gm = drive(t, gm, keyMsg("esc"), keyMsg("k"))
		gm = check("reset scope", drive(t, gm, keyMsg("o")))
		check("reset+help", drive(t, gm, keyMsg("?")))
		gm = check("reset target", drive(t, gm, tea.KeyMsg{Type: tea.KeyRight}, keyMsg("enter")))
		gm = check("dry run", drive(t, gm, keyMsg("enter")))
		check("dry run+help", drive(t, gm, keyMsg("?")))
		gm = check("confirm", drive(t, gm, keyMsg("enter")))
		check("done", drive(t, gm, paste("old-reporting"), keyMsg("enter")))
	}
}
