package config

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func decode(t *testing.T, yml string) map[string]any {
	t.Helper()
	top, _, err := decodeYAML([]byte(yml))
	if err != nil {
		t.Fatal(err)
	}
	return top
}

// TestMergeKeys: merge keys decode as YAML defines them, wherever `<<`
// stands: a mapping's own keys win, and in a merge list the earlier
// mapping wins. goccy/go-yaml alone lets the last entry written win.
func TestMergeKeys(t *testing.T) {
	const anchors = "a: &a\n  env: dev\n  k: 1\nb: &b\n  env: stage\n  j: 2\n"
	cases := []struct {
		name, yml string
		want      map[string]any
	}{
		{"merge first", "c:\n  <<: *a\n  env: prod\n", map[string]any{"env": "prod", "k": uint64(1)}},
		{"merge last", "c:\n  env: prod\n  <<: *a\n", map[string]any{"env": "prod", "k": uint64(1)}},
		{"merge between", "c:\n  env: prod\n  <<: *a\n  x: 3\n", map[string]any{"env": "prod", "k": uint64(1), "x": uint64(3)}},
		{"merge alone", "c:\n  <<: *a\n", map[string]any{"env": "dev", "k": uint64(1)}},
		{"list: earlier wins", "c:\n  <<: [*a, *b]\n", map[string]any{"env": "dev", "k": uint64(1), "j": uint64(2)}},
		{"list after own keys", "c:\n  env: prod\n  <<: [*b, *a]\n", map[string]any{"env": "prod", "k": uint64(1), "j": uint64(2)}},
		{"flow mapping", "c: {env: prod, <<: *a}\n", map[string]any{"env": "prod", "k": uint64(1)}},
		{"tagged mapping", "c: !!map\n  env: prod\n  <<: *a\n", map[string]any{"env": "prod", "k": uint64(1)}},
		{"inline merge", "c:\n  env: prod\n  <<: {env: dev, k: 1}\n", map[string]any{"env": "prod", "k": uint64(1)}},
		// An anchor that itself merges, after its own keys.
		{"nested", "n: &n\n  env: stage\n  <<: *a\nc:\n  name: c\n  <<: *n\n", map[string]any{"env": "stage", "k": uint64(1), "name": "c"}},
		// Anchors defined by siblings before the merge, used by it and
		// inside what it merges.
		{"sibling anchor", "c:\n  x: &s {env: dev}\n  env: prod\n  <<: *s\n", map[string]any{"env": "prod", "x": map[string]any{"env": "dev"}}},
		{"alias inside merged content", "c:\n  x: &v 1\n  <<: {k: *v}\n", map[string]any{"x": uint64(1), "k": uint64(1)}},
		// A merge names the anchor defined last before it.
		{"anchor redefined after", "d: &d {env: dev}\nc:\n  <<: *d\ne: &d {env: prod}\n", map[string]any{"env": "dev"}},
		// A double-quoted "\0" is a NUL: keys that look like the marks
		// merge keys are renamed to stay ordinary keys.
		{"NUL key", "c:\n  \"\\0<<0\": {x: 1}\n  env: prod\n", map[string]any{"\x00<<0": map[string]any{"x": uint64(1)}, "env": "prod"}},
		{"NUL keys and a merge", "c:\n  \"\\0<<0\": 1\n  \"\\0\\0<<0\": 2\n  <<: *a\n", map[string]any{"\x00<<0": uint64(1), "\x00\x00<<0": uint64(2), "env": "dev", "k": uint64(1)}},
		// A quoted "<<" is an ordinary key.
		{"quoted key", "c:\n  \"<<\": *a\n  env: prod\n", map[string]any{"<<": map[string]any{"env": "dev", "k": uint64(1)}, "env": "prod"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := decode(t, anchors+tc.yml)["c"]; !reflect.DeepEqual(got, tc.want) {
				t.Errorf("c = %#v\nwant %#v", got, tc.want)
			}
		})
	}
}

// TestMergeKeysAnchors: anchors and aliases outside merges decode as the
// library decodes them: a list used as a merge keeps its order where it
// is used as a value, and an anchor defined inside a merged mapping is
// the one later aliases name.
func TestMergeKeysAnchors(t *testing.T) {
	top := decode(t, `a: &a {env: dev}
b: &b {env: stage}
c:
  <<: &both [*a, *b]
d:
  <<: *both
e: *both
f: {a: &v 1, b: *v, <<: {k: &v 2}}
g: *v
`)
	for _, k := range []string{"c", "d"} {
		if env := top[k].(map[string]any)["env"]; env != "dev" {
			t.Errorf("%s.env = %v, want dev (the earlier mapping)", k, env)
		}
	}
	e := top["e"].([]any)
	if e[0].(map[string]any)["env"] != "dev" || e[1].(map[string]any)["env"] != "stage" {
		t.Errorf("e = %v, want the list in its own order", e)
	}
	if f := top["f"].(map[string]any); f["b"] != uint64(1) || f["k"] != uint64(2) || top["g"] != uint64(2) {
		t.Errorf("f = %v, g = %v; want b 1, k 2, g 2", f, top["g"])
	}
	// The anchors keep their own content: a merge adds to the mapping
	// that has the merge key only.
	if a := top["a"].(map[string]any); len(a) != 1 {
		t.Errorf("a = %v, want only env", a)
	}
}

