package form

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"slices"
	"sort"
	"testing"
)

func changedPathsByFullWalk(before, after Snapshot) []string {
	was := map[string]json.RawMessage{}
	for k, v := range before.All() {
		was[k] = v
	}
	var out []string
	for k, v := range after.All() {
		if old, ok := was[k]; !ok || !bytes.Equal(old, v) {
			out = append(out, k)
		}
		delete(was, k)
	}
	for k := range was {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func randomFormKey(r *rand.Rand) string {
	segs := []string{"a", "b", "c", "ent", "gh", "x.y"}
	n := 1 + r.Intn(3)
	k := segs[r.Intn(len(segs))]
	for i := 1; i < n; i++ {
		k += "." + segs[r.Intn(len(segs))]
	}
	return k
}

func randomFormValue(r *rand.Rand) json.RawMessage {
	switch r.Intn(6) {
	case 0:
		return json.RawMessage(fmt.Sprintf("%d", r.Intn(3)))
	case 1:
		return json.RawMessage(fmt.Sprintf("%q", []string{"s", "t", ""}[r.Intn(3)]))
	case 2:
		return json.RawMessage(`[1,2]`)
	case 3:
		return json.RawMessage(`{}`)
	case 4:
		return json.RawMessage(fmt.Sprintf(`{"p":%d,"q":{"r":"%d"}}`, r.Intn(2), r.Intn(2)))
	}
	return json.RawMessage(`null`)
}

func TestChangedPathsAgreesWithAFullWalk(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	for trial := 0; trial < 4000; trial++ {
		base := Snapshot{}
		for i := r.Intn(12); i > 0; i-- {
			base = base.SetPath(randomFormKey(r), randomFormValue(r))
		}
		set := map[string]json.RawMessage{}
		for i := r.Intn(4); i > 0; i-- {
			set[randomFormKey(r)] = randomFormValue(r)
		}
		var remove []string
		for i := r.Intn(3); i > 0; i-- {
			remove = append(remove, randomFormKey(r))
		}
		var p Patch
		if r.Intn(3) == 0 {
			p = Build(Snapshot{}, set, remove)
		} else {
			p = Build(base, set, remove)
		}
		after := base.Apply(p)
		got, want := ChangedPaths(base, after), changedPathsByFullWalk(base, after)
		if !slices.Equal(got, want) {
			t.Fatalf("trial %d: patch %s\nbefore %s\nafter  %s\ngot  %v\nwant %v", trial, asJSON(p), asJSON(base), asJSON(after), got, want)
		}
	}
}

func largeEntityForm(entities, fields int) Snapshot {
	var s Snapshot
	for e := 0; e < entities; e++ {
		for f := 0; f < fields; f++ {
			s = s.SetPath(fmt.Sprintf("ent.i%05d.f%02d", e, f), json.RawMessage(fmt.Sprintf(`"value %d %d"`, e, f)))
		}
	}
	return s
}

// A write to a 40,000-key form compared the whole form twice per patch, about
// 65 ms each on the 12-06 repro; the change itself is three keys.
func TestChangedPathsCostFollowsTheChangeNotTheForm(t *testing.T) {
	base := largeEntityForm(2000, 20)
	p := Build(Snapshot{}, map[string]json.RawMessage{
		"ent.i01234.f03": json.RawMessage(`"moved"`),
		"ent.i01234.f07": json.RawMessage(`"moved"`),
		"ent.i01999.f19": json.RawMessage(`"moved"`),
	}, nil)
	after := base.Apply(p)
	var got []string
	allocs := testing.AllocsPerRun(20, func() { got = ChangedPaths(base, after) })
	want := []string{"ent.i01234.f03", "ent.i01234.f07", "ent.i01999.f19"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if allocs > 200 {
		t.Fatalf("ChangedPaths on a 3-key change to a 40,000-key form made %.0f allocations; it should walk only what changed", allocs)
	}
}

func BenchmarkChangedPathsLargeForm(b *testing.B) {
	base := largeEntityForm(2000, 20)
	after := base.Apply(Build(Snapshot{}, map[string]json.RawMessage{"ent.i01234.f03": json.RawMessage(`"moved"`)}, nil))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ChangedPaths(base, after)
	}
}

func asJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
