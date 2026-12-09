package tui

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/exp/golden"
	"github.com/charmbracelet/x/exp/teatest"
	"github.com/muesli/termenv"
	goredis "github.com/redis/go-redis/v9"

	"github.com/aurelius15/lode/internal/backend/redis"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/tui/redisws"
)

func init() {
	// Synchronous tests: no debounce, subscriptions hand over what is
	// there.
	redisws.DetailDelay = 0
	redisws.MetaDelay = 0
	redisws.KeyCompleteDelay = 0
	redisws.BatchWindow = 0
}

// seedRedis writes one or more keys of every type, deterministically.
func seedRedis(t *testing.T, s *miniredis.Miniredis) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.Set("bin:blob", "\x00\x01\x02binary\xff"))
	must(s.Set("config:flags", "feature=on\nbeta=off"))
	for i := range 60 {
		_, err := s.XAdd("events:orders", fmt.Sprintf("1764525482000-%d", i), []string{"type", "paid", "order", strconv.Itoa(88000 + i)})
		must(err)
	}
	for i := range 250 {
		_, err := s.Push("queue:jobs", fmt.Sprintf(`{"job":%d}`, i))
		must(err)
	}
	for _, m := range []string{"go", "redis", "kafka", "postgres", "mysql", "valkey"} {
		_, err := s.SetAdd("tags:popular", m)
		must(err)
	}
	must(s.Set("user:1:cart", `{"items":[{"sku":"sku-1","qty":2}],"total":59.9}`))
	for i := range 30 {
		_, err := s.ZAdd("user:1:feed", float64(i)*1.5, fmt.Sprintf("post:%03d", i))
		must(err)
	}
	s.HSet("user:1:session", "user_id", "1", "created", "2026-11-30T17:58:02Z", "device", "ios", "ip", "10.0.4.17")
	s.SetTTL("user:1:session", 23*time.Minute)
	must(s.Set("user:2:cart", `{"items":[]}`))
	s.HSet("user:2:session", "user_id", "2", "device", "android")
	s.SetTTL("user:2:session", 2*time.Hour)
	s.HSet("user:3:session", "user_id", "3")
	must(s.Set("views", "1024"))
	s.Select(3)
	must(s.Set("db3:only", "here"))
	s.Select(0)
	// A consumer group with pending entries.
	c := goredis.NewClient(&goredis.Options{Addr: s.Addr()})
	defer c.Close()
	ctx := context.Background()
	must(c.XGroupCreate(ctx, "events:orders", "billing", "1764525482000-39").Err())
	must(c.XReadGroup(ctx, &goredis.XReadGroupArgs{Group: "billing", Consumer: "worker-1", Streams: []string{"events:orders", ">"}, Count: 5}).Err())
}

// sized fills MEMORY USAGE, which miniredis does not answer with
// SAMPLES, so the size column is deterministic.
type sized struct{ redis.Redis }

func (s sized) Meta(ctx context.Context, keys []string) ([]redis.KeyMeta, error) {
	ms, err := s.Redis.Meta(ctx, keys)
	for i := range ms {
		if ms[i].Size < 0 && !ms[i].Gone() {
			ms[i].Size = int64(48 + 24*len(ms[i].Key))
		}
	}
	return ms, err
}

// miniOpener opens the real backend on miniredis, standalone whatever the
// connection's mode, keeping its read-only flag.
func miniOpener(s *miniredis.Miniredis) redisws.OpenFunc {
	return func(_ context.Context, c config.Connection, timeout time.Duration) (redis.Redis, error) {
		ro := c.IsReadOnly()
		c.Mode = ""
		c.URL = "redis://" + s.Addr() + "/" + strconv.Itoa(c.RedisDB())
		cl, err := redis.Open(&c, redis.Options{Timeout: timeout, ReadOnly: ro})
		if err != nil {
			return nil, err
		}
		return sized{cl}, nil
	}
}

func newMiniRedis(t *testing.T) *miniredis.Miniredis {
	t.Helper()
	s := miniredis.RunT(t)
	seedRedis(t, s)
	return s
}