// TestMergeKeysDocuments: the document decoded is the one yaml.Unmarshal
// picks: a directive or an empty document before it is skipped.
func TestMergeKeysDocuments(t *testing.T) {
	for _, yml := range []string{
		"%YAML 1.2\n---\nc: 1\n",
		"c: 1\n---\nc: 2\n",
	} {
		if top := decode(t, yml); top["c"] != uint64(1) {
			t.Errorf("%q: c = %v, want 1", yml, top["c"])
		}
	}
	for _, yml := range []string{"", "# only a comment\n", "---\n", "---\n---\n"} {
		top, _, err := decodeYAML([]byte(yml))
		if err != nil || top != nil {
			t.Errorf("%q: %v, %v; want nothing", yml, top, err)
		}
	}
}

// TestMergeKeysErrors: what failed to decode still fails, with the
// position of the line at fault.
func TestMergeKeysErrors(t *testing.T) {
	for _, tc := range []struct{ yml, want string }{
		{"c:\n  env: prod\n  <<: *nope\n", "could not find alias"},
		{"c: [\n", ""},
		{"c:\n  env: prod\n  <<: 5\n", "[3:3] the value of << must be a mapping or a list of mappings"},
		{"a: &a {k: 1}\nc:\n  <<: [*a, 5]\n", "[3:3] the value of << must be"},
		{"c:\n  <<:\n", "[2:3] the value of << must be"},
		{"- 1\n- 2\n", "sequence was used where mapping is expected"},
		{"~\n", "null was used where mapping is expected"},
		{"---\n~\n---\nc: 1\n", "null was used where mapping is expected"},
	} {
		_, _, err := decodeYAML([]byte(tc.yml))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: error %v, want one with %q", tc.yml, err, tc.want)
		}
	}
	// The loader reports it with the position.
	requireProblem(t, parse(t, "connections:\n  - name: a\n    <<: 5\n"), "invalid YAML at 3:5: the value of << must be")
}

// TestMergeKeysLinear: every map and list is visited once however many
// aliases name it, so neither a deep chain of merges (which goccy/go-yaml
// alone decodes again at every merge) nor a deep chain of plain aliases
// (which the library decodes once and shares) takes exponential time.
func TestMergeKeysLinear(t *testing.T) {
	const levels = 40
	for name, line := range map[string]string{
		"merges":  "l%d: &l%d {k%d: %d, <<: [*l%[5]d, *l%[5]d, *l%[5]d, *l%[5]d]}\n",
		"aliases": "l%d: &l%d {k%d: %d, a: [*l%[5]d, *l%[5]d, *l%[5]d, *l%[5]d]}\n",
	} {
		t.Run(name, func(t *testing.T) {
			var b strings.Builder
			b.WriteString("l0: &l0 {k0: 0}\n")
			for i := 1; i <= levels; i++ {
				fmt.Fprintf(&b, line, i, i, i, i, i-1)
			}
			done := make(chan map[string]any, 1)
			go func() {
				top, _, err := decodeYAML([]byte(b.String()))
				if err != nil {
					t.Error(err)
				}
				done <- top
			}()
			select {
			case top := <-done:
				last, _ := top[fmt.Sprintf("l%d", levels)].(map[string]any)
				if name == "merges" && len(last) != levels+1 {
					t.Errorf("l%d has %d keys, want %d", levels, len(last), levels+1)
				}
				if name == "aliases" && len(last) != 2 {
					t.Errorf("l%d = %v, want k%d and a", levels, last, levels)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("decoding did not finish in 10s")
			}
		})
	}
}

// TestMergeKeyCannotDropProd: a merge key written after an entry's own
// keys cannot turn an explicit env: prod into another env (and drop the
// read-only default), readonly: true into false, or mcp: false into true;
// what the entry does not set still comes from the anchor.
func TestMergeKeyCannotDropProd(t *testing.T) {
	c := parse(t, `
x-dev: &dev
  env: dev
  mcp: true
x-writable: &writable
  env: dev
  readonly: false
  mcp: true
connections:
  - name: orders-prod
    type: postgres
    url: postgres://app@localhost:5432/orders
    env: prod
    <<: *dev
  - name: cache
    type: redis
    url: redis://localhost:6379
    readonly: true
    mcp: false
    <<: *writable
`)
	prod, _ := c.Lookup("orders-prod")
	if prod.Env != EnvProd || !prod.IsReadOnly() || !prod.MCP {
		t.Errorf("orders-prod: env %q, read-only %v, mcp %v; want prod, true, true (mcp from the anchor)", prod.Env, prod.IsReadOnly(), prod.MCP)
	}
	cache, _ := c.Lookup("cache")
	if cache.Env != EnvDev || !cache.IsReadOnly() || cache.MCP {
		t.Errorf("cache: env %q, read-only %v, mcp %v; want dev (from the anchor), true, false", cache.Env, cache.IsReadOnly(), cache.MCP)
	}
	// Lines still point at each entry.
	if prod.Line != 10 || cache.Line != 15 {
		t.Errorf("lines = %d, %d; want 10, 15", prod.Line, cache.Line)
	}
	if strings.Contains(strings.Join(problems(c), "\n"), "error") {
		t.Errorf("problems: %v", problems(c))
	}
}

// TestDirectiveKeepsLines: with a %YAML directive, the connections are
// read from the document after it and keep their lines.
func TestDirectiveKeepsLines(t *testing.T) {
	c := parse(t, "%YAML 1.2\n---\nconnections:\n  - name: a\n    type: redis\n    url: redis://localhost:6379\n")
	a, ok := c.Lookup("a")
	if !ok || !a.Valid || a.Line != 4 {
		t.Fatalf("a = %+v, ok %v; want valid at line 4 (problems %v)", a, ok, problems(c))
	}
}
