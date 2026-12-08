package angelus

import (
	"encoding/json"
	"runtime"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
)

func nestedUnderSystem(depth int) form.Patch {
	var b strings.Builder
	for range depth {
		b.WriteString(`{"k":`)
	}
	b.WriteString(`1`)
	for range depth {
		b.WriteString(`}`)
	}
	return form.Patch{Object: &form.ObjectPatch{Update: map[string]form.Patch{"system": {Object: &form.ObjectPatch{Set: map[string]form.Value{"tags": form.NewValue(json.RawMessage(b.String()))}}}}}}
}

func allocatedBy(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// The check for dotted member names under system walks a client's patch
// before any grant is judged, so its cost is the sender's to choose. It
// must grow with the patch, not with the patch times its depth.
func TestTheDottedMemberCheckCostsInProportionToThePatch(t *testing.T) {
	small, large := nestedUnderSystem(2000), nestedUnderSystem(8000)
	a := allocatedBy(func() { dottedUnderHarness(small, nil) })
	b := allocatedBy(func() { dottedUnderHarness(large, nil) })
	if a == 0 {
		a = 1
	}
	if ratio := float64(b) / float64(a); ratio > 8 {
		t.Fatalf("four times the depth allocated %.1f times as much (%d -> %d bytes)", ratio, a, b)
	}
}
