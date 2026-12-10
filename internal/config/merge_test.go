package config

import (
	"reflect"
	"strings"
	"testing"
)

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
		// The anchor is defined by a sibling the merge would move before.
		{"sibling anchor", "c:\n  x: &s {env: dev}\n  env: prod\n  <<: *s\n", map[string]any{"env": "prod", "x": map[string]any{"env": "dev"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var top map[string]any
			if err := decodeYAML([]byte(anchors+tc.yml), &top); err != nil {
				t.Fatal(err)
			}
			if got := top["c"]; !reflect.DeepEqual(got, tc.want) {
				t.Errorf("c = %#v\nwant %#v", got, tc.want)
			}
		})
	}
}

// TestMergeKeysSharedList: a merge list that is an anchor is reversed as
// a copy: used twice it gives the same result, and used as a plain value
// it keeps its order.
func TestMergeKeysSharedList(t *testing.T) {
	var top map[string]any
	err := decodeYAML([]byte(`a: &a {env: dev}
b: &b {env: stage}
c:
  <<: &both [*a, *b]
d:
  <<: *both
e: *both
`), &top)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"c", "d"} {
		if env := top[k].(map[string]any)["env"]; env != "dev" {
			t.Errorf("%s.env = %v, want dev (the earlier mapping)", k, env)
		}
	}
	e := top["e"].([]any)
	if e[0].(map[string]any)["env"] != "dev" || e[1].(map[string]any)["env"] != "stage" {
		t.Errorf("e = %v, want the list in its own order", e)
	}

	// An anchor of the same name defined later is the one later aliases
	// name.
	top = nil
	err = decodeYAML([]byte(`a: &a {env: dev}
c:
  <<: &x [*a]
d: &x [1, 2]
e: *x
`), &top)
	if err != nil {
		t.Fatal(err)
	}
	if e := top["e"].([]any); len(e) != 2 || e[0] != uint64(1) {
		t.Errorf("e = %v, want [1 2]", e)
	}
}

// TestMergeKeysErrors: what failed to decode still fails, and an empty
// document decodes to nothing.
func TestMergeKeysErrors(t *testing.T) {
	var top map[string]any
	if err := decodeYAML([]byte("c:\n  env: prod\n  <<: *nope\n"), &top); err == nil {
		t.Error("an unknown alias decoded")
	}
	if err := decodeYAML([]byte("c: [\n"), &top); err == nil {
		t.Error("invalid YAML decoded")
	}
	top = nil
	if err := decodeYAML([]byte("# only a comment\n"), &top); err != nil || top != nil {
		t.Errorf("comment-only document: %v, %v", top, err)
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
