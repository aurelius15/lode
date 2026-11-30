package history

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestRingWalk(t *testing.T) {
	r := NewRing(3)
	if _, ok := r.Prev("draft"); ok {
		t.Fatal("empty ring has no previous entry")
	}
	for _, e := range []string{"a", " b ", "b", "", "c"} {
		r.Add(e)
	}
	if got := r.Entries(); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Fatalf("entries = %v (blanks and repeats are skipped)", got)
	}
	steps := []struct {
		prev bool
		want string
		ok   bool
	}{
		{true, "c", true}, {true, "b", true}, {true, "a", true}, {true, "", false},
		{false, "b", true}, {false, "c", true}, {false, "draft", true}, {false, "", false},
	}
	for i, s := range steps {
		var got string
		var ok bool
		if s.prev {
			got, ok = r.Prev("draft")
		} else {
			got, ok = r.Next()
		}
		if got != s.want || ok != s.ok {
			t.Fatalf("step %d: %q %v, want %q %v", i, got, ok, s.want, s.ok)
		}
	}
	// The ring keeps the newest max entries; adding ends a walk.
	r.Prev("x")
	r.Add("d")
	if got := r.Entries(); !slices.Equal(got, []string{"b", "c", "d"}) || r.Walking() {
		t.Fatalf("entries = %v walking %v", got, r.Walking())
	}
	r.Load([]string{"old1", "old2"})
	if got := r.Entries(); !slices.Equal(got, []string{"b", "c", "d"}) {
		t.Fatalf("session entries should win over loaded ones: %v", got)
	}
}

func TestRingSensitive(t *testing.T) {
	r := NewRing(10)
	if r.Add("select 1") {
		t.Fatal("plain statement reported as memory-only")
	}
	for _, s := range []string{
		"ALTER USER app PASSWORD 'x'", "create user u identified by 'pw'", "SET PASSWORD = 'x'",
		// Review finding: _ is a word character, so \bpassword missed these.
		"CHANGE MASTER TO MASTER_PASSWORD='s3cret'", "CHANGE REPLICATION SOURCE TO SOURCE_PASSWORD='s3cret'",
	} {
		if !r.Add(s) {
			t.Errorf("%q should be memory-only", s)
		}
	}
	if got := r.Persisted(); !slices.Equal(got, []string{"select 1"}) {
		t.Fatalf("persisted = %v", got)
	}
	if r.Len() != 6 {
		t.Fatalf("memory-only entries are still walkable: %d", r.Len())
	}
}

func TestStoreRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state", "history")
	s := NewStore(dir, "sql")
	if got, err := s.Load("pg"); err != nil || got != nil {
		t.Fatalf("missing file: %v %v", got, err)
	}
	entries := []string{"select 1", "select *\nfrom orders\nwhere id = 1;", "-- comment\nselect 2"}
	if err := s.Save("pg", 1, entries); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load("pg")
	if err != nil || !slices.Equal(got, entries) {
		t.Fatalf("round trip: %q %v", got, err)
	}
	// An older version saved later does not overwrite a newer one.
	if err := s.Save("pg", 0, []string{"stale"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Load("pg"); !slices.Equal(got, entries) {
		t.Fatalf("stale save overwrote: %q", got)
	}
	// A new store (next run) reads the same file.
	if got, _ := NewStore(dir, "sql").Load("pg"); !slices.Equal(got, entries) {
		t.Fatalf("next run: %q", got)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(filepath.Join(dir, "pg.sql"))
		if err != nil || fi.Mode().Perm() != FileMode {
			t.Fatalf("file mode %v %v", fi.Mode(), err)
		}
		di, err := os.Stat(dir)
		if err != nil || di.Mode().Perm() != DirMode {
			t.Fatalf("dir mode %v %v", di.Mode(), err)
		}
	}
	leftovers, _ := filepath.Glob(filepath.Join(dir, ".*"))
	if len(leftovers) != 0 {
		t.Fatalf("temporary files left: %v", leftovers)
	}
}

func TestStoreKeepsNewest(t *testing.T) {
	s := NewStore(t.TempDir(), "sql")
	var entries []string
	for i := range DefaultMax + 20 {
		entries = append(entries, fmt.Sprintf("select %d", i))
	}
	if err := s.Save("c", 1, entries); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Load("c")
	if len(got) != DefaultMax || got[0] != "select 20" || got[len(got)-1] != fmt.Sprintf("select %d", DefaultMax+19) {
		t.Fatalf("kept %d, first %q", len(got), got[0])
	}
}

func TestStoreDisabledAndNames(t *testing.T) {
	off := NewStore("", "sql")
	if err := off.Save("c", 1, []string{"x"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := off.Load("c"); got != nil {
		t.Fatal("disabled store loaded entries")
	}
	s := NewStore(t.TempDir(), "sql")
	for _, bad := range []string{"", "../x", "a/b", ".hidden", "x y"} {
		if s.Path(bad) != "" {
			t.Errorf("%q should have no history file", bad)
		}
	}
	if p := s.Path("orders-prod.v2_x"); !strings.HasSuffix(p, "orders-prod.v2_x.sql") {
		t.Errorf("path = %q", p)
	}
}
