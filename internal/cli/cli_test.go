package cli

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurelius15/lode/internal/backend"
	"github.com/aurelius15/lode/internal/config"
)

func TestParse(t *testing.T) {
	cases := []struct {
		args []string
		want Invocation
	}{
		{nil, Invocation{Command: CmdTUI}},
		{[]string{"ls"}, Invocation{Command: CmdLs}},
		{[]string{"check"}, Invocation{Command: CmdCheck}},
		{[]string{"check", "a", "b"}, Invocation{Command: CmdCheck, Names: []string{"a", "b"}}},
		{[]string{"mcp"}, Invocation{Command: CmdMCP}},
		{[]string{"mcp", "a", "--debug", "b"}, Invocation{Command: CmdMCP, Debug: true, Names: []string{"a", "b"}}},
		{[]string{"config", "path"}, Invocation{Command: CmdConfigPath}},
		{[]string{"config", "edit"}, Invocation{Command: CmdConfigEdit}},
		{[]string{"version"}, Invocation{Command: CmdVersion}},
		{[]string{"--version"}, Invocation{Command: CmdVersion}},
		{[]string{"-h"}, Invocation{Command: CmdHelp}},
		{[]string{"orders-prod"}, Invocation{Command: CmdTUI, Open: "orders-prod"}},
		{[]string{"orders-prod", "--tab", "query"}, Invocation{Command: CmdTUI, Open: "orders-prod", Tab: "query"}},
		{[]string{"--tab=2", "orders-prod"}, Invocation{Command: CmdTUI, Open: "orders-prod", Tab: "2"}},
		{[]string{"--config", "/tmp/c.yaml", "ls"}, Invocation{Command: CmdLs, ConfigFlag: "/tmp/c.yaml"}},
		{[]string{"check", "--config=/x.yaml", "a", "--debug"}, Invocation{Command: CmdCheck, ConfigFlag: "/x.yaml", Debug: true, Names: []string{"a"}}},
		{[]string{"--", "-weird-name"}, Invocation{Command: CmdTUI, Open: "-weird-name"}},
	}
	for _, tc := range cases {
		got, err := Parse(tc.args)
		if err != nil {
			t.Errorf("Parse(%q): %v", tc.args, err)
			continue
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Parse(%q) = %+v, want %+v", tc.args, got, tc.want)
		}
	}
}

func TestParseErrors(t *testing.T) {
	for _, args := range [][]string{
		{"--nope"},
		{"--config"},
		{"ls", "extra"},
		{"config"},
		{"config", "show"},
		{"a", "b"},
		{"--tab", "query"},
		{"ls", "--tab", "x"},
	} {
		if _, err := Parse(args); !errors.Is(err, ErrUsage) {
			t.Errorf("Parse(%q) err = %v, want ErrUsage", args, err)
		}
	}
}

const testConfig = `
connections:
  - name: orders-prod
    type: postgres
    url: postgres://app@localhost:5432/orders
    password: env:ORDERS_PW
    env: prod
    mcp: true
  - name: cache
    type: redis
    url: redis://localhost:6379
    mode: cluster
    env: dev
  - name: legacy
    type: mysql
    url: mysql://root@localhost/app
    password: hunter2
  - name: events
    type: kafka
    brokers: [localhost:9092]
    env: local
    readonly: true
    mcp: yes
`

func TestLs(t *testing.T) {
	cfg := config.Parse("c.yaml", []byte(testConfig))
	var out, errOut bytes.Buffer
	if code := Ls(&out, &errOut, cfg); code != ExitOK {
		t.Fatalf("exit = %d", code)
	}
	want := `NAME         TYPE             ENV    READONLY  MCP
orders-prod  postgres         prod   yes       yes
cache        redis (cluster)  dev    no        no
legacy       mysql            -      no        no
events       kafka            local  yes       no
`
	if out.String() != want {
		t.Fatalf("output:\n%s\nwant:\n%s", out.String(), want)
	}
	if !strings.Contains(errOut.String(), "warning: line 14: legacy: plain-text password") ||
		!strings.Contains(errOut.String(), "warning: line 18: events: mcp must be true or false") {
		t.Fatalf("stderr = %q", errOut.String())
	}
	if strings.Contains(out.String()+errOut.String(), "hunter2") {
		t.Fatal("plain-text password printed")
	}
}

func TestLsMissingConfig(t *testing.T) {
	cfg := config.Load(t.TempDir() + "/missing.yaml")
	var out, errOut bytes.Buffer
	if code := Ls(&out, &errOut, cfg); code != ExitFailure {
		t.Fatalf("exit = %d", code)
	}
	if !strings.Contains(errOut.String(), "config file not found") {
		t.Fatalf("stderr = %q", errOut.String())
	}
}

