package redis

import (
	"context"
	"errors"
	"fmt"
	"net"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	goredis "github.com/redis/go-redis/v9"

	"github.com/aurelius15/lode/internal/config"
)

// recorder is a go-redis hook that records every command sent.
type recorder struct {
	mu   sync.Mutex
	cmds []string
}

func (r *recorder) DialHook(next goredis.DialHook) goredis.DialHook { return next }

func (r *recorder) ProcessHook(next goredis.ProcessHook) goredis.ProcessHook {
	return func(ctx context.Context, cmd goredis.Cmder) error {
		r.add(cmd)
		return next(ctx, cmd)
	}
}

func (r *recorder) ProcessPipelineHook(next goredis.ProcessPipelineHook) goredis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []goredis.Cmder) error {
		for _, c := range cmds {
			r.add(c)
		}
		return next(ctx, cmds)
	}
}

func (r *recorder) add(c goredis.Cmder) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cmds = append(r.cmds, strings.ToLower(fmt.Sprint(c.Args()...)))
}

func (r *recorder) names() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, c := range r.cmds {
		name, _, _ := strings.Cut(c, " ")
		out = append(out, name)
	}
	return out
}

// newMini starts miniredis and opens a client on it; rec records the
// commands the client sends.
func newMini(t *testing.T, readOnly bool) (*miniredis.Miniredis, *Client, *recorder) {
	t.Helper()
	s := miniredis.RunT(t)
	c := &config.Connection{Name: "r", Type: config.TypeRedis, URL: "redis://" + s.Addr() + "/0", Valid: true}
	cl, err := Open(c, Options{Timeout: 2 * time.Second, ReadOnly: readOnly})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cl.Close() })
	rec := &recorder{}
	cl.client().AddHook(rec)
	return s, cl, rec
}

// seedTypes writes one key of every type.
func seedTypes(t *testing.T, s *miniredis.Miniredis) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.Set("user:1:cart", `{"items":[1,2]}`))
	must(s.Set("bin", "\x00\x01\xff"))
	for i := range 150 {
		s.HSet("user:1:session", fmt.Sprintf("f%03d", i), fmt.Sprint(i))
	}
	for i := range 250 {
		_, err := s.Push("queue", fmt.Sprintf("job-%d", i))
		must(err)
	}
	for i := range 120 {
		_, err := s.SetAdd("tags", fmt.Sprintf("t%d", i))
		must(err)
	}
	for i := range 130 {
		_, err := s.ZAdd("feed", float64(i)/2, fmt.Sprintf("m%03d", i))
		must(err)
	}
	for i := range 70 {
		_, err := s.XAdd("events", fmt.Sprintf("%d-0", i+1), []string{"n", fmt.Sprint(i), "kind", "order"})
		must(err)
	}
	s.SetTTL("user:1:cart", 23*time.Minute)
	c := goredis.NewClient(&goredis.Options{Addr: s.Addr()})
	defer c.Close()
	must(c.XGroupCreate(context.Background(), "events", "workers", "10-0").Err())
}

