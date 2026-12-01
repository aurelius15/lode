package sqldb

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"
)

func TestParseSessionIDs(t *testing.T) {
	if n, err := ParsePID(" 4242 "); err != nil || n != 4242 {
		t.Fatalf("pid: %d %v", n, err)
	}
	if n, err := ParseThreadID("18446744073709551615"); err != nil || n != math.MaxUint64 {
		t.Fatalf("thread id: %d %v", n, err)
	}
	for _, bad := range []string{"", "0", "-1", "+5", "1.5", "12a", "1; KILL 2", "2147483648", "0x10"} {
		if _, err := ParsePID(bad); err == nil {
			t.Errorf("pid %q accepted", bad)
		}
	}
	for _, bad := range []string{"", "0", "-1", "1 2", "1;DROP", "18446744073709551616", "abc"} {
		if _, err := ParseThreadID(bad); err == nil {
			t.Errorf("thread id %q accepted", bad)
		}
	}
}

// The backend refuses to cancel on read-only connections before it
// touches the server (here: there is no pool at all).
func TestCancelRefusedOnReadOnly(t *testing.T) {
	for _, f := range []Flavor{Postgres, MySQL, MariaDB} {
		d := &DB{flavor: f, readOnly: true}
		for _, terminate := range []bool{false, true} {
			if err := d.Cancel(context.Background(), "4242", terminate); !errors.Is(err, ErrReadOnly) {
				t.Errorf("%s terminate=%v: %v", f, terminate, err)
			}
		}
	}
	// Invalid ids never reach the server either.
	d := &DB{flavor: MySQL}
	if err := d.Cancel(context.Background(), "1 OR 1", true); err == nil {
		t.Fatal("invalid id accepted")
	}
}

func TestClientAddr(t *testing.T) {
	s := func(v string) *string { return &v }
	n := func(v int64) *int64 { return &v }
	cases := []struct {
		addr *string
		port *int64
		want string
	}{
		{s("10.0.4.17"), n(53422), "10.0.4.17:53422"},
		{s("::1"), n(5432), "[::1]:5432"},
		{s("10.0.4.17"), nil, "10.0.4.17"},
		{nil, n(-1), "local"},
		{nil, nil, ""},
	}
	for _, c := range cases {
		if got := clientAddr(c.addr, c.port); got != c.want {
			t.Errorf("%v %v: %q, want %q", c.addr, c.port, got, c.want)
		}
	}
}

func TestPgClassify(t *testing.T) {
	cases := []struct {
		backend, state, want string
		idle, background     bool
	}{
		{"client backend", "active", "active", false, false},
		{"client backend", "idle", "idle", true, false},
		{"client backend", "idle in transaction", "idle in transaction", false, false},
		{"autovacuum launcher", "", "autovacuum launcher", false, true},
		{"walsender", "active", "walsender · active", false, true},
		{"parallel worker", "active", "parallel worker · active", false, true},
	}
	for _, c := range cases {
		s := Session{BackendType: c.backend}
		pgClassify(&s, c.state)
		if s.State != c.want || s.Idle != c.idle || s.Background != c.background {
			t.Errorf("%s/%s: %+v", c.backend, c.state, s)
		}
	}
	if got := waitEvent("Lock", "transactionid"); got != "Lock: transactionid" {
		t.Errorf("wait event %q", got)
	}
	if waitEvent("", "") != "" || waitEvent("IO", "") != "IO" {
		t.Error("partial wait events")
	}
}

func TestMySQLClassify(t *testing.T) {
	start, age := 1_780_000_000.0, 62.0
	txs := map[string]mysqlTx{"7": {start: &start, age: &age}}
	cases := []struct {
		s                Session
		state            string
		idle, background bool
	}{
		{Session{ID: "1", User: "app", BackendType: "Query", State: "Query · executing"}, "Query · executing", false, false},
		{Session{ID: "2", User: "app", BackendType: "Sleep", State: "Sleep"}, "Sleep", true, false},
		{Session{ID: "7", User: "app", BackendType: "Sleep", State: "Sleep"}, "Sleep · in transaction", false, false},
		{Session{ID: "5", User: "event_scheduler", BackendType: "Daemon", State: "Daemon · Waiting on empty queue"}, "Daemon · Waiting on empty queue", false, true},
		{Session{ID: "9", User: "system user", BackendType: "Connect", State: "Connect"}, "Connect", false, true},
		{Session{ID: "11", User: "repl", BackendType: "Binlog Dump GTID", State: "Binlog Dump GTID"}, "Binlog Dump GTID", false, true},
	}
	for _, c := range cases {
		s := c.s
		mysqlClassify(&s, txs)
		if s.State != c.state || s.Idle != c.idle || s.Background != c.background {
			t.Errorf("%s: %+v", c.s.ID, s)
		}
	}
	s := Session{ID: "7", BackendType: "Sleep"}
	mysqlClassify(&s, txs)
	if s.TxStart.Unix() != 1_780_000_000 || s.TxAge != 62*time.Second {
		t.Errorf("transaction %v %v", s.TxStart, s.TxAge)
	}
	if got := mysqlState("Query", ""); got != "Query" {
		t.Errorf("state %q", got)
	}
}

func TestFilterIdle(t *testing.T) {
	ss := []Session{{ID: "1"}, {ID: "2", Idle: true}, {ID: "3", Background: true}, {ID: "4"}}
	if got := FilterIdle(append([]Session(nil), ss...), true); len(got) != 4 {
		t.Fatalf("include idle: %+v", got)
	}
	got := FilterIdle(append([]Session(nil), ss...), false)
	if len(got) != 2 || got[0].ID != "1" || got[1].ID != "4" {
		t.Fatalf("without idle: %+v", got)
	}
}

func TestAdminFormatting(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	if seconds(nil) != -1 || seconds(f(math.NaN())) != -1 || seconds(f(1e300)) != -1 {
		t.Error("unknown durations")
	}
	if seconds(f(-0.002)) != 0 || seconds(f(3.25)) != 3250*time.Millisecond {
		t.Error("durations")
	}
	if !epoch(nil).IsZero() || epoch(f(1.5)).UnixMilli() != 1500 {
		t.Error("epoch")
	}
	for n, want := range map[int64]string{
		100: "100B", 1024: "1kB", 134217728: "128MB", 1 << 30: "1GB", 3 << 29: "1.5GB", -1: "–",
	} {
		if got := humanBytes(n); got != want {
			t.Errorf("humanBytes(%d) = %q, want %q", n, got, want)
		}
	}
	for in, want := range map[string]string{"10.000000": "10s", "0.500000": "0.5s", "x": "x"} {
		if got := trimSeconds(in); got != want {
			t.Errorf("trimSeconds(%q) = %q", in, got)
		}
	}
	for _, c := range []struct{ ro, sro, want string }{
		{"0", "0", "read-write"}, {"1", "0", "read-only"}, {"1", "1", "super-read-only"},
		{"OFF", "0", "read-write"}, {"ON", "0", "read-only"}, {"NO_LOCK", "0", "read-only"},
	} {
		if got := mysqlRole(c.ro, c.sro); got != c.want {
			t.Errorf("mysqlRole(%q, %q) = %q", c.ro, c.sro, got)
		}
	}
}
