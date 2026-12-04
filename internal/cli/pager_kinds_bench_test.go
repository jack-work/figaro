package cli

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jack-work/figaro/api/form"
)

func syntheticAriasList(rows, forms int) form.Snapshot {
	keys := map[string]json.RawMessage{}
	str := func(s string) json.RawMessage { raw, _ := json.Marshal(s); return raw }
	put := func(at, id, mantra string, n int) {
		keys[at+".id"] = str(id)
		keys[at+".state"] = str("dormant")
		keys[at+".mantra"] = str(mantra)
		keys[at+".ctx"] = json.RawMessage(fmt.Sprint(1000 + n))
		keys[at+".ctx_limit"] = json.RawMessage("1000000")
		keys[at+".active_at"] = json.RawMessage(fmt.Sprint(1796000000000 + n))
		keys[at+".recency"] = json.RawMessage(fmt.Sprint(1796000000000 + n))
		keys[at+".cwd"] = str("/var/tmp/somewhere/deep/enough")
		keys[at+".reaps_at"] = json.RawMessage(fmt.Sprint(1797000000000 + n))
	}
	var places []string
	for i := range rows {
		id := fmt.Sprintf("%032x", i)
		at := fmt.Sprintf("arias.figaro-%04d", i)
		if i >= rows/3 {
			at = places[(i*7)%len(places)] + fmt.Sprintf(".forks.figaro-%04d", i)
		}
		places = append(places, at)
		put(at, id, fmt.Sprintf("a mantra of a few words for row %d", i), i)
	}
	for i := range forms {
		at := fmt.Sprintf("arias.role-%02d", i)
		keys[at+".id"] = str(fmt.Sprintf("form%028x", i))
		keys[at+".state"] = str("form")
		keys[at+".kind"] = str("form")
		keys[at+".name"] = str(fmt.Sprintf("Role %d", i))
		keys[at+".target"] = str(fmt.Sprintf("%032x", i))
		keys[at+".active_at"] = json.RawMessage("1796000000000")
	}
	return form.FromMap(keys)
}

// What the figaros-only list costs the pager on an @arias the size of a
// real host's: projecting the whole list, decoding the cached copy, and
// projecting again after a delta that changes one row's mantra.
func BenchmarkAriasListProjection(b *testing.B) {
	snap := syntheticAriasList(1339, 16)
	b.Run("project-whole", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			collapseKinds(ariasHint, snap, false)
		}
	})
	raw, _ := json.Marshal(cachedForm{Incarnation: 7, Version: 40, Snapshot: snap, View: ariasHint})
	b.Run("decode-cache", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(raw)))
		for i := 0; i < b.N; i++ {
			var held cachedForm
			if err := json.Unmarshal(raw, &held); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("project-after-one-row-changes", func(b *testing.B) {
		b.ReportAllocs()
		v := &formView{view: ariasHint, topology: &pagerTopology{}}
		v.kindProjection(snap)
		mantra, _ := json.Marshal("changed")
		next := snap
		for i := 0; i < b.N; i++ {
			mantra, _ = json.Marshal(fmt.Sprintf("changed %d", i))
			next = next.SetPath("arias.figaro-0001.mantra", mantra)
			v.kindProjection(next)
		}
	})
}
