package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func pgEntry(name string) Entry {
	return Entry{
		Name:     name,
		Type:     TypePostgres,
		URL:      "postgres://app@localhost:5432/app?sslmode=disable",
		Password: "env:LODE_TEST_PG",
		Env:      EnvDev,
	}
}

func writeConfig(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// requireAdded loads path and checks it holds want connections, the last
// one named name and valid, and no errors.
func requireAdded(t *testing.T, path, name string, want int) *Config {
	t.Helper()
	cfg := Load(path)
	if cfg.Count(SeverityError) > 0 {
		t.Fatalf("errors after add: %v\n%s", problems(cfg), readFile(t, path))
	}
	if len(cfg.Connections) != want {
		t.Fatalf("%d connections, want %d:\n%s", len(cfg.Connections), want, readFile(t, path))
	}
	last := cfg.Connections[want-1]
	if last.Name != name || !last.Valid {
		t.Fatalf("last connection %q valid=%v", last.Name, last.Valid)
	}
	return cfg
}

func TestEntryYAML(t *testing.T) {
	ro := false
	e := Entry{
		Name:    "no",
		Type:    TypeKafka,
		Brokers: []string{"localhost:9092", "localhost:9093"},
		TLS:     true,
		SASL:    &EntrySASL{Mechanism: SASLScramSHA512, Username: "lode", Password: "cmd:op read op://dev/k: v"},
		Env:     EnvProd,

		ReadOnly: &ro,
	}
	got, err := e.YAML()
	if err != nil {
		t.Fatal(err)
	}
	want := `- name: "no"
  type: kafka
  brokers: ["localhost:9092", "localhost:9093"]
  tls: true
  sasl:
    mechanism: scram-sha-512
    username: lode
    password: "cmd:op read op://dev/k: v"
  env: prod
  readonly: false
`
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	// It reads back as the same connection.
	conn, probs := e.Check()
	if len(probs) != 0 || !conn.Valid || conn.Name != "no" || conn.SASL.Password != "cmd:op read op://dev/k: v" ||
		conn.IsReadOnly() || len(conn.Brokers) != 2 {
		t.Fatalf("check: %+v %v", conn, probs)
	}
}

func TestEntryCheck(t *testing.T) {
	cases := []struct {
		name string
		e    Entry
		want string // first problem; "" for none
	}{
		{"ok", pgEntry("a"), ""},
		{"no name", Entry{Type: TypeRedis, URL: "redis://localhost:6379/0"}, "name is required"},
		{"bad name", Entry{Name: "a b", Type: TypeRedis, URL: "redis://localhost:6379/0"}, "name may only contain"},
		{"scheme", Entry{Name: "a", Type: TypeMySQL, URL: "postgres://localhost/x"}, `url scheme "postgres" does not match type mysql`},
		{"plain password", Entry{Name: "a", Type: TypeRedis, URL: "redis://localhost:6379/0", Password: "hunter2"},
			"password must be env:VAR"},
		{"url password", Entry{Name: "a", Type: TypeRedis, URL: "redis://u:hunter2@localhost:6379/0"},
			"url must not contain a password"},
		{"sasl plain password", Entry{Name: "a", Type: TypeKafka, Brokers: []string{"localhost:9092"}, TLS: true,
			SASL: &EntrySASL{Mechanism: SASLPlain, Username: "u", Password: "hunter2"}}, "password must be env:VAR"},
		{"sasl needs user", Entry{Name: "a", Type: TypeKafka, Brokers: []string{"localhost:9092"},
			SASL: &EntrySASL{Mechanism: SASLPlain, Password: "env:X"}}, "needs a username"},
		{"broker", Entry{Name: "a", Type: TypeKafka, Brokers: []string{"localhost"}}, "must be host:port"},
		{"bad source", Entry{Name: "a", Type: TypeRedis, URL: "redis://localhost:6379/0", Password: "env:"},
			"env: needs a variable name"},
		{"user source", Entry{Name: "a", Type: TypePostgres, URL: "postgres://localhost:5432/x", Username: "env:PGUSER"}, ""},
		{"user twice", Entry{Name: "a", Type: TypePostgres, URL: "postgres://app@localhost:5432/x", Username: "env:PGUSER"},
			"username is set both"},
		{"sasl user source", Entry{Name: "a", Type: TypeKafka, Brokers: []string{"localhost:9092"}, TLS: true,
			SASL: &EntrySASL{Mechanism: SASLPlain, Username: "keychain:lode/kafka-user", Password: "env:X"}}, ""},
		// Warnings come after errors.
		{"warning", Entry{Name: "a", Type: TypeKafka, Brokers: []string{"localhost:9092"},
			SASL: &EntrySASL{Mechanism: SASLPlain, Username: "u", Password: "env:X"}}, "sasl plain without tls"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, probs := tc.e.Check()
			if tc.want == "" {
				if len(probs) != 0 {
					t.Fatalf("problems: %v", probs)
				}
				return
			}
			if len(probs) == 0 || !strings.Contains(probs[0].Msg, tc.want) {
				t.Fatalf("problems %v, want first %q", probs, tc.want)
			}
			for _, p := range probs {
				if strings.Contains(p.Msg, "hunter2") {
					t.Fatalf("problem leaks the password: %s", p.Msg)
				}
			}
		})
	}
}

