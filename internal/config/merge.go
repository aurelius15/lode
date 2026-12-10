package config

import (
	"slices"

	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/parser"
)

// decodeYAML decodes the first non-empty document of data into v, as
// yaml.Unmarshal does, but with merge keys as YAML defines them
// (mergeKeys).
func decodeYAML(data []byte, v any) error {
	f, err := parser.ParseBytes(data, 0)
	if err != nil {
		return err
	}
	for _, doc := range f.Docs {
		if doc.Body == nil {
			continue
		}
		mergeKeys(doc.Body)
		return yaml.NodeToValue(doc.Body, v)
	}
	return nil
}

// mergeKeys rewrites the merge keys (`<<`) of a parsed document so that
// goccy/go-yaml decodes them as the YAML merge key type says
// (https://yaml.org/type/merge.html): a mapping's own keys win over
// merged ones, and in `<<: [*a, *b]` a mapping earlier in the list wins
// over a later one. The decoder applies a mapping's entries in order and
// lets the last write win, so `<<: *dev` written after `env: prod` used to
// turn the entry into a dev one and drop its read-only default.
//
// Each mapping's merge entries move before its own keys, and a merge
// list is replaced by a reversed copy (the list may be an anchor used
// elsewhere, so it is not changed in place). A merged alias is replaced by
// the node its anchor names, resolved in document order, so that moving a
// merge before a sibling that defines its anchor cannot put the alias
// before the anchor. An anchor set on a merge list itself
// (`<<: &both [*a, *b]`) leaves the tree with the list, so later aliases
// to it are replaced by the list too. Nothing else changes: values,
// anchors and aliases outside merges decode as before.
func mergeKeys(root ast.Node) {
	m := merger{anchors: map[string]ast.Node{}, consumed: map[string]bool{}}
	m.walk(root)
}

type merger struct {
	anchors  map[string]ast.Node // anchor name → node, in document order so far
	consumed map[string]bool     // anchors that left the tree with a merge list
}

// walk normalizes n and returns the node to put in its place.
func (m *merger) walk(n ast.Node) ast.Node {
	switch v := n.(type) {
	case *ast.AliasNode:
		if name := v.Value.GetToken().Value; m.consumed[name] {
			return m.anchors[name]
		}
	case *ast.AnchorNode:
		v.Value = m.walk(v.Value)
		name := v.Name.GetToken().Value
		m.anchors[name] = v.Value
		delete(m.consumed, name) // a later anchor of the same name is the decoder's again
	case *ast.TagNode:
		v.Value = m.walk(v.Value)
	case *ast.SequenceNode:
		for i, e := range v.Values {
			v.Values[i] = m.walk(e)
		}
	case *ast.MappingNode:
		for i, mv := range v.Values {
			v.Values[i] = m.walk(mv).(*ast.MappingValueNode)
		}
		// Merges first, each group in its own order.
		slices.SortStableFunc(v.Values, func(a, b *ast.MappingValueNode) int {
			return mergeRank(a) - mergeRank(b)
		})
	case *ast.MappingValueNode:
		v.Value = m.walk(v.Value)
		if v.Key.IsMergeKey() {
			v.Value = m.mergeValue(v.Value)
		}
	}
	return n
}

// mergeValue returns what a merge entry merges, with aliases resolved and
// a list reversed.
func (m *merger) mergeValue(n ast.Node) ast.Node {
	n = m.resolve(n)
	if a, ok := n.(*ast.AnchorNode); ok {
		if s, ok := a.Value.(*ast.SequenceNode); ok {
			m.consumed[a.Name.GetToken().Value] = true
			n = s
		}
	}
	s, ok := n.(*ast.SequenceNode)
	if !ok {
		return n
	}
	rev := *s
	rev.Values = make([]ast.Node, len(s.Values))
	for i, e := range s.Values {
		rev.Values[len(s.Values)-1-i] = m.resolve(e)
	}
	return &rev
}

// resolve returns the node an alias names; anything else, an unknown
// alias included (it fails to decode as before), as it is.
func (m *merger) resolve(n ast.Node) ast.Node {
	if a, ok := n.(*ast.AliasNode); ok {
		if target, ok := m.anchors[a.Value.GetToken().Value]; ok {
			return target
		}
	}
	return n
}

// mergeRank orders a mapping's merge entries before its own keys.
func mergeRank(mv *ast.MappingValueNode) int {
	if mv.Key.IsMergeKey() {
		return 0
	}
	return 1
}