func TestScanPagingAndMatch(t *testing.T) {
	s, cl, rec := newMini(t, false)
	for i := range 1234 {
		must(t, s.Set(fmt.Sprintf("user:%d", i), "x"))
	}
	for i := range 10 {
		must(t, s.Set(fmt.Sprintf("order:%d", i), "x"))
	}
	scan := func(match string) (map[string]bool, int) {
		t.Helper()
		var cur ScanCursor
		seen := map[string]bool{}
		steps := 0
		for !cur.Done() {
			keys, next, err := cl.Scan(context.Background(), cur, match, 500)
			if err != nil {
				t.Fatal(err)
			}
			for _, k := range keys {
				seen[k] = true
			}
			cur = next
			steps++
		}
		return seen, steps
	}
	// miniredis answers SCAN in one step; multi-step paging and the
	// cluster merge are covered by the integration tests.
	if seen, steps := scan(""); len(seen) != 1244 || steps < 1 {
		t.Fatalf("scanned %d keys in %d steps", len(seen), steps)
	}
	seen, _ := scan("user:*")
	if len(seen) != 1234 {
		t.Fatalf("matched %d keys", len(seen))
	}
	for k := range seen {
		if !strings.HasPrefix(k, "user:") {
			t.Fatalf("MATCH not applied: %q", k)
		}
	}
	if slices.Contains(rec.names(), "keys") {
		t.Fatal("Scan sent KEYS")
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Acceptance (SPEC §11): browsing never issues KEYS.
func TestBrowsingNeverSendsKEYS(t *testing.T) {
	s, cl, rec := newMini(t, false)
	seedTypes(t, s)
	ctx := context.Background()
	keys, _, err := cl.Scan(ctx, ScanCursor{}, "*", 500)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cl.Meta(ctx, keys); err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		page := ValuePage{}
		for i := 0; !page.Done && i < 10; i++ {
			if _, page, err = cl.Value(ctx, k, page); err != nil {
				t.Fatalf("%s: %v", k, err)
			}
		}
	}
	for _, name := range rec.names() {
		if name == "keys" {
			t.Fatalf("KEYS was sent: %v", rec.names())
		}
	}
}

func TestMeta(t *testing.T) {
	s, cl, _ := newMini(t, false)
	seedTypes(t, s)
	ms, err := cl.Meta(context.Background(), []string{"user:1:cart", "user:1:session", "gone"})
	if err != nil {
		t.Fatal(err)
	}
	if ms[0].Type != TypeString || ms[0].TTL != 23*time.Minute {
		t.Errorf("cart: %+v", ms[0])
	}
	if ms[1].Type != TypeHash || ms[1].TTL != NoTTL {
		t.Errorf("session: %+v", ms[1])
	}
	if !ms[2].Gone() {
		t.Errorf("missing key: %+v", ms[2])
	}
	// miniredis rejects MEMORY USAGE … SAMPLES: the size is unknown, not
	// an error.
	for _, m := range ms {
		if m.Err != nil {
			t.Errorf("%s: %v", m.Key, m.Err)
		}
	}
}

func readAll(t *testing.T, cl *Client, key string) (Value, []Item, int) {
	t.Helper()
	ctx := context.Background()
	var (
		first Value
		items []Item
		page  ValuePage
		pages int
	)
	for !page.Done {
		v, next, err := cl.Value(ctx, key, page)
		if err != nil {
			t.Fatalf("%s page %d: %v", key, pages, err)
		}
		if pages == 0 {
			first = v
		}
		items = append(items, v.Items...)
		page = next
		pages++
		if pages > 100 {
			t.Fatal("paging does not end")
		}
	}
	return first, items, pages
}

func TestValuePerType(t *testing.T) {
	s, cl, _ := newMini(t, false)
	seedTypes(t, s)

	v, _, _ := readAll(t, cl, "user:1:cart")
	if v.Type != TypeString || string(v.Bytes) != `{"items":[1,2]}` || v.Total != 15 || v.Truncated {
		t.Errorf("string: %+v", v)
	}
	v, _, _ = readAll(t, cl, "bin")
	if string(v.Bytes) != "\x00\x01\xff" {
		t.Errorf("binary: %q", v.Bytes)
	}

	v, items, _ := readAll(t, cl, "user:1:session")
	if v.Type != TypeHash || v.Total != 150 || len(items) != 150 {
		t.Errorf("hash: total %d, %d items", v.Total, len(items))
	}

	v, items, pages := readAll(t, cl, "queue")
	if v.Total != 250 || len(items) != 250 || pages != 3 || items[249].Index != 249 || string(items[100].Value) != "job-100" {
		t.Errorf("list: total %d, %d items, %d pages", v.Total, len(items), pages)
	}
	if len(v.Items) != DefaultPage {
		t.Errorf("first list page has %d items", len(v.Items))
	}

	v, items, _ = readAll(t, cl, "tags")
	if v.Type != TypeSet || v.Total != 120 || len(uniqueFields(items)) != 120 {
		t.Errorf("set: total %d, %d items", v.Total, len(items))
	}

	v, items, pages = readAll(t, cl, "feed")
	if v.Type != TypeZSet || v.Total != 130 || len(items) != 130 || pages != 2 || items[3].Score != 1.5 || items[3].Field != "m003" {
		t.Errorf("zset: total %d, %d items, %d pages, %+v", v.Total, len(items), pages, items[3])
	}

	page := ValuePage{Count: StreamPreview}
	v, next, err := cl.Value(context.Background(), "events", page)
	if err != nil {
		t.Fatal(err)
	}
	if v.Type != TypeStream || v.Total != 70 || len(v.Items) != 50 || v.Items[0].Field != "70-0" || next.Done {
		t.Fatalf("stream: %+v next %+v", v, next)
	}
	if got := v.Items[0].Entry; !slices.Equal(got, []string{"n", "69", "kind", "order"}) {
		t.Errorf("entry fields lost their order: %v", got)
	}
	if len(v.Groups) != 1 || v.Groups[0].Name != "workers" {
		t.Errorf("groups: %+v (%v)", v.Groups, v.GroupsErr)
	}
	v2, next, err := cl.Value(context.Background(), "events", next)
	if err != nil || len(v2.Items) != 20 || v2.Items[0].Field != "20-0" || !next.Done {
		t.Errorf("stream page 2: %d items, %+v, %v", len(v2.Items), next, err)
	}

	if _, _, err := cl.Value(context.Background(), "nope", ValuePage{}); !errors.Is(err, ErrNoKey) {
		t.Errorf("missing key: %v", err)
	}
}

func uniqueFields(items []Item) map[string]bool {
	m := map[string]bool{}
	for _, it := range items {
		m[it.Field] = true
	}
	return m
}

func TestSetTTLAndDelete(t *testing.T) {
	s, cl, _ := newMini(t, false)
	must(t, s.Set("k", "v"))
	ctx := context.Background()
	must(t, cl.SetTTL(ctx, "k", 90*time.Second))
	if got := s.TTL("k"); got != 90*time.Second {
		t.Fatalf("ttl = %v", got)
	}
	must(t, cl.SetTTL(ctx, "k", 0))
	if got := s.TTL("k"); got != 0 {
		t.Fatalf("persist left ttl %v", got)
	}
	must(t, cl.SetTTL(ctx, "k", 0)) // no TTL: still fine
	if err := cl.SetTTL(ctx, "nope", time.Minute); !errors.Is(err, ErrNoKey) {
		t.Fatalf("missing key: %v", err)
	}
	must(t, cl.Delete(ctx, "k"))
	if s.Exists("k") {
		t.Fatal("not deleted")
	}
	if err := cl.Delete(ctx, "k"); !errors.Is(err, ErrNoKey) {
		t.Fatalf("second delete: %v", err)
	}
}

func TestWritesRefusedOnReadOnly(t *testing.T) {
	s, cl, rec := newMini(t, true)
	must(t, s.Set("k", "v"))
	ctx := context.Background()
	if err := cl.SetTTL(ctx, "k", time.Minute); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("SetTTL: %v", err)
	}
	if err := cl.Delete(ctx, "k"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("Delete: %v", err)
	}
	for _, args := range [][]string{{"SET", "k", "x"}, {"DEL", "k"}, {"FLUSHDB"}, {"eval", "return 1", "0"}} {
		if _, err := cl.Exec(ctx, args); !errors.Is(err, ErrReadOnly) {
			t.Errorf("%v: %v", args, err)
		}
	}
	for _, name := range rec.names() {
		switch name {
		case "set", "del", "flushdb", "eval", "pexpire", "persist", "unlink":
			t.Errorf("%s reached the server", name)
		}
	}
	if !s.Exists("k") || s.TTL("k") != 0 {
		t.Fatal("the key changed")
	}
	r, err := cl.Exec(ctx, []string{"GET", "k"})
	if err != nil || r.Kind != ReplyString || r.Str != "v" {
		t.Fatalf("GET on read-only: %+v %v", r, err)
	}
}

