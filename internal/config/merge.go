package config

import (
	"encoding/base64"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"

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
// goccy/go-yaml parses the file, but its decoder is not used for
// mappings, lists, anchors and aliases: it applies a mapping's entries in
// order and lets the last write win, so `<<: *dev` written after
// `env: prod` turned the entry into a dev one and dropped its read-only
// default; and inside an anchored node it decodes an alias to an anchor
// defined in that node as null. decoder walks those itself and decodes
// scalars by the library's rules. Documents after the chosen one are not
// decoded.
func decodeYAML(data []byte) (map[string]any, ast.Node, error) {
	f, err := parser.ParseBytes(data, 0)
	if err != nil {
		return nil, nil, err
	}
	d := decoder{anchors: map[string]*anchor{}}
	for _, doc := range f.Docs {
		body := doc.Body
		if body == nil || body.Type() == ast.DirectiveType {
			continue
		}
		v, err := d.value(body)
		if err != nil {
			return nil, nil, err
		}
		if v == nil && body.Type() != ast.NullType {
			continue // as yaml.Unmarshal skips it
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

// decoder turns a document's nodes into values as the library's
// decoder does (map[string]any, []any, its scalar types), but with
// anchors and merge keys as YAML defines them. An alias gives the value
// its anchor decoded to, shared, so each node is decoded once and alias
// chains stay linear.
type decoder struct {
	anchors map[string]*anchor // by name, the latest definition so far
}

// anchor is an anchor's definition: its value, once that is decoded.
type anchor struct {
	value any
	done  bool
}

func (d *decoder) value(n ast.Node) (any, error) {
	switch n := n.(type) {
	case *ast.NullNode:
		return nil, nil
	case *ast.StringNode:
		return n.GetValue(), nil
	case *ast.IntegerNode:
		return n.GetValue(), nil
	case *ast.FloatNode:
		return n.GetValue(), nil
	case *ast.BoolNode:
		return n.GetValue(), nil
	case *ast.InfinityNode:
		return n.GetValue(), nil
	case *ast.NanNode:
		return n.GetValue(), nil
	case *ast.LiteralNode:
		return n.Value.GetValue(), nil
	case *ast.TagNode:
		return d.tagged(n)
	case *ast.AnchorNode:
		a := &anchor{}
		d.anchors[n.Name.GetToken().Value] = a
		v, err := d.value(n.Value)
		if err != nil {
			return nil, err
		}
		a.value, a.done = v, true
		return v, nil
	case *ast.AliasNode:
		a, err := d.alias(n)
		if err != nil || !a.done {
			return nil, err // an alias inside its own anchor is null, as in the library
		}
		return a.value, nil
	case *ast.MappingKeyNode:
		return d.value(n.Value)
	case *ast.MappingValueNode:
		return d.mapping([]*ast.MappingValueNode{n})
	case *ast.MappingNode:
		return d.mapping(n.Values)
	case *ast.SequenceNode:
		list := make([]any, 0, len(n.Values))
		for _, e := range n.Values {
			v, err := d.value(e)
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		return list, nil
	}
	return nil, nil
}

func (d *decoder) alias(n *ast.AliasNode) (*anchor, error) {
	tk := n.Value.GetToken()
	a := d.anchors[tk.Value]
	if a == nil {
		return nil, errorAt(tk.Position, fmt.Sprintf("could not find alias %q", tk.Value))
	}
	return a, nil
}

// tagged decodes a tagged node. !!map and tags the library does not
// convert by stand for their value. The scalar tags (!!str, !!int,
// !!binary, …) and %TAG handles convert the value they tag, decoded here
// first (aliases included), as the library converts it (convertTag).
func (d *decoder) tagged(n *ast.TagNode) (any, error) {
	tag := token.ReservedTagKeyword(n.Start.Value)
	if n.Directive == nil && !scalarTags[tag] {
		return d.value(n.Value)
	}
	if an, ok := n.Value.(*ast.AnchorNode); ok { // !!str &v 5: v names the tagged value
		t := *n
		t.Value = an.Value
		a := &anchor{}
		d.anchors[an.Name.GetToken().Value] = a
		v, err := d.tagged(&t)
		if err != nil {
			return nil, err
		}
		a.value, a.done = v, true
		return v, nil
	}
	if n.Directive == nil && tag == token.NullTag {
		return nil, nil // the library does not decode what it tags
	}
	v, err := d.value(n.Value)
	if err != nil {
		return nil, err
	}
	if n.Directive != nil {
		tag = token.StringTag // a %TAG handle: the value as a string
	}
	return convertTag(tag, v, n.Value)
}

// scalarTags are the tags the library converts the tagged value by.
var scalarTags = map[token.ReservedTagKeyword]bool{
	token.TimestampTag: true, token.IntegerTag: true, token.FloatTag: true, token.NullTag: true,
	token.BinaryTag: true, token.BooleanTag: true, token.StringTag: true,
}

// timestampFormats are the layouts the library reads a !!timestamp in.
var timestampFormats = []string{
	"2006-1-2T15:4:5.999999999Z07:00",
	"2006-1-2t15:4:5.999999999Z07:00",
	"2006-1-2 15:4:5.999999999",
	"2006-1-2",
}

// convertTag converts v, the decoded value of node, by a scalar tag as
// goccy/go-yaml's decoder (v1.19.2, nodeToValue) does, failures
// included: an !!int or !!float it cannot read is 0, a !!timestamp the
// zero time.
func convertTag(tag token.ReservedTagKeyword, v any, node ast.Node) (any, error) {
	var at *token.Position
	if node != nil && node.GetToken() != nil {
		at = node.GetToken().Position
	}
	switch tag {
	case token.TimestampTag:
		switch t := v.(type) {
		case time.Time:
			return t, nil
		case string:
			for _, f := range timestampFormats {
				if ts, err := time.Parse(f, t); err == nil {
					return ts, nil
				}
			}
		}
		return time.Time{}, nil
	case token.IntegerTag:
		i, _ := strconv.Atoi(fmt.Sprint(v))
		return i, nil
	case token.FloatTag:
		rv := reflect.ValueOf(v)
		switch rv.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			return float64(rv.Int()), nil
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			return float64(rv.Uint()), nil
		case reflect.Float32, reflect.Float64:
			return rv.Float(), nil
		case reflect.String:
			f, _ := strconv.ParseFloat(rv.String(), 64)
			return f, nil
		}
		return 0, nil
	case token.BinaryTag:
		s, ok := v.(string)
		if !ok {
			return nil, errorAt(at, fmt.Sprintf("cannot convert %q to string", fmt.Sprint(v)))
		}
		b, _ := base64.StdEncoding.DecodeString(s)
		return b, nil
	case token.BooleanTag:
		s := strings.ToLower(fmt.Sprint(v))
		if b, err := strconv.ParseBool(s); err == nil {
			return b, nil
		}
		switch s {
		case "yes":
			return true, nil
		case "no":
			return false, nil
		}
		return nil, errorAt(at, fmt.Sprintf("cannot convert %q to boolean", fmt.Sprint(v)))
	default: // !!str
		if v == nil {
			return "", nil
		}
		return fmt.Sprint(v), nil
	}
}

// mapping decodes a mapping's entries, then fills in the keys its merge
// key brings that it does not have: its own keys win, and an earlier
// mapping of a list wins over a later one.
func (d *decoder) mapping(entries []*ast.MappingValueNode) (map[string]any, error) {
	m := make(map[string]any, len(entries))
	type merge struct {
		at  *token.Position
		src any
	}
	var merges []merge
	for _, e := range entries {
		if e.Key.IsMergeKey() {
			src, err := d.value(e.Value)
			if err != nil {
				return nil, err
			}
			merges = append(merges, merge{e.Key.GetToken().Position, src})
			continue
		}
		k, err := d.key(e.Key)
		if err != nil {
			return nil, err
		}
		v, err := d.value(e.Value)
		if err != nil {
			return nil, err
		}
		m[k] = v
	}
	for _, mg := range merges {
		list, ok := mg.src.([]any)
		if !ok {
			list = []any{mg.src}
		}
		for _, s := range list {
			sm, ok := s.(map[string]any)
			if !ok {
				return nil, errorAt(mg.at, "the value of << must be a mapping or a list of mappings")
			}
			for k, v := range sm {
				if _, own := m[k]; !own {
					m[k] = v
				}
			}
		}
	}
	return m, nil
}

// key decodes a mapping key to the string the library makes of it.
func (d *decoder) key(n ast.MapKeyNode) (string, error) {
	v, err := d.value(n)
	switch k := v.(type) {
	case nil:
		return "null", err
	case string:
		return k, err
	default:
		return fmt.Sprint(k), err
	}
}

// errorAt returns an error at pos in the library's "[line:column]
// message" form, which the loader turns into "at line:column:".
func errorAt(pos *token.Position, msg string) error {
	if pos == nil {
		return fmt.Errorf("%s", msg)
	}
	return fmt.Errorf("[%d:%d] %s", pos.Line, pos.Column, msg)
}
