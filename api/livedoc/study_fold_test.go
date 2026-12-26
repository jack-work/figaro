package livedoc

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
)

// foldPatchByWalk is FoldStudy as it stood before the index: every patch walks
// everything told so far. It is the judge of what a window must come to.
func foldPatchByWalk(deltas map[string]FormDelta, fid string, kind FormKind, keys []string, p form.Patch) {
	supersedeByWalk(deltas, fid, keys, p)
	for _, ent := range p.Entries() {
		k, v := ent.Key, ent.New
		if ent.IsRemoval() {
			continue
		}
		if k == form.KeyLibrettoAlive {
			if strings.TrimSpace(string(v)) == "false" {
				d := FormDelta{Kind: kind, Event: FormDeleted, Form: fid}
				if to, ok := p.Entry(form.KeyMovedTo); ok && !to.IsRemoval() {
					d.Value = to.New
				}
				deltas[fid] = d
			}
			continue
		}
		if k == form.KeyMovedTo || !form.StudyKeyShown(k, keys) {
			continue
		}
		putByWalk(deltas, fid+"."+k, FormDelta{Value: v, Prev: ent.Old, Kind: kind, Event: FormSet, Form: fid})
	}
	for _, ent := range p.Entries() {
		if !ent.IsRemoval() {
			continue
		}
		k := ent.Key
		if k == form.KeyLibrettoAlive || !form.StudyKeyShown(k, keys) {
			continue
		}
		putByWalk(deltas, fid+"."+k, FormDelta{Prev: ent.Old, Kind: kind, Event: FormRemoved, Form: fid})
	}
}

func supersedeByWalk(deltas map[string]FormDelta, fid string, keys []string, p form.Patch) {
	if len(deltas) == 0 {
		return
	}
	touched := map[string]bool{}
	for _, ent := range p.Entries() {
		if form.StudyKeyShown(ent.Key, keys) {
			touched[ent.Key] = true
		}
	}
	for path, d := range deltas {
		key, ok := strings.CutPrefix(path, fid+".")
		if ok && !d.Superseded && UnderAny(key, touched) {
			d.Superseded = true
			deltas[path] = d
		}
	}
}

func putByWalk(deltas map[string]FormDelta, key string, d FormDelta) {
	if prior, ok := deltas[key]; ok {
		d.Prev = prior.Prev
	}
	deltas[key] = d
}

func patchTo(set map[string]string, removed ...string) form.Patch {
	raw := map[string]json.RawMessage{}
	for k, v := range set {
		raw[k] = json.RawMessage(v)
	}
	return form.Build(form.Snapshot{}, raw, removed)
}

func requireSameTelling(t *testing.T, name string, got, want map[string]FormDelta) {
	t.Helper()
	if reflect.DeepEqual(got, want) {
		return
	}
	for path := range want {
		if !reflect.DeepEqual(got[path], want[path]) {
			t.Fatalf("%s: %s is told as %+v, by the walk %+v", name, path, got[path], want[path])
		}
	}
	t.Fatalf("%s: %d paths told, by the walk %d", name, len(got), len(want))
}

func TestAWindowIsFoldedAsByTheWalk(t *testing.T) {
	windows := []struct {
		name string
		ps   []form.Patch
		over []string
	}{
		{"told again after a mark, then its highest ancestor", []form.Patch{
			patchTo(map[string]string{"a.b.c.d": `1`}), patchTo(map[string]string{"a.b.c": `2`}),
			patchTo(map[string]string{"a.b.c.d": `3`}), patchTo(map[string]string{"a": `4`}),
		}, []string{"a.b.c", "a.b.c.d"}},
		{"told again after a mark, then the ancestor between", []form.Patch{
			patchTo(map[string]string{"a.b.c.d": `1`}), patchTo(map[string]string{"a": `2`}),
			patchTo(map[string]string{"a.b.c.d": `3`}), patchTo(map[string]string{"a.b": `4`}),
		}, []string{"a.b.c.d"}},
		{"parent removed, set below, parent again", []form.Patch{
			patchTo(nil, "p"), patchTo(map[string]string{"p.x": `1`, "p.y.z": `2`}), patchTo(map[string]string{"p": `3`}),
		}, []string{"p.x", "p.y.z"}},
		{"parent removed, set below, parent removed again", []form.Patch{
			patchTo(nil, "p"), patchTo(map[string]string{"p.x": `1`}), patchTo(nil, "p"), patchTo(map[string]string{"p.x": `2`}),
		}, nil},
	}
	for _, w := range windows {
		want := map[string]FormDelta{}
		for _, p := range w.ps {
			foldPatchByWalk(want, "@s", FormStudied, nil, p)
		}
		var over []string
		for path, d := range want {
			if d.Superseded {
				over = append(over, strings.TrimPrefix(path, "@s."))
			}
		}
		slices.Sort(over)
		if !slices.Equal(over, w.over) {
			t.Fatalf("%s: the walk marks %v, the case says %v", w.name, over, w.over)
		}
		for cut := range len(w.ps) + 1 {
			got := map[string]FormDelta{}
			FoldStudy(got, "@s", FormStudied, nil, w.ps[:cut]...)
			FoldStudy(got, "@s", FormStudied, nil, w.ps[cut:]...)
			requireSameTelling(t, fmt.Sprintf("%s, a second call from patch %d", w.name, cut), got, want)
		}
	}
}

