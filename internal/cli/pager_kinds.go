package cli

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
)

const (
	listFormsArg  = "\x00forms"
	childCountKey = "child_count"
	holderKey     = "holder"
	unheldHolder  = "unheld"
	formKindValue = "form"
	rowKindKey    = "kind"
	rowTargetKey  = "target"
	rowHandleKey  = "handle"
	forksSegment  = ".forks."
	topRowPrefix  = "arias."
)

type kindRow struct {
	path   string
	label  string
	parent string
	isForm bool
	node   form.Node
}

type kindLayout struct {
	rows   map[string]*kindRow
	order  []*kindRow
	placed map[string]string
	forms  bool
}

func (l *kindLayout) kept(r *kindRow) bool { return r.isForm == l.forms }

func (l *kindLayout) keptAbove(r *kindRow) string {
	up := r.parent
	for up != "" && !l.kept(l.rows[up]) {
		up = l.rows[up].parent
	}
	return up
}

func (l *kindLayout) place(path string) string {
	if p, ok := l.placed[path]; ok {
		return p
	}
	r := l.rows[path]
	at := topRowPrefix + r.label
	if up := l.keptAbove(r); up != "" {
		at = l.place(up) + forksSegment + r.label
	}
	l.placed[path] = at
	return at
}

func (l *kindLayout) owner(key string) (*kindRow, string) {
	for i := len(key); i > 0; i = strings.LastIndexByte(key[:i], '.') {
		if r, ok := l.rows[key[:i]]; ok {
			return r, key[i:]
		}
	}
	return nil, key
}

func (v *formView) kindProjection(snap form.Snapshot) form.Snapshot {
	v.mu.Lock()
	defer v.mu.Unlock()
	stamp := snap.RootNode().Stamp()
	k := v.kinded
	if k != nil && k.base == stamp && k.forms == v.topology.forms {
		return k.snap
	}
	if k != nil && k.forms == v.topology.forms {
		if next, ok := k.layout.follow(v.view, k.input, snap, k.snap); ok {
			v.kinded = &kindProjection{base: stamp, forms: k.forms, input: snap, snap: next, layout: k.layout}
			return next
		}
	}
	layout := layKinds(v.view, snap, v.topology.forms)
	projected := layout.project(v.view, snap)
	v.kinded = &kindProjection{base: stamp, forms: v.topology.forms, input: snap, snap: projected, layout: layout}
	return projected
}

type kindProjection struct {
	base   form.Stamp
	forms  bool
	input  form.Snapshot
	snap   form.Snapshot
	layout *kindLayout
}

func collapseKinds(hint *rpc.FormView, snap form.Snapshot, forms bool) form.Snapshot {
	return layKinds(hint, snap, forms).project(hint, snap)
}

func layKinds(hint *rpc.FormView, snap form.Snapshot, forms bool) *kindLayout {
	l := &kindLayout{rows: map[string]*kindRow{}, placed: map[string]string{}, forms: forms}
	var walk func(n form.Node, segs []string, path, parent string)
	walk = func(n form.Node, segs []string, path, parent string) {
		for c := range n.Children() {
			if !c.Branch() {
				continue
			}
			at := c.Key()
			if path != "" {
				at = path + "." + at
			}
			sub := append(segs[:len(segs):len(segs)], c.Key())
			under := parent
			if _, ok := rpc.MatchPath(hint.Rows, sub); ok {
				r := &kindRow{path: at, label: c.Key(), parent: parent, node: c}
				if raw, ok := snap.Get(at + "." + rowKindKey); ok {
					var kind string
					r.isForm = json.Unmarshal(raw, &kind) == nil && kind == formKindValue
				}
				l.rows[at] = r
				l.order = append(l.order, r)
				under = at
			}
			walk(c, sub, at, under)
		}
	}
	walk(snap.RootNode(), nil, "", "")
	return l
}

func (l *kindLayout) ownLeaves(r *kindRow, yield func(rest string, raw json.RawMessage)) {
	var walk func(n form.Node, rest string)
	walk = func(n form.Node, rest string) {
		for c := range n.Children() {
			sub := rest + "." + c.Key()
			if c.Branch() {
				if _, nested := l.rows[r.path+sub]; nested {
					continue
				}
				walk(c, sub)
				continue
			}
			raw, err := c.Encode()
			if err == nil {
				yield(sub, raw)
			}
		}
	}
	walk(r.node, "")
}

