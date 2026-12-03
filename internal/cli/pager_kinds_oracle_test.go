package cli

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/rand"
	"strconv"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
)

// collapseKindsByKeys is the projection as it was first written, key by key
// over the flattened snapshot; the tree walk must agree with it.
func collapseKindsByKeys(hint *rpc.FormView, snap form.Snapshot, forms bool) form.Snapshot {
	all := maps.Collect(snap.All())
	type row struct {
		path, label, parent string
		isForm              bool
	}
	rows := map[string]*row{}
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
		if deepest != "" && rows[deepest] == nil {
			rows[deepest] = &row{path: deepest, label: deepest[strings.LastIndexByte(deepest, '.')+1:]}
		}
	}
	nearest := func(path string) string {
		segs := strings.Split(path, ".")
		for i := len(segs) - 1; i >= 1; i-- {
			if up := strings.Join(segs[:i], "."); rows[up] != nil {
				return up
			}
		}
		return ""
	}
	for path, r := range rows {
		r.parent = nearest(path)
		if raw, ok := all[path+"."+rowKindKey]; ok {
			var kind string
			r.isForm = json.Unmarshal(raw, &kind) == nil && kind == formKindValue
		}
	}
	kept := func(r *row) bool { return r.isForm == forms }
	placed := map[string]string{}
	var place func(string) string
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
			handles[id] = rowHandle(snap, path, r.label)
		}
	}
	out := make(map[string]json.RawMessage, len(all))
	for key, raw := range all {
		r := owner[key]
		if r == "" {
			out[key] = raw
			continue
		}
		if !kept(rows[r]) {
			continue
		}
		out[place(r)+key[len(r):]] = raw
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
			raw, _ := json.Marshal(heldBy(snap, path, handles))
			out[at+"."+holderKey] = raw
		}
	}
	return form.FromMap(out)
}

func randomAriasList(rng *rand.Rand, rows int) form.Snapshot {
	keys := map[string]json.RawMessage{"peers": json.RawMessage("2")}
	str := func(s string) json.RawMessage { raw, _ := json.Marshal(s); return raw }
	var places []string
	for i := range rows {
		at := fmt.Sprintf("arias.n%d", i)
		if i > 0 && rng.Intn(3) > 0 {
			at = places[rng.Intn(len(places))] + fmt.Sprintf(".forks.n%d", i)
		}
		places = append(places, at)
		keys[at+".id"] = str(fmt.Sprintf("id%d", i))
		keys[at+".mantra"] = str(fmt.Sprintf("m%d", i))
		keys[at+".ctx"] = json.RawMessage(strconv.Itoa(i))
		if rng.Intn(4) == 0 {
			keys[at+".kind"] = str("form")
			keys[at+".name"] = str(fmt.Sprintf("form %d", i))
			if rng.Intn(2) == 0 {
				keys[at+".target"] = str(fmt.Sprintf("id%d", rng.Intn(rows)))
			}
		}
		if rng.Intn(5) == 0 {
			keys[at+".handle"] = str(fmt.Sprintf("h%d", i))
		}
	}
	return form.FromMap(keys)
}

func TestTheTreeWalkProjectsAsTheKeyByKeyProjectionDid(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	cases := []form.Snapshot{kindSnapshot()}
	for range 40 {
		cases = append(cases, randomAriasList(rng, 1+rng.Intn(60)))
	}
	for i, snap := range cases {
		for _, forms := range []bool{false, true} {
			got := maps.Collect(collapseKinds(ariasHint, snap, forms).All())
			want := maps.Collect(collapseKindsByKeys(ariasHint, snap, forms).All())
			if !maps.EqualFunc(got, want, func(a, b json.RawMessage) bool { return string(a) == string(b) }) {
				t.Fatalf("case %d forms=%v: the tree walk gives\n%v\nthe key-by-key projection\n%v", i, forms, keysOf(got), keysOf(want))
			}
		}
	}
}

// A delta that changes values inside rows is applied to the last projection
// instead of projecting the whole list again; whatever it changes, the result
// is what a whole projection of the new list gives.
func TestAProjectionFollowsADeltaAsAWholeProjectionWould(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	for c := range 30 {
		snap := randomAriasList(rng, 5+rng.Intn(50))
		v := &formView{view: ariasHint, topology: &pagerTopology{}}
		v.kindProjection(snap)
		for step := range 20 {
			keys := []string{}
			for k := range snap.All() {
				keys = append(keys, k)
			}
			k := keys[rng.Intn(len(keys))]
			switch rng.Intn(4) {
			case 0:
				snap = snap.DeletePath(k)
			case 1:
				snap = snap.SetPath(k[:strings.LastIndexByte(k+".", '.')]+".extra", json.RawMessage(`"x"`))
			default:
				raw, _ := json.Marshal(fmt.Sprintf("v%d-%d", c, step))
				snap = snap.SetPath(k, raw)
			}
			got := maps.Collect(v.kindProjection(snap).All())
			want := maps.Collect(collapseKindsByKeys(ariasHint, snap, false).All())
			if !maps.EqualFunc(got, want, func(a, b json.RawMessage) bool { return string(a) == string(b) }) {
				t.Fatalf("case %d step %d after %s: followed projection\n%v\nwhole projection\n%v", c, step, k, keysOf(got), keysOf(want))
			}
		}
	}
}

func TestAOneRowDeltaIsFollowedNotProjectedAgain(t *testing.T) {
	snap := syntheticAriasList(200, 4)
	v := &formView{view: ariasHint, topology: &pagerTopology{}}
	v.kindProjection(snap)
	first := v.kinded.layout
	raw, _ := json.Marshal("changed")
	v.kindProjection(snap.SetPath("arias.figaro-0001.mantra", raw))
	if v.kinded.layout != first {
		t.Fatal("a delta that changed one row's mantra projected the whole list again")
	}
}
