package store

import (
	"testing"
)

// The open's finisher unlinks one node at a time and cannot take a component:
// a member it took alone would leave a move that never settles.
func TestAMoveCutAfterItsBurialIsFinishedByItsSettleNotByTheOpen(t *testing.T) {
	dir := t.TempDir()
	b, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	a, child, _ := movingPair(t, b)
	c, token := exportedForMove(t, b, a)
	ids := c.TrunkIDs()
	told := b.StudiersOfEach(ids)
	for _, id := range ids {
		if err := b.sealMoved(id, told[id]); err != nil {
			t.Fatal(err)
		}
	}
	b.buryAs(movedAway, ids, false)
	b.Close()
	if b, err = NewXwalBackend(dir, 0); err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	for _, id := range []string{a, child} {
		if _, here := b.store.trunks.Kind(id); !here {
			t.Fatalf("the open unlinked %s out of a component that moves", id)
		}
	}
	if err := b.RemoveMoved(c, token, b.StudiersOfEach(ids)); err != nil {
		t.Fatalf("the settle after the cut is refused: %v", err)
	}
	for _, id := range []string{a, child} {
		if _, here := b.store.trunks.Kind(id); here {
			t.Fatalf("%s stayed at the old home", id)
		}
	}
}
