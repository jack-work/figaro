package form

import (
	"bytes"
	"slices"
)

// ChangedPaths is every leaf path whose value differs between before and
// after, including leaves only one side has, sorted. It walks only the
// subtrees the two snapshots do not share, so its cost follows the change
// rather than the form.
func ChangedPaths(before, after Snapshot) []string {
	var out []string
	changedLeaves(before.t, after.t, "", &out)
	slices.Sort(out)
	return slices.Compact(out)
}

func changedLeaves(prev, next ptree, prefix string, out *[]string) {
	if prev.root == next.root {
		return
	}
	rangeUnshared(next.root, prev.root, func(n *node) {
		old := lookupExact(prev.root, n.key)
		if old == n {
			return
		}
		path := joinPath(prefix, n.key)
		switch {
		case old != nil && old.branch && n.branch:
			changedLeaves(old.kids, n.kids, path, out)
		case old != nil && !old.branch && !n.branch:
			if !bytes.Equal(old.value.Raw(), n.value.Raw()) {
				*out = append(*out, path)
			}
		default:
			appendLeaves(old, path, out)
			appendLeaves(n, path, out)
		}
	})
	rangeUnshared(prev.root, next.root, func(n *node) {
		if lookupExact(next.root, n.key) == nil {
			appendLeaves(n, joinPath(prefix, n.key), out)
		}
	})
}

func appendLeaves(n *node, path string, out *[]string) {
	if n == nil {
		return
	}
	if !n.branch {
		*out = append(*out, path)
		return
	}
	n.kids.leaves(path, func(p string, _ Value) bool {
		*out = append(*out, p)
		return true
	})
}

func joinPath(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}