func TestAddCreatesFileFromTemplate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lode", "config.yaml")
	if err := Add(path, pgEntry("first")); err != nil {
		t.Fatal(err)
	}
	requireAdded(t, path, "first", 1)
	got := readFile(t, path)
	// The template's comments stay; the entry follows "connections:".
	head, _, _ := strings.Cut(Template, "connections:")
	if !strings.HasPrefix(got, head) ||
		!strings.Contains(got, "connections:\n  - name: first\n    type: postgres\n") ||
		!strings.Contains(got, "  # - name: local-redis\n") {
		t.Fatalf("file:\n%s", got)
	}
	if runtime.GOOS != "windows" {
		if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", info.Mode().Perm())
		}
	}
}

func TestAddKeepsFileLayout(t *testing.T) {
	const before = `# my connections
defaults:
  timeout: 3s   # slow VPN

connections:
  - name: a
    type: redis
    url: redis://localhost:6379/0   # local

  - name: b
    type: kafka
    brokers: [localhost:9092]
    # trailing comment of b

# settings below
x-notes: hello
`
	path := writeConfig(t, before)
	if err := Add(path, pgEntry("c")); err != nil {
		t.Fatal(err)
	}
	want := `# my connections
defaults:
  timeout: 3s   # slow VPN

connections:
  - name: a
    type: redis
    url: redis://localhost:6379/0   # local

  - name: b
    type: kafka
    brokers: [localhost:9092]

  - name: c
    type: postgres
    url: postgres://app@localhost:5432/app?sslmode=disable
    password: env:LODE_TEST_PG
    env: dev
    # trailing comment of b

# settings below
x-notes: hello
`
	if got := readFile(t, path); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	requireAdded(t, path, "c", 3)
}

