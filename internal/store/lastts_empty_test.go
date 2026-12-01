package store

import "testing"

func TestAnEmptyLogHeadIsRememberedUntilItsFirstWrite(t *testing.T) {
	b := newTTLBackend(t)
	id := mustNewAria(t, b)
	if ts := b.store.LastTS(id); ts != 0 {
		t.Skipf("a new aria already holds a stamped record (%d); nothing to remember", ts)
	}
	if ts := b.LastTS(id); ts != 0 {
		t.Fatalf("LastTS %d on an aria with no stamped record", ts)
	}
	b.mu.Lock()
	_, remembered := b.emptyTS[id]
	b.mu.Unlock()
	if !remembered {
		t.Fatal("an empty log head is read again on every list build")
	}
	setRuntimeKey(t, b, id, "mantra", "first")
	if ts := b.LastTS(id); ts == 0 {
		t.Fatal("the first write left LastTS at zero: the remembered empty head went stale")
	}
}