// prodRedis is a config with a standalone prod Redis connection;
// readonly: false when rw.
func prodRedis(t *testing.T, rw bool) *config.Config {
	t.Helper()
	extra := ""
	if rw {
		extra = "    readonly: false\n"
	}
	cfg := config.Parse("c.yaml", []byte(`connections:
  - name: cache-prod
    type: redis
    url: redis://localhost:6390/0
    env: prod
`+extra))
	for _, p := range cfg.Problems {
		if p.Severity == config.SeverityError {
			t.Fatalf("config: %s", p)
		}
	}
	return cfg
}

// --- golden tests (teatest, 120x30, dark theme) ---

func openRedisGolden(t *testing.T, opts Options, name string) *teatest.TestModel {
	t.Helper()
	opts.HomeDir, opts.Now = fakeHome, fixedNow
	if opts.OpenRedis == nil {
		opts.OpenRedis = miniOpener(newMiniRedis(t))
	}
	tm := newTestModel(t, opts)
	waitFor(t, tm, "checked")
	tm.Send(keyMsg("/"))
	for _, m := range typeKeys(name) {
		tm.Send(m)
	}
	sendKeys(tm, "enter", "enter")
	waitFor(t, tm, "· complete")
	return tm
}

func TestRedisKeysGolden(t *testing.T) {
	tm := openRedisGolden(t, Options{}, "redis-local")
	sendKeys(tm, "j", "j", "j", "j", "j", "j", "j")
	waitForAll(t, tm, "10.0.4.17", "mem")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestRedisStringGolden(t *testing.T) {
	tm := openRedisGolden(t, Options{}, "redis-local")
	sendKeys(tm, "j", "j", "j", "j", "j")
	waitForAll(t, tm, `"sku": "sku-1"`, "mem")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestRedisTreeGolden(t *testing.T) {
	tm := openRedisGolden(t, Options{}, "redis-local")
	sendKeys(tm, "j", "j")
	waitFor(t, tm, "GROUPS")
	sendKeys(tm, "t")
	waitForAll(t, tm, "· tree", "− events:", "billing")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestRedisValueViewGolden(t *testing.T) {
	tm := openRedisGolden(t, Options{}, "redis-local")
	sendKeys(tm, "j", "j", "j")
	waitFor(t, tm, "enter shows all")
	sendKeys(tm, "enter")
	waitFor(t, tm, "100 of 250 loaded")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

// consoleRun types a command, runs it and waits for want.
func consoleRun(t *testing.T, tm *teatest.TestModel, cmd, want string) {
	t.Helper()
	tm.Send(paste(cmd))
	sendKeys(tm, "enter")
	waitFor(t, tm, want)
}

func TestRedisConsoleGolden(t *testing.T) {
	tm := openRedisGolden(t, Options{}, "redis-local")
	sendKeys(tm, "2")
	waitFor(t, tm, "console · db0")
	consoleRun(t, tm, "HGETALL user:1:session", `"10.0.4.17"`)
	consoleRun(t, tm, "TTL user:1:session", "(integer) 1380")
	consoleRun(t, tm, "ZRANGE user:1:feed 0 1 WITHSCORES", "(double) 1.5")
	consoleRun(t, tm, "GET nope", "(nil)")
	consoleRun(t, tm, "KEYS *", "Keys tab")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestRedisReadOnlyGolden(t *testing.T) {
	tm := openRedisGolden(t, Options{Config: prodRedis(t, false)}, "cache-prod")
	sendKeys(tm, "2")
	waitFor(t, tm, "read-only")
	consoleRun(t, tm, "SET user:1:cart x", "refused")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

func TestRedisTypedConfirmGolden(t *testing.T) {
	tm := openRedisGolden(t, Options{Config: prodRedis(t, true)}, "cache-prod")
	sendKeys(tm, "2")
	waitFor(t, tm, "console · db0")
	consoleRun(t, tm, "FLUSHDB", "type cache-prod to run")
	_, view := finalView(t, tm)
	golden.RequireEqual(t, []byte(view))
}

// --- behaviour (synchronous) ---

func redisModel(t *testing.T, opts Options, name string, w, h int) Model {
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

func requireView(t *testing.T, m Model, wants ...string) {
	t.Helper()
	v := view(m)
	for _, w := range wants {
		if !strings.Contains(v, w) {
			t.Fatalf("view lacks %q:\n%s", w, v)
		}
	}
}

func TestRedisKeysSidePanelPerType(t *testing.T) {
	m := redisModel(t, Options{}, "redis-local", 140, 40)
	requireView(t, m, "keys · match * · 12 scanned", "db0", "bin:blob")
	cases := []struct {
		down  int
		wants []string
	}{
		{0, []string{"string · 10 B · binary", "00000000  00 01 02 62"}},
		{1, []string{"string · 19 B · text", "feature=on", "beta=off"}},
		{2, []string{"stream · 60 entries", "GROUPS", "ENTRIES (newest first)", "1764525482000-59  type=paid order=88059"}},
		{3, []string{"list · 250 elements", `0  {"job":0}`, "more lines · enter shows all"}},
		{4, []string{"set · 6 members", "valkey"}},
		{5, []string{"string · 48 B · json", `"total": 59.9`}},
		{6, []string{"zset · 30 members", "score  member", "1.5  post:001"}},
		{7, []string{"hash · 4 fields · TTL 23m", "device   ios"}},
	}
	for _, c := range cases {
		// Model shares its workspaces: move one row per case.
		if c.down > 0 {
			m = drive(t, m, keyMsg("j"))
		}
		requireView(t, m, c.wants...)
	}
}

// pagedRedis pages SCAN over a fixed key list (miniredis answers SCAN in
// one step) and records the patterns asked for.
type pagedRedis struct {
	redis.Redis
	keys     []string
	patterns *[]string
	calls    *int
}

func (p pagedRedis) Scan(_ context.Context, cur redis.ScanCursor, match string, count int) ([]string, redis.ScanCursor, error) {
	*p.patterns = append(*p.patterns, match)
	*p.calls++
	var matched []string
	for _, k := range p.keys {
		if match == "*" || strings.HasPrefix(k, strings.TrimSuffix(match, "*")) {
			matched = append(matched, k)
		}
	}
	from := int(cur.Position(""))
	to := min(from+count, len(matched))
	next := uint64(to)
	if to >= len(matched) {
		next = 0
	}
	return matched[from:to], cur.Advance("", next), nil
}

func TestRedisKeysPagingAndCap(t *testing.T) {
	s := newMiniRedis(t)
	var keys []string
	for i := range 2600 {
		keys = append(keys, fmt.Sprintf("k:%05d", i))
	}
	var patterns []string
	calls := 0
	open := func(ctx context.Context, c config.Connection, timeout time.Duration) (redis.Redis, error) {
		b, err := miniOpener(s)(ctx, c, timeout)
		if err != nil {
			return nil, err
		}
		return pagedRedis{Redis: b, keys: keys, patterns: &patterns, calls: &calls}, nil
	}
	cfg := config.Parse("c.yaml", []byte("defaults:\n  redis_scan_limit: 1000\nconnections:\n  - {name: redis-local, type: redis, url: 'redis://localhost:6379/0'}\n"))
	m := redisModel(t, Options{Config: cfg, OpenRedis: open}, "redis-local", 120, 30)
	requireView(t, m, "keys · match * · 500 scanned · more")
	if calls != 1 {
		t.Fatalf("first page took %d SCAN calls", calls)
	}
	// Scrolling to the end loads the next page, up to the limit.
	m = drive(t, m, keyMsg("G"))
	m = drive(t, m, keyMsg("G"))
	requireView(t, m, "1,000 scanned · limit", "m scan more")
	if st, _ := m.Workspace("redis-local").Tab(0).Status(); !strings.Contains(st, "m scans more") {
		t.Fatalf("status at the cap: %q", st)
	}
	m = drive(t, m, keyMsg("G"))
	requireView(t, m, "1,000 scanned · limit")
	// m raises the limit.
	m = drive(t, m, keyMsg("m"), keyMsg("G"), keyMsg("G"))
	requireView(t, m, "2,000 scanned · limit")
	// / sets the server-side MATCH pattern.
	m = drive(t, m, keyMsg("/"))
	m = drive(t, m, typeKeys("k:001*")...)
	m = drive(t, m, keyMsg("enter"))
	requireView(t, m, "keys · match k:001* · 100 scanned", "k:00100")
	if last := patterns[len(patterns)-1]; last != "k:001*" {
		t.Fatalf("pattern sent: %q", last)
	}
	// esc on the pattern scans everything again.
	m = drive(t, m, keyMsg("esc"))
	requireView(t, m, "keys · match * · 500 scanned")
}

func TestRedisTreeView(t *testing.T) {
	m := redisModel(t, Options{}, "redis-local", 120, 30)
	m = drive(t, m, keyMsg("t"))
	requireView(t, m, "+ user:  (6)", "+ queue:  (1)", "views")
	m = drive(t, m, keyMsg("G"), keyMsg("k"), keyMsg("enter"))
	requireView(t, m, "− user:  (6)", "+ 1:  (3)", "+ 2:  (2)")
	m = drive(t, m, keyMsg("j"), tea.KeyMsg{Type: tea.KeyRight})
	requireView(t, m, "− 1:  (3)", "      cart", "      session")
	m = drive(t, m, keyMsg("j"), tea.KeyMsg{Type: tea.KeyLeft})
	requireView(t, m, "+ 1:  (3)")
	m = drive(t, m, keyMsg("t"))
	requireView(t, m, "user:1:cart", "keys · match * · 12 scanned")
}

func TestRedisTTLDeleteAndDB(t *testing.T) {
	s := newMiniRedis(t)
	m := redisModel(t, Options{OpenRedis: miniOpener(s)}, "redis-local", 120, 30)
	m = drive(t, m, keyMsg("j"))
	requireView(t, m, "config:flags", "T TTL", "x delete")
	m = drive(t, m, keyMsg("T"))
	requireView(t, m, "TTL of config:flags")
	m = drive(t, m, paste("90s"), keyMsg("enter"))
	if got := s.TTL("config:flags"); got != 90*time.Second {
		t.Fatalf("TTL = %v", got)
	}
	requireView(t, m, "TTL of config:flags set to 1m", "1m")
	m = drive(t, m, keyMsg("T"), tea.KeyMsg{Type: tea.KeyCtrlU}, paste("0"), keyMsg("enter"))
	if got := s.TTL("config:flags"); got != 0 {
		t.Fatalf("TTL after 0 = %v", got)
	}
	m = drive(t, m, keyMsg("x"))
	requireView(t, m, "Delete config:flags?")
	m = drive(t, m, keyMsg("y"))
	if s.Exists("config:flags") {
		t.Fatal("not deleted")
	}
	requireView(t, m, "deleted config:flags", "11 scanned")
	// D switches the database; the header and the scan follow.
	m = drive(t, m, keyMsg("D"), tea.KeyMsg{Type: tea.KeyCtrlU}, paste("3"), keyMsg("enter"))
	requireView(t, m, "db3", "db3:only", "keys · match * · 1 scanned")
	m = drive(t, m, keyMsg("2"))
	requireView(t, m, "console · db3")
}

// Review finding: status notes quoted key names raw, so deleting a key
// whose name holds an escape sequence cleared the screen.
func TestRedisKeyNamesNeverReachTheTerminalRaw(t *testing.T) {
	s := newMiniRedis(t)
	if err := s.Set("bin:\x1b[2Jx", "v"); err != nil {
		t.Fatal(err)
	}
	m := redisModel(t, Options{OpenRedis: miniOpener(s)}, "redis-local", 120, 30)
	// ESC sorts before "blob": the key is the first row.
	requireView(t, m, "▸ bin:�[2Jx")
	m = drive(t, m, keyMsg("T"), paste("1h"), keyMsg("enter"))
	if strings.Contains(m.View(), "\x1b") {
		t.Fatalf("raw escape after T:\n%q", m.View())
	}
	m = drive(t, m, keyMsg("x"), keyMsg("y"))
	if s.Exists("bin:\x1b[2Jx") {
		t.Fatal("not deleted")
	}
	requireView(t, m, "deleted bin:�[2Jx")
	if strings.Contains(m.View(), "\x1b") {
		t.Fatalf("raw escape after delete:\n%q", m.View())
	}
}

func TestRedisReadOnlyKeys(t *testing.T) {
	s := newMiniRedis(t)
	m := redisModel(t, Options{Config: prodRedis(t, false), OpenRedis: miniOpener(s)}, "cache-prod", 120, 30)
	v := view(m)
	if strings.Contains(v, "T TTL") || strings.Contains(v, "x delete") {
		t.Fatalf("write keys hinted on a read-only connection:\n%s", v)
	}
	m = drive(t, m, keyMsg("x"))
	requireView(t, m, "deleting keys is disabled")
	m = drive(t, m, keyMsg("T"))
	requireView(t, m, "setting TTLs is disabled")
	m = drive(t, m, keyMsg("?"))
	if v := view(m); strings.Contains(v, "delete the key") || strings.Contains(v, "set or remove the TTL") {
		t.Fatalf("help offers writes:\n%s", v)
	}
	if !s.Exists("bin:blob") {
		t.Fatal("key deleted")
	}
	// Console: SET, DEL and FLUSHDB never reach the server (SPEC §11).
	m = drive(t, m, keyMsg("esc"), keyMsg("2"))
	for _, cmd := range []string{"SET views 1", "DEL views", "FLUSHDB"} {
		m = drive(t, m, paste(cmd), keyMsg("enter"))
		requireView(t, m, "(refused) "+strings.Fields(cmd)[0])
	}
	if got, _ := s.Get("views"); got != "1024" || len(s.Keys()) != 12 {
		t.Fatalf("the data changed: views=%q, %d keys", got, len(s.Keys()))
	}
}

func TestRedisConsoleConfirmAndHistory(t *testing.T) {
	// Every command run saves the history file in a command; the default
	// cmdTimeout drops one that the race detector on a busy runner slows
	// past 30 ms, and the dropped save finishes in the background, so the
	// second workspace could read the file before the GET was written.
	// Wait for the commands (as TestQueryHistoryPersists does).
	old := cmdTimeout
	cmdTimeout = 5 * time.Second
	t.Cleanup(func() { cmdTimeout = old })
	s := newMiniRedis(t)
	state := t.TempDir()
	var logBuf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	m := redisModel(t, Options{OpenRedis: miniOpener(s), StateDir: state, Log: log}, "redis-local", 120, 30)
	m = drive(t, m, keyMsg("2"))
	run := func(cmd string) {
		t.Helper()
		m = drive(t, m, paste(cmd), keyMsg("enter"))
	}
	run("AUTH hunter2-secret")
	requireView(t, m, "AUTH …(redacted)", "(refused) AUTH is not supported")
	run("CONFIG SET requirepass topsecret-pw")
	requireView(t, m, "Run CONFIG SET on redis-local?")
	m = drive(t, m, keyMsg("n"))
	requireView(t, m, "(cancelled)")
	run("FLUSHDB")
	m = drive(t, m, keyMsg("y"))
	if len(s.Keys()) != 0 {
		t.Fatal("FLUSHDB was confirmed but did not run")
	}
	run(`SET greeting "hello world"`)
	run("GET greeting")
	requireView(t, m, `"hello world"`)
	// ↑ walks the history.
	m = drive(t, m, tea.KeyMsg{Type: tea.KeyUp})
	requireView(t, m, "> GET greeting")

	path := filepath.Join(state, "history", "redis-local.redis")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(path)
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("history mode %v", fi.Mode().Perm())
	}
	for _, secret := range []string{"hunter2-secret", "topsecret-pw"} {
		if bytes.Contains(data, []byte(secret)) {
			t.Errorf("history file holds %q:\n%s", secret, data)
		}
		if strings.Contains(logBuf.String(), secret) {
			t.Errorf("debug log holds %q:\n%s", secret, logBuf.String())
		}
		if strings.Contains(view(m), secret) {
			t.Errorf("screen shows %q", secret)
		}
	}
	if !bytes.Contains(data, []byte(`SET greeting "hello world"`)) || !strings.Contains(logBuf.String(), "cmd=GET") {
		t.Errorf("history:\n%s\nlog:\n%s", data, logBuf.String())
	}
	if strings.Contains(logBuf.String(), "hello world") {
		t.Errorf("the log holds command arguments:\n%s", logBuf.String())
	}

	// A new workspace reads the history back.
	m2 := redisModel(t, Options{OpenRedis: miniOpener(s), StateDir: state}, "redis-local", 120, 30)
	m2 = drive(t, m2, keyMsg("2"), tea.KeyMsg{Type: tea.KeyUp})
	requireView(t, m2, "> GET greeting")
}

func TestRedisConsoleCompletionAndScrollback(t *testing.T) {
	m := redisModel(t, Options{}, "redis-local", 120, 30)
	m = drive(t, m, keyMsg("2"), paste("hgeta"), tea.KeyMsg{Type: tea.KeyTab})
	requireView(t, m, "> hgetall ")
	m = drive(t, m, paste("user:1:session"), keyMsg("enter"))
	requireView(t, m, `1# "created" => "2026-11-30T17:58:02Z"`)
	m = drive(t, m, paste("HS"), tea.KeyMsg{Type: tea.KeyTab})
	requireView(t, m, "│ HSCAN", "│ HSET", "│ HSETNX", "tab complete · ↑↓ choose · esc close list")
	// A long reply is cut; esc, enter shows it all.
	m = drive(t, m, tea.KeyMsg{Type: tea.KeyCtrlU}, paste("LRANGE queue:jobs 0 -1"), keyMsg("enter"))
	requireView(t, m, "… 230 more lines · esc, then enter shows all")
	m = drive(t, m, keyMsg("esc"), keyMsg("enter"))
	requireView(t, m, "> LRANGE queue:jobs 0 -1 · lines 1–")
	m = drive(t, m, keyMsg("G"))
	requireView(t, m, `250) "{\"job\":249}"`)
	m = drive(t, m, keyMsg("esc"), keyMsg("i"), tea.KeyMsg{Type: tea.KeyCtrlL})
	if strings.Contains(view(m), "LRANGE") {
		t.Fatal("ctrl+l did not clear the scrollback")
	}
}

func TestRedisConsoleSubscribe(t *testing.T) {
	s := newMiniRedis(t)
	m := redisModel(t, Options{OpenRedis: miniOpener(s)}, "redis-local", 120, 30)
	m = drive(t, m, keyMsg("2"))
	before := runtime.NumGoroutine()
	// The batch command blocks until a message arrives; let drive wait
	// for it while a goroutine publishes once the subscription is live.
	old := cmdTimeout
	cmdTimeout = time.Second
	t.Cleanup(func() { cmdTimeout = old })
	go func() {
		for range 100 {
			if s.Publish("news", `{"headline":"lode ships M6"}`) > 0 {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	m = drive(t, m, paste("SUBSCRIBE news"), keyMsg("enter"))
	cmdTimeout = old
	requireView(t, m, "subscribed · news · 1 message", "news", `{"headline":"lode ships M6"}`)
	m = drive(t, m, keyMsg("esc"))
	requireView(t, m, "(unsubscribed after 1 message · esc)", "> SUBSCRIBE news")
	deadline := time.Now().Add(3 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > before {
		t.Fatalf("%d goroutines left behind by the subscription", n-before)
	}
}

// M7 follow-up: the mouse wheel scrolls the console's scrollback — by
// lines while typing, by replies once one is selected — and a new command
// returns to the end.
func TestRedisConsoleWheel(t *testing.T) {
	m := redisModel(t, Options{}, "redis-local", 120, 30)
	m = drive(t, m, keyMsg("2"))
	for i := range 20 {
		m = drive(t, m, paste(fmt.Sprintf("ECHO line-%02d", i)), keyMsg("enter"))
	}
	requireView(t, m, "> ECHO line-19", `"line-19"`)
	if strings.Contains(view(m), "line-00") {
		t.Fatalf("scrollback taller than the screen:\n%s", view(m))
	}
	up := tea.MouseMsg{X: 10, Y: 10, Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress}
	down := tea.MouseMsg{X: 10, Y: 10, Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress}
	m = drive(t, m, up, up)
	requireView(t, m, "console · db0 · 6 lines below")
	if strings.Contains(view(m), "line-19") {
		t.Fatalf("wheel up did not scroll:\n%s", view(m))
	}
	for range 10 {
		m = drive(t, m, up)
	}
	requireView(t, m, "> ECHO line-00", "· 15 lines below") // 40 lines, 25 shown
	m = drive(t, m, down)
	requireView(t, m, "· 12 lines below")
	m = drive(t, m, paste("ECHO again"), keyMsg("enter"))
	requireView(t, m, `"again"`)
	if strings.Contains(view(m), "below") {
		t.Fatalf("a new command did not return to the end:\n%s", view(m))
	}
	// With a reply selected the wheel moves the selection.
	m = drive(t, m, keyMsg("esc"), up, up, keyMsg("enter"))
	requireView(t, m, "> ECHO line-18")
}

// TestRedisViewFitsTerminal extends TestViewFitsTerminal to the Redis
// workspace.
func TestRedisViewFitsTerminal(t *testing.T) {
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(termenv.Ascii) })
	for _, sz := range [][2]int{{80, 24}, {99, 30}, {120, 30}, {200, 50}, {60, 10}} {
		w, h := sz[0], sz[1]
		check := func(name string, m Model) Model {
			t.Helper()
			checkFits(t, fmtSize(w, h, name), m, w, h)
			return m
		}
		m := redisModel(t, Options{}, "redis-local", w, h)
		check("keys", m)
		check("keys+help", drive(t, m, keyMsg("?")))
		for i := range 8 {
			check(fmt.Sprintf("keys row %d", i), drive(t, m, keyMsg("j")))
			m = drive(t, m, keyMsg("j"))
		}
		check("value", drive(t, m, keyMsg("k"), keyMsg("enter")))
		check("value+help", drive(t, m, keyMsg("enter"), keyMsg("?")))
		check("ttl", drive(t, m, keyMsg("T")))
		check("delete", drive(t, m, keyMsg("x")))
		check("db", drive(t, m, keyMsg("D")))
		check("match", drive(t, m, keyMsg("/"), keyMsg("u")))
		tree := check("tree", drive(t, m, keyMsg("t"), keyMsg("G"), keyMsg("k"), keyMsg("enter")))
		check("tree+branch", drive(t, tree, keyMsg("j")))
		c := drive(t, m, keyMsg("2"))
		check("console", c)
		check("console+help", drive(t, c, keyMsg("?")))
		c = drive(t, c, paste("HGETALL user:1:session"), keyMsg("enter"), paste("LRANGE queue:jobs 0 -1"), keyMsg("enter"))
		check("console replies", c)
		check("console scroll", drive(t, c, keyMsg("esc")))
		check("console reply", drive(t, c, keyMsg("esc"), keyMsg("enter")))
		check("console confirm", drive(t, c, paste("FLUSHDB"), keyMsg("enter")))
		check("console subscribe", drive(t, c, paste("SUBSCRIBE a b c"), keyMsg("enter")))
		ro := redisModel(t, Options{Config: prodRedis(t, false)}, "cache-prod", w, h)
		check("read-only", drive(t, ro, keyMsg("x")))
		check("read-only console", drive(t, ro, keyMsg("2"), paste("SET a b"), keyMsg("enter")))
		check("placeholder", drive(t, ro, keyMsg("3")))
		check("cluster", drive(t, redisModel(t, Options{}, "cache-prod", w, h), keyMsg("D")))
	}
}
