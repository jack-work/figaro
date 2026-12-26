package formdelta

import (
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/store"
)

type longSleep struct {
	be                *store.XwalBackend
	aria, src         string
	patches, perPatch int
	allocs            uint64
	healed            time.Duration
}

func sleepThrough(t *testing.T, patches, perPatch int) *longSleep {
	t.Helper()
	be, aria, src := studiedLog(t, 1)
	s := &longSleep{be: be, aria: aria, src: src, patches: patches, perPatch: perPatch}
	log, err := be.OpenFigIR(aria)
	if err != nil {
		t.Fatal(err)
	}
	if err := Materialize(be, aria, log.Read()); err != nil {
		t.Fatal(err)
	}
	for i := range patches {
		set := map[string]string{}
		for j := range perPatch {
			set[fmt.Sprintf("comment_%d.k%d", i, j)] = `"said"`
		}
		if _, err := be.ApplyForm(src, patchOf(set)); err != nil {
			t.Fatal(err)
		}
	}
	e := appendRecord(t, log, message.RoleInput)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	start := time.Now()
	if err := RecordDelivered(be, aria, log, e); err != nil {
		t.Fatal(err)
	}
	s.healed = time.Since(start)
	runtime.ReadMemStats(&after)
	s.allocs = after.Mallocs - before.Mallocs
	row, ok := rowAt(t, be, aria, e.LT)
	if !ok || len(row) < patches*perPatch {
		t.Fatalf("the row of the long window holds %d keys (found %v), %d were written", len(row), ok, patches*perPatch)
	}
	return s
}

func (s *longSleep) perEntry() uint64 { return s.allocs / uint64(s.patches*s.perPatch) }

func (s *longSleep) weighing(t *testing.T) time.Duration {
	t.Helper()
	src, err := s.be.Studied(s.src)
	if err != nil {
		t.Fatal(err)
	}
	ps, err := src.PatchesBetween(src.Version()-uint64(s.patches), src.Version())
	if err != nil || len(ps) != s.patches {
		t.Fatalf("%d patches of %d: %v", len(ps), s.patches, err)
	}
	start := time.Now()
	store.CountStudyChanges(ps, nil, func() (form.Snapshot, error) { return src.StateAt(src.Version() - uint64(s.patches)) })
	return time.Since(start)
}

// The first prompt after a long sleep writes the row of the whole window, and
// a missing row is healed by the same call, there under the one lock of the
// provider. The count of allocations stands for the keys looked at: a form id
// has 33 bytes, so comparing one told path with the form's prefix allocates
// once. An entry costs 110 to 170 of them here whatever the window; by the walk
// over everything told it was 2,268 in 4,300 patches and 4,469 in 8,600. A
// compiler that stops allocating there takes this row's teeth;
// TestALongWindowIsFoldedInTheTimeOfItsEntries then still bites.
func TestTheRowOfALongSleepCostsItsEntries(t *testing.T) {
	const allocsPerEntry = 500
	for _, s := range []*longSleep{sleepThrough(t, 4300, 2), sleepThrough(t, 8600, 2), sleepThrough(t, 3000, 5)} {
		t.Logf("%d patches over %d keys: healed in %v, of it weighed in %v, %d allocations, %d for each entry",
			s.patches, s.patches*s.perPatch, s.healed, s.weighing(t), s.allocs, s.perEntry())
		if s.perEntry() > allocsPerEntry {
			t.Errorf("%d patches over %d keys: %d allocations for each entry", s.patches, s.patches*s.perPatch, s.perEntry())
		}
	}
}
