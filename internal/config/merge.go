package config

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/parser"
	"github.com/goccy/go-yaml/token"
)

// decodeYAML returns the first document of data that has content, as
// yaml.Unmarshal picks it, decoded into a map, with merge keys applied as
// YAML defines them (https://yaml.org/type/merge.html): a mapping's own
// keys win over merged ones wherever `<<` stands, and in `<<: [*a, *b]`
// the earlier mapping wins. It also returns the document's body, for line
// lookups. A file without content (empty, comments only, a bare `---`)
// gives a nil map and no error; a document that is not a mapping, `~`
// included, gives the library's error.
//
// goccy/go-yaml applies a mapping's entries in order and lets the last
// write win, so `<<: *dev` written after `env: prod` used to turn the
// entry into a dev one and drop its read-only default. Here the merge
// keys are renamed (markMerges) so that the library decodes them as
// ordinary keys, anchors and aliases included, and the merges are then
// applied to the decoded maps (merger). Documents after the chosen one
// are not decoded.
func decodeYAML(data []byte) (map[string]any, ast.Node, error) {
	f, err := parser.ParseBytes(data, 0)
	if err != nil {
		return nil, nil, err
	}
	for _, doc := range f.Docs {
		body := doc.Body
		if body == nil || body.Type() == ast.DirectiveType {
			continue
		}
		mark, keys := markMerges(body)
		var v any
		if err := yaml.NodeToValue(body, &v); err != nil {
			return nil, nil, err
		}
		if v == nil && body.Type() != ast.NullType {
			continue // as yaml.Unmarshal skips it
		}
		m := merger{mark: mark, keys: keys, done: map[uintptr]bool{}}
		if err := m.apply(v); err != nil {
			return nil, nil, err
		}
		if top, ok := v.(map[string]any); ok {
			return top, body, nil
		}
		// Not a mapping, ~ included: the library's own error for it.
		var asMap map[string]any
		if err := yaml.NodeToValue(body, &asMap); err != nil {
			return nil, nil, err
		}
		return nil, nil, fmt.Errorf("the file must be a mapping")
	}
	return nil, nil, nil
}

// markMerges renames every merge key under body to a mark followed by its
// number, the index of its position in keys, and returns the mark. The
// mark is "\x00<<" with as many NULs in front as it takes for no string
// of the document to start with it: a double-quoted "\0" is a NUL, so a
// key of the file could otherwise pass for a merge. Aliases are not
// followed: the node they name is marked where it is defined.
func markMerges(body ast.Node) (mark string, keys []*token.Position) {
	var merges []*ast.MappingValueNode
	var strs []string
	findMerges(body, &merges, &strs)
	taken := map[int]bool{} // the numbers of NULs before "<<" in strs
	for _, s := range strs {
		if rest := strings.TrimLeft(s, "\x00"); strings.HasPrefix(rest, "<<") {
			taken[len(s)-len(rest)] = true
		}
	}
	n := 1
	for taken[n] {
		n++
	}
	mark = strings.Repeat("\x00", n) + "<<"
	keys = make([]*token.Position, len(merges))
	for i, mv := range merges {
		pos := mv.Key.GetToken().Position
		name := mark + strconv.Itoa(i)
		keys[i] = pos
		mv.Key = ast.String(token.New(name, name, pos))
	}
	return mark, keys
}

// findMerges adds the mapping entries under n whose key is a merge key to
// merges, in document order, and the strings under n to strs.
func findMerges(n ast.Node, merges *[]*ast.MappingValueNode, strs *[]string) {
	switch v := n.(type) {
	case *ast.StringNode:
		*strs = append(*strs, v.Value)
	case *ast.LiteralNode:
		findMerges(v.Value, merges, strs)
	case *ast.MappingNode:
		for _, mv := range v.Values {
			findMerges(mv, merges, strs)
		}
	case *ast.MappingValueNode:
		if v.Key.IsMergeKey() {
			*merges = append(*merges, v)
		} else {
			findMerges(v.Key, merges, strs)
		}
		findMerges(v.Value, merges, strs)
	case *ast.MappingKeyNode:
		findMerges(v.Value, merges, strs)
	case *ast.SequenceNode:
		for _, e := range v.Values {
			findMerges(e, merges, strs)
		}
	case *ast.AnchorNode:
		findMerges(v.Value, merges, strs)
	case *ast.TagNode:
		findMerges(v.Value, merges, strs)
	}
}

// merger applies the renamed merge keys of a decoded document. An alias
// decodes to the same map or list as its anchor, so each is visited once
// (done), which keeps alias-heavy files linear, and a map is merged in
// place, which is what every alias to it then sees.
type merger struct {
	mark string            // what the merge keys were renamed to
	keys []*token.Position // positions of the merge keys, by number
	done map[uintptr]bool  // maps and lists visited
}

func (m *merger) apply(v any) error {
	switch x := v.(type) {
	case map[string]any:
		if m.seen(x) {
			return nil
		}
		var merges []string
		for k, e := range x {
			if strings.HasPrefix(k, m.mark) {
				merges = append(merges, k)
				continue
			}
			if err := m.apply(e); err != nil {
				return err
			}
		}
		// A mapping has one merge key at most (the parser refuses
		// duplicate keys).
		for _, k := range merges {
			src := x[k]
			delete(x, k)
			if err := m.merge(x, k, src); err != nil {
				return err
			}
		}
	case []any:
		if len(x) == 0 || m.seen(x) {
			return nil
		}
		for _, e := range x {
			if err := m.apply(e); err != nil {
				return err
			}
		}
	}
	return nil
}

// merge adds to dst the keys of src (a mapping, or a list of them) that
// dst does not have: its own keys win, and an earlier mapping of a list
// wins over a later one.
func (m *merger) merge(dst map[string]any, key string, src any) error {
	list, ok := src.([]any)
	if !ok {
		list = []any{src}
	}
	for _, s := range list {
		sm, ok := s.(map[string]any)
		if !ok {
			return m.errorAt(key, "the value of << must be a mapping or a list of mappings")
		}
		if err := m.apply(sm); err != nil {
			return err
		}
		for k, v := range sm {
			if strings.HasPrefix(k, m.mark) {
				continue // a mapping that merges itself, still being applied
			}
			if _, own := dst[k]; !own {
				dst[k] = v
			}
		}
	}
	return nil
}

// seen reports whether the map or list x was visited, and marks it.
func (m *merger) seen(x any) bool {
	p := reflect.ValueOf(x).Pointer()
	if m.done[p] {
		return true
	}
	m.done[p] = true
	return false
}

// errorAt returns an error at the position of the merge key renamed to
// key, in the library's "[line:column] message" form.
func (m *merger) errorAt(key, msg string) error {
	if n, err := strconv.Atoi(strings.TrimPrefix(key, m.mark)); err == nil && n < len(m.keys) && m.keys[n] != nil {
		return fmt.Errorf("[%d:%d] %s", m.keys[n].Line, m.keys[n].Column, msg)
	}
	return fmt.Errorf("%s", msg)
}
