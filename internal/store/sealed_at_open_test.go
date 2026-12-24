package store

import (
	"testing"
	"time"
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

func TestAHuskWhoseSealWasLostIsSealedAgainAndCollected(t *testing.T) {
	for _, studied := range []bool{false, true} {
		dir := t.TempDir()
		b, err := NewXwalBackend(dir, 0)
		if err != nil {
			t.Fatal(err)
		}
		src, _, err := b.CreateForm("", setPatch(map[string]string{"brief": "doomed"}))
		if err != nil {
			t.Fatal(err)
		}
		if studied {
			if _, err := b.StudyForm(newWatchers(t, b, 1)[0], src, nil); err != nil {
				t.Fatal(err)
			}
		}
		b.Close()
		if err := writeJSON(b.metaPath(src), &AriaMeta{TombstonedAtMS: time.Now().UnixMilli(), Husk: true, MetaVersion: CurrentMetaVersion}); err != nil {
			t.Fatal(err)
		}
		if b, err = NewXwalBackend(dir, 0); err != nil {
			t.Fatal(err)
		}
		defer b.Close()
		b.ReconcileStudyIndex()
		b.CollectHusks()
		_, here := b.store.trunks.Kind(src)
		if here != studied {
			t.Fatalf("studied %v: the husk is here %v", studied, here)
		}
		if !here {
			continue
		}
		if f, err := b.form(src); err != nil || !f.Tombstoned() {
			t.Fatalf("a studied husk whose seal was lost still takes writes (%v)", err)
		}
	}
}

// A member that a delete had sealed before the move keeps that seal, and says
// deleted, not moved. The departure is what tells the finisher to leave it.
func TestAMemberSealedForADeleteIsLeftToTheMoveItStandsIn(t *testing.T) {
	dir := t.TempDir()
	b, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	a, child, _ := movingPair(t, b)
	if _, err := b.sealDeleted(child, false, 0); err != nil {
		t.Fatal(err)
	}
	c, token := exportedForMove(t, b, a)
	if err := b.moves.Depart(Departure{Token: token, To: "elsewhere", Component: c}); err != nil {
		t.Fatal(err)
	}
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
	b.ReconcileStudyIndex()
	b.CollectHusks()
	if _, here := b.store.trunks.Kind(child); !here {
		t.Fatal("a member sealed for a delete was taken out of a departing component")
	}
	if err := b.RemoveMoved(c, token, b.StudiersOfEach(ids)); err != nil {
		t.Fatalf("the settle is refused: %v", err)
	}
}

// The burial mark and the seal are two files. A stop can keep the mark of a
// form that was to be unlinked and lose its seal: it is hidden, and nobody else
// looks for it.
func TestABuriedFormWhoseSealWasLostIsCollected(t *testing.T) {
	dir := t.TempDir()
	b, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	src, _, err := b.CreateForm("", setPatch(map[string]string{"brief": "doomed"}))
	if err != nil {
		t.Fatal(err)
	}
	b.Close()
	if err := writeJSON(b.metaPath(src), &AriaMeta{TombstonedAtMS: time.Now().UnixMilli(), MetaVersion: CurrentMetaVersion}); err != nil {
		t.Fatal(err)
	}
	if b, err = NewXwalBackend(dir, 0); err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	b.ReconcileStudyIndex()
	if n := b.CollectHusks(); n != 1 {
		t.Fatalf("collected %d, want the form that was deleted", n)
	}
	if _, here := b.store.trunks.Kind(src); here {
		t.Fatal("a deleted form keeps its files for good")
	}
}