func (l *kindLayout) project(hint *rpc.FormView, snap form.Snapshot) form.Snapshot {
	children := map[string]int{}
	for _, r := range l.order {
		if !l.kept(r) {
			continue
		}
		if up := l.keptAbove(r); up != "" {
			children[l.place(up)]++
		}
	}
	if l.forms || !l.nested() {
		return l.projectWhole(hint, snap, children)
	}
	out := snap
	for _, r := range l.order {
		if !l.kept(r) {
			out = out.DeletePath(r.path)
		}
	}
	for _, r := range l.order {
		if !l.kept(r) {
			continue
		}
		at := l.place(r.path)
		if at != r.path {
			l.ownLeaves(r, func(rest string, raw json.RawMessage) { out = out.SetPath(at+rest, raw) })
		}
		if n := children[at]; n > 0 {
			out = out.SetPath(at+"."+childCountKey, json.RawMessage(strconv.Itoa(n)))
		}
	}
	return out
}

func (l *kindLayout) nested() bool {
	for _, r := range l.order {
		want := topRowPrefix + r.label
		if r.parent != "" {
			want = r.parent + forksSegment + r.label
		}
		if r.path != want {
			return false
		}
	}
	return true
}

func (l *kindLayout) projectWhole(hint *rpc.FormView, snap form.Snapshot, children map[string]int) form.Snapshot {
	out := map[string]json.RawMessage{}
	for c := range snap.RootNode().Children() {
		if !c.Branch() {
			if raw, err := c.Encode(); err == nil {
				out[c.Key()] = raw
			}
		}
	}
	handles := map[string]string{}
	for _, r := range l.order {
		if r.isForm {
			continue
		}
		var id string
		if raw, ok := snap.Get(r.path + "." + hint.RowAria); ok && json.Unmarshal(raw, &id) == nil && id != "" {
			handles[id] = rowHandle(snap, r.path, r.label)
		}
	}
	for _, r := range l.order {
		if !l.kept(r) {
			continue
		}
		at := l.place(r.path)
		l.ownLeaves(r, func(rest string, raw json.RawMessage) { out[at+rest] = raw })
		if n := children[at]; n > 0 {
			out[at+"."+childCountKey] = json.RawMessage(strconv.Itoa(n))
		}
		if l.forms {
			raw, _ := json.Marshal(heldBy(snap, r.path, handles))
			out[at+"."+holderKey] = raw
		}
	}
	return form.FromMap(out)
}

func (l *kindLayout) follow(hint *rpc.FormView, was, now, projected form.Snapshot) (form.Snapshot, bool) {
	if l.forms {
		return form.Snapshot{}, false
	}
	out := projected
	for _, e := range now.Diff(was).Entries() {
		r, rest := l.owner(e.Key)
		if r == nil {
			if strings.Contains(e.Key, ".") {
				return form.Snapshot{}, false
			}
		} else if rest == "" || strings.HasPrefix(rest, forksSegment[:len(forksSegment)-1]) || rest == "."+rowKindKey || rest == "."+childCountKey {
			return form.Snapshot{}, false
		} else if !l.kept(r) {
			continue
		}
		at := e.Key
		if r != nil {
			at = l.place(r.path) + rest
		}
		if e.IsRemoval() {
			out = out.DeletePath(at)
		} else {
			out = out.SetPath(at, e.New)
		}
	}
	return out, true
}

func rowHandle(snap form.Snapshot, path, label string) string {
	var handle string
	if raw, ok := snap.Get(path + "." + rowHandleKey); ok && json.Unmarshal(raw, &handle) == nil && handle != "" {
		return handle
	}
	return label
}

func heldBy(snap form.Snapshot, path string, handles map[string]string) string {
	var target string
	if raw, ok := snap.Get(path + "." + rowTargetKey); !ok || json.Unmarshal(raw, &target) != nil || target == "" {
		return unheldHolder
	}
	if h, ok := handles[target]; ok {
		return h
	}
	return ariaName(target)
}

func childCountOf(n *formNode) int {
	c := formChild(n, childCountKey)
	if c == nil || !c.leaf() {
		return 0
	}
	count, _ := strconv.Atoi(string(c.value))
	return count
}

func childCountText(n *formNode) string {
	if count := childCountOf(n); count > 0 {
		return " (" + strconv.Itoa(count) + ")"
	}
	return ""
}
