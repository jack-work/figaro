package store

import "testing"

// An aria with no stamped record answers zero from the trunk's counter after
// one probe: a list build asks again and again, and must not reread the log
// heads each time. The counter is advanced by every append on every channel,
// so the first write shows at once.
func TestAnEmptyLogHeadIsProbedOnceAndItsFirstWriteShows(t *testing.T) {
	b := newTTLBackend(t)
	id := mustNewAria(t, b)
	if ts := b.store.LastTS(id); ts != 0 {
		t.Skipf("a new aria already holds a stamped record (%d); nothing to probe", ts)
	}
	if ts := b.LastTS(id); ts != 0 {
		t.Fatalf("LastTS %d on an aria with no stamped record", ts)
	}
	if allocs := testing.AllocsPerRun(50, func() { b.LastTS(id) }); allocs > 2 {
		t.Fatalf("LastTS of an empty log head allocates %.0f objects per call: it probes the log heads again", allocs)
	}
	setRuntimeKey(t, b, id, "mantra", "first")
	if ts := b.LastTS(id); ts == 0 {
		t.Fatal("the first write left LastTS at zero")
	}
}