func fakeCheck(results map[string]backend.Result) (CheckFunc, *atomic.Int32) {
	var running, peak atomic.Int32
	return func(_ context.Context, c *config.Connection) backend.Result {
		n := running.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		running.Add(-1)
		return results[c.Name]
	}, &peak
}

func TestCheckAll(t *testing.T) {
	cfg := config.Parse("c.yaml", []byte(testConfig))
	check, peak := fakeCheck(map[string]backend.Result{
		"orders-prod": {OK: true, Version: "16.4", Latency: 23 * time.Millisecond},
		"cache":       {OK: true, Version: "7.4.1", Latency: 300 * time.Microsecond},
		"legacy":      {Err: errors.New("dial tcp 127.0.0.1:3306: connect:\n  connection refused")},
		"events":      {OK: true, Version: "3.9", Latency: 4 * time.Millisecond},
	})
	var out, errOut bytes.Buffer
	if code := Check(context.Background(), &out, &errOut, cfg, check, nil); code != ExitFailure {
		t.Fatalf("exit = %d, want 1 (legacy failed)", code)
	}
	want := `NAME         TYPE             ENV    STATUS  VERSION  LATENCY  ERROR
orders-prod  postgres         prod   ok      16.4     23 ms    
cache        redis (cluster)  dev    ok      7.4.1    <1 ms    
legacy       mysql            -      FAIL                      dial tcp 127.0.0.1:3306: connect: connection refused
events       kafka            local  ok      3.9      4 ms     
`
	if out.String() != want {
		t.Fatalf("output:\n%q\nwant:\n%q", out.String(), want)
	}
	if peak.Load() < 2 {
		t.Errorf("checks did not run in parallel (peak %d)", peak.Load())
	}
	if !strings.Contains(errOut.String(), "plain-text password") {
		t.Errorf("stderr should warn about the plain-text password: %q", errOut.String())
	}
}

func TestCheckNamed(t *testing.T) {
	cfg := config.Parse("c.yaml", []byte(testConfig))
	check, _ := fakeCheck(map[string]backend.Result{"cache": {OK: true, Version: "7.4.1", Latency: time.Millisecond}})
	var out, errOut bytes.Buffer
	if code := Check(context.Background(), &out, &errOut, cfg, check, []string{"cache"}); code != ExitOK {
		t.Fatalf("exit = %d, stderr = %s", code, errOut.String())
	}
	if lines := strings.Count(out.String(), "\n"); lines != 2 {
		t.Fatalf("want header + 1 row, got:\n%s", out.String())
	}
	if strings.Contains(errOut.String(), "plain-text") {
		t.Errorf("warnings for unchecked connections printed: %s", errOut.String())
	}
}

func TestCheckUnknownName(t *testing.T) {
	cfg := config.Parse("c.yaml", []byte(testConfig))
	called := false
	check := func(context.Context, *config.Connection) backend.Result {
		called = true
		return backend.Result{OK: true}
	}
	var out, errOut bytes.Buffer
	if code := Check(context.Background(), &out, &errOut, cfg, check, []string{"cache", "nope"}); code != ExitFailure {
		t.Fatalf("exit = %d", code)
	}
	if called || !strings.Contains(errOut.String(), `unknown connection "nope" (see lode ls)`) {
		t.Fatalf("called=%v stderr=%q", called, errOut.String())
	}
}

func TestCheckInvalidConnectionFails(t *testing.T) {
	cfg := config.Parse("c.yaml", []byte("connections:\n  - {name: bad, type: postgres}\n"))
	var out, errOut bytes.Buffer
	ch := backend.NewChecker(nil, time.Second)
	if code := Check(context.Background(), &out, &errOut, cfg, ch.Check, nil); code != ExitFailure {
		t.Fatalf("exit = %d", code)
	}
	if !strings.Contains(out.String(), "invalid config") || !strings.Contains(errOut.String(), "url is required") {
		t.Fatalf("stdout=%q stderr=%q", out.String(), errOut.String())
	}
}

func TestVersionString(t *testing.T) {
	got := VersionString(BuildInfo{Version: "0.1.0", Commit: "abc1234", Date: "2026-11-30"})
	if !strings.HasPrefix(got, "lode 0.1.0 (abc1234, 2026-11-30) go") {
		t.Fatalf("got %q", got)
	}
	if got := VersionString(BuildInfo{}); !strings.HasPrefix(got, "lode dev go") {
		t.Fatalf("got %q", got)
	}
}
