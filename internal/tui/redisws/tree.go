package redisws

import (
	"sort"
	"strings"
)

// treeNode is a branch of the key tree: the keys sharing a prefix up to a
// separator (SPEC §6.5 `t`, like RedisInsight).
type treeNode struct {
	// prefix is the full prefix with its trailing separator ("user:1:");
	// "" for the root.
	prefix   string
	name     string // the last segment ("1")
	children map[string]*treeNode
	keys     []string // keys directly in this branch
	count    int      // keys in this branch and below
}

// buildTree groups keys by sep.
func buildTree(keys []string, sep string) *treeNode {
	root := &treeNode{children: map[string]*treeNode{}}
	for _, k := range keys {
		n := root
		n.count++
		rest := k
		for {
			seg, tail, ok := strings.Cut(rest, sep)
			if !ok {
				break
			}
			c := n.children[seg]
			if c == nil {
				c = &treeNode{prefix: n.prefix + seg + sep, name: seg, children: map[string]*treeNode{}}
				n.children[seg] = c
			}
			c.count++
			n, rest = c, tail
		}
		n.keys = append(n.keys, k)
	}
	return root
}

// treeRow is one row of the flattened tree.
type treeRow struct {
	branch bool
	prefix string // branch prefix
	key    string // key name
	label  string
	depth  int
	count  int
	open   bool
}

// rows flattens the tree: branches first (by name), then keys, children
// of open branches below them.
func (n *treeNode) rows(open map[string]bool) []treeRow {
	var out []treeRow
	n.walk(open, 0, &out)
	return out
}

func (n *treeNode) walk(open map[string]bool, depth int, out *[]treeRow) {
	names := make([]string, 0, len(n.children))
	for name := range n.children {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		c := n.children[name]
		r := treeRow{branch: true, prefix: c.prefix, label: c.prefix[len(n.prefix):], depth: depth, count: c.count, open: open[c.prefix]}
		*out = append(*out, r)
		if r.open {
			c.walk(open, depth+1, out)
		}
	}
	keys := append([]string(nil), n.keys...)
	sort.Strings(keys)
	for _, k := range keys {
		label := strings.TrimPrefix(k, n.prefix)
		if label == "" {
			label = k
		}
		*out = append(*out, treeRow{key: k, label: label, depth: depth})
	}
}
