package cli

import (
	"encoding/json"
	"maps"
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
}

func (v *formView) kindProjection(snap form.Snapshot) form.Snapshot {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.kinded != nil && v.kinded.base == snap.RootNode().Stamp() && v.kinded.forms == v.topology.forms {
		return v.kinded.snap
	}
	projected := collapseKinds(v.view, snap, v.topology.forms)
	v.kinded = &kindProjection{base: snap.RootNode().Stamp(), forms: v.topology.forms, snap: projected}
	return projected
}

type kindProjection struct {
	base  form.Stamp
	forms bool
	snap  form.Snapshot
}

func collapseKinds(hint *rpc.FormView, snap form.Snapshot, forms bool) form.Snapshot {
	all := maps.Collect(snap.All())
	rows := map[string]*kindRow{}
	owner := make(map[string]string, len(all))
	for key := range all {
		segs := strings.Split(key, ".")
		deepest := ""
		for i := 1; i <= len(segs); i++ {
			if _, ok := rpc.MatchPath(hint.Rows, segs[:i]); ok {
				deepest = strings.Join(segs[:i], ".")
			}
		}
		owner[key] = deepest
		if deepest == "" {
			continue
		}
		if _, ok := rows[deepest]; !ok {
			rows[deepest] = &kindRow{path: deepest, label: deepest[strings.LastIndexByte(deepest, '.')+1:]}
		}
	}
	for path, r := range rows {
		r.parent = nearestRow(rows, path)
		if raw, ok := all[path+"."+rowKindKey]; ok {
			var kind string
			r.isForm = json.Unmarshal(raw, &kind) == nil && kind == formKindValue
		}
	}
	kept := func(r *kindRow) bool { return r.isForm == forms }
	placed := map[string]string{}
	var place func(path string) string
	place = func(path string) string {
		if p, ok := placed[path]; ok {
			return p
		}
		r := rows[path]
		up := r.parent
		for up != "" && !kept(rows[up]) {
			up = rows[up].parent
		}
		at := topRowPrefix + r.label
		if up != "" {
			at = place(up) + forksSegment + r.label
		}
		placed[path] = at
		return at
	}
	children := map[string]int{}
	for _, r := range rows {
		if !kept(r) {
			continue
		}
		up := r.parent
		for up != "" && !kept(rows[up]) {
			up = rows[up].parent
		}
		if up != "" {
			children[place(up)]++
		}
	}
	handles := map[string]string{}
	for path, r := range rows {
		if r.isForm {
			continue
		}
		var id string
		if raw, ok := all[path+"."+hint.RowAria]; ok && json.Unmarshal(raw, &id) == nil && id != "" {
			handles[id] = rowHandle(all, path, r.label)
		}
	}
	out := make(map[string]json.RawMessage, len(all))
	for key, raw := range all {
		row := owner[key]
		if row == "" {
			out[key] = raw
			continue
		}
		if !kept(rows[row]) {
			continue
		}
		out[place(row)+key[len(row):]] = raw
	}
	for path, r := range rows {
		if !kept(r) {
			continue
		}
		at := place(path)
		if n := children[at]; n > 0 {
			out[at+"."+childCountKey] = json.RawMessage(strconv.Itoa(n))
		}
		if forms {
			holder := heldBy(all, path, handles)
			raw, _ := json.Marshal(holder)
			out[at+"."+holderKey] = raw
		}
	}
	return form.FromMap(out)
}

func nearestRow(rows map[string]*kindRow, path string) string {
	segs := strings.Split(path, ".")
	for i := len(segs) - 1; i >= 1; i-- {
		if up := strings.Join(segs[:i], "."); rows[up] != nil {
			return up
		}
	}
	return ""
}

func rowHandle(all map[string]json.RawMessage, path, label string) string {
	var handle string
	if raw, ok := all[path+"."+rowHandleKey]; ok && json.Unmarshal(raw, &handle) == nil && handle != "" {
		return handle
	}
	return label
}

func heldBy(all map[string]json.RawMessage, path string, handles map[string]string) string {
	var target string
	if raw, ok := all[path+"."+rowTargetKey]; !ok || json.Unmarshal(raw, &target) != nil || target == "" {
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