func TestRandomWindowsAreFoldedAsByTheWalk(t *testing.T) {
	keys := []string{
		"p", "q", "q.a", "q.b", "q.b.c", "q.b.c.e", "q.b.c.e.f", "q.b.d", "qq.a", "r.s", "r.s.t", "z",
		"system.x", form.KeyLibrettoAlive, form.KeyMovedTo,
	}
	values := []string{`1`, `null`, `[1,2]`, `"s"`, `false`, `{}`, `{"a":1}`, `{"x":1,"y":{"z":2}}`, `{"c":{"e":{"f":7}}}`}
	const draws = 6000
	marked, again, seeded := 0, 0, 0
	for seed := range int64(draws) {
		r := rand.New(rand.NewSource(seed))
		var listed []string
		switch seed % 5 {
		case 3:
			listed = []string{"q.b", "z"}
		case 4:
			listed = []string{"q.*", "r"}
		}
		fids := []string{"@s", "@t"}
		held := map[string]form.Snapshot{}
		got, want := map[string]FormDelta{}, map[string]FormDelta{}
		for call := range r.Intn(4) + 1 {
			fid := fids[r.Intn(len(fids))]
			var window []form.Patch
			for range r.Intn(9) {
				set := map[string]json.RawMessage{}
				var drops []string
				for range r.Intn(3) + 1 {
					k := keys[r.Intn(len(keys))]
					if r.Intn(3) == 0 {
						drops = append(drops, k)
					} else {
						set[k] = json.RawMessage(values[r.Intn(len(values))])
					}
				}
				p := form.Build(held[fid], set, drops)
				if r.Intn(4) > 0 {
					held[fid], p = held[fid].ApplyEffective(p)
				}
				window = append(window, p)
			}
			if call > 0 && len(got) > 0 && len(window) > 0 {
				seeded++
			}
			FoldStudy(got, fid, FormStudied, listed, window...)
			for _, p := range window {
				was := map[string]bool{}
				for path, d := range want {
					was[path] = d.Superseded
				}
				foldPatchByWalk(want, fid, FormStudied, listed, p)
				for path, d := range want {
					if d.Superseded && !was[path] {
						marked++
					}
					if !d.Superseded && was[path] {
						again++
					}
				}
			}
			requireSameTelling(t, fmt.Sprintf("seed %d, call %d", seed, call), got, want)
		}
	}
	t.Logf("%d draws: %d keys marked, %d told again after a mark, %d calls on deltas already told", draws, marked, again, seeded)
	if marked < draws/2 || again < draws/20 || seeded < draws/2 {
		t.Fatalf("the draws do not reach the marks: %d marked, %d again, %d seeded", marked, again, seeded)
	}
}

// The walk costs patches times keys, 22 million here; the index costs the
// entries of the patches. The two are timed side by side, so a busy machine
// slows both, and a walk that allocates nothing is seen as well.
func TestALongWindowIsFoldedInTheTimeOfItsEntries(t *testing.T) {
	const patches, perPatch = 3000, 5
	var window []form.Patch
	for i := range patches {
		set := map[string]string{}
		for j := range perPatch {
			set[fmt.Sprintf("c%d.k%d", i, j)] = `"v"`
		}
		window = append(window, patchTo(set))
	}
	fid := "@" + strings.Repeat("a", 32)
	got, want := map[string]FormDelta{}, map[string]FormDelta{}
	start := time.Now()
	FoldStudy(got, fid, FormStudied, nil, window...)
	took := time.Since(start)
	start = time.Now()
	for _, p := range window {
		foldPatchByWalk(want, fid, FormStudied, nil, p)
	}
	walked := time.Since(start)
	t.Logf("%d patches over %d keys: %v, by the walk %v", patches, len(got), took, walked)
	requireSameTelling(t, "the long window", got, want)
	if took > walked/4 {
		t.Fatalf("a window of %d patches took %v, by the walk %v: every patch looks at every key told", patches, took, walked)
	}
}