func TestSelectDB(t *testing.T) {
	s, cl, _ := newMini(t, false)
	ctx := context.Background()
	must(t, cl.SelectDB(ctx, 3))
	if cl.DB() != 3 {
		t.Fatalf("db = %d", cl.DB())
	}
	if _, err := cl.Exec(ctx, []string{"SET", "k", "v"}); err != nil {
		t.Fatal(err)
	}
	s.Select(3)
	if !s.Exists("k") {
		t.Fatal("not written to DB 3")
	}
	r, err := cl.Exec(ctx, []string{"select", "0"})
	if err != nil || r.Kind != ReplyStatus || cl.DB() != 0 {
		t.Fatalf("SELECT 0: %+v %v db %d", r, err, cl.DB())
	}
}

func TestParseTTL(t *testing.T) {
	ok := map[string]time.Duration{
		"30": 30 * time.Second, "0": 0, "15m": 15 * time.Minute, "1d": 24 * time.Hour,
		"1d12h": 36 * time.Hour, " 2H ": 2 * time.Hour, "500ms": 500 * time.Millisecond,
	}
	for in, want := range ok {
		if got, err := ParseTTL(in); err != nil || got != want {
			t.Errorf("ParseTTL(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "-5", "abc", "1x", "-1d"} {
		if _, err := ParseTTL(in); err == nil {
			t.Errorf("ParseTTL(%q) accepted", in)
		}
	}
}

// Goroutines started by Subscribe end when its context does.
func TestSubscribeStopsCleanly(t *testing.T) {
	s, cl, _ := newMini(t, false)
	ctx := context.Background()
	if err := cl.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	before := runtime.NumGoroutine()
	for range 3 {
		sctx, cancel := context.WithCancel(ctx)
		ch, err := cl.Subscribe(sctx, SubChannels, []string{"news"})
		if err != nil {
			t.Fatal(err)
		}
		s.Publish("news", "hello")
		select {
		case m := <-ch:
			if m.Channel != "news" || string(m.Payload) != "hello" {
				t.Fatalf("message %+v", m)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("no message")
		}
		cancel()
		for range ch {
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > before {
		t.Fatalf("%d goroutines left behind", n-before)
	}

	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ch, err := cl.Subscribe(pctx, SubPatterns, []string{"user:*"})
	if err != nil {
		t.Fatal(err)
	}
	s.Publish("user:1", "x")
	m := <-ch
	if m.Pattern != "user:*" || m.Channel != "user:1" {
		t.Fatalf("pattern message %+v", m)
	}
}

func TestOpenTimeoutDefault(t *testing.T) {
	ln, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	c := &config.Connection{Name: "r", Type: config.TypeRedis, URL: "redis://" + ln.Addr().String(), Valid: true}
	cl, err := Open(c, Options{Timeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	start := time.Now()
	if err := cl.Ping(context.Background()); err == nil {
		t.Fatal("ping on a silent server succeeded")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("ping took %v", time.Since(start))
	}
}