func TestAddListShapes(t *testing.T) {
	cases := []struct {
		name, before, want string
	}{
		{
			name:   "indentless list",
			before: "connections:\n- name: a\n  type: redis\n  url: redis://localhost:6379/0\n",
			want: "connections:\n- name: a\n  type: redis\n  url: redis://localhost:6379/0\n" +
				"- name: c\n  type: redis\n  url: redis://localhost:6380/0\n",
		},
		{
			name:   "no connections key",
			before: "defaults:\n  timeout: 3s",
			want:   "defaults:\n  timeout: 3s\n\nconnections:\n  - name: c\n    type: redis\n    url: redis://localhost:6380/0\n",
		},
		{
			name:   "empty file",
			before: "",
			want:   "connections:\n  - name: c\n    type: redis\n    url: redis://localhost:6380/0\n",
		},
		{
			name:   "comments only",
			before: "# nothing yet\n",
			want:   "# nothing yet\nconnections:\n  - name: c\n    type: redis\n    url: redis://localhost:6380/0\n",
		},
		{
			name:   "empty connections before defaults",
			before: "connections:\n# later\ndefaults:\n  timeout: 3s\n",
			want:   "connections:\n  - name: c\n    type: redis\n    url: redis://localhost:6380/0\n# later\ndefaults:\n  timeout: 3s\n",
		},
		{
			name:   "no final newline",
			before: "connections:\n  - name: a\n    type: redis\n    url: redis://localhost:6379/0",
			want: "connections:\n  - name: a\n    type: redis\n    url: redis://localhost:6379/0\n" +
				"  - name: c\n    type: redis\n    url: redis://localhost:6380/0\n",
		},
		{
			name:   "crlf",
			before: "connections:\r\n  - name: a\r\n    type: redis\r\n    url: redis://localhost:6379/0\r\n",
			want: "connections:\r\n  - name: a\r\n    type: redis\r\n    url: redis://localhost:6379/0\r\n" +
				"  - name: c\r\n    type: redis\r\n    url: redis://localhost:6380/0\r\n",
		},
		{
			name: "anchors and merge keys",
			before: "x-dev: &dev\n  env: dev\n\nconnections: &list\n  - <<: *dev\n    name: a\n    type: redis\n" +
				"    url: redis://localhost:6379/0\n",
			want: "x-dev: &dev\n  env: dev\n\nconnections: &list\n  - <<: *dev\n    name: a\n    type: redis\n" +
				"    url: redis://localhost:6379/0\n  - name: c\n    type: redis\n    url: redis://localhost:6380/0\n",
		},
	}
	e := Entry{Name: "c", Type: TypeRedis, URL: "redis://localhost:6380/0"}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeConfig(t, tc.before)
			if err := Add(path, e); err != nil {
				t.Fatal(err)
			}
			if got := readFile(t, path); got != tc.want {
				t.Fatalf("got:\n%q\nwant:\n%q", got, tc.want)
			}
		})
	}
}

func TestAddRefuses(t *testing.T) {
	cases := []struct {
		name, before, want string
		e                  Entry
	}{
		{"duplicate", "connections:\n  - name: c\n    type: redis\n    url: redis://localhost:6379/0\n",
			`a connection named "c" already exists`, pgEntry("c")},
		{"flow list", "connections: []\n", "written as a [ … ] list", pgEntry("c")},
		{"invalid yaml", "connections: [\n", "not valid YAML", pgEntry("c")},
		{"not a list", "connections:\n  a: 1\n", "connections is not a list", pgEntry("c")},
		{"several documents", "connections:\n---\nconnections:\n", "several YAML documents", pgEntry("c")},
		{"explicit null", "connections: null\n", "would change other parts", pgEntry("c")},
		// A kept-newline block scalar at the end of the list would lose
		// its trailing blank lines: refused rather than changed.
		{"keep chomping", "connections:\n  - name: a\n    type: redis\n    url: redis://localhost:6379/0\n" +
			"    password: |+\n      env:X\n\n\n", "would change other parts", pgEntry("c")},
		{"invalid entry", "connections:\n", "password must be", Entry{Name: "c", Type: TypeRedis,
			URL: "redis://localhost:6379/0", Password: "hunter2"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeConfig(t, tc.before)
			err := Add(path, tc.e)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if got := readFile(t, path); got != tc.before {
				t.Fatalf("file changed:\n%s", got)
			}
			if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
				t.Fatalf("temporary files left: %v", entries)
			}
		})
	}
}

func TestAddThroughSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "dotfiles", "lode.yaml")
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("connections:\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "config.yaml")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := Add(link, pgEntry("c")); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v", err)
	}
	requireAdded(t, target, "c", 1)
	if fi, _ := os.Stat(target); fi.Mode().Perm() != 0o640 {
		t.Fatalf("mode %v, want 0640 kept", fi.Mode().Perm())
	}
}

func TestAddExampleConfig(t *testing.T) {
	data, err := os.ReadFile("../../example.config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	path := writeConfig(t, string(data))
	n := len(Load(path).Connections)
	if err := Add(path, pgEntry("added")); err != nil {
		t.Fatal(err)
	}
	// The list ends the file and its items are separated by blank lines:
	// the entry is appended after one.
	item, _ := pgEntry("added").YAML()
	if got, want := readFile(t, path), string(data)+"\n"+indent(item, "  "); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	requireAdded(t, path, "added", n+1)
}
