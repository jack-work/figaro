package store

import (
	"slices"
	"testing"

	"github.com/jack-work/figaro/api/form"
)

func studiedUnboundForm(t *testing.T) (*XwalBackend, string, string, uint64) {
	t.Helper()
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { be.Close() })
	src, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "doomed"}))
	if err != nil {
		t.Fatal(err)
	}
	w := newWatchers(t, be, 1)[0]
	if _, err := be.StudyForm(w, src, nil); err != nil {
		t.Fatal(err)
	}
	at, err := be.FormAt(src)
	if err != nil {
		t.Fatal(err)
	}
	return be, src, w, at.Version
}

func requireOwed(t *testing.T, be *XwalBackend, src string, after uint64) {
	t.Helper()
	s, err := be.Studied(src)
	if err != nil {
		t.Fatalf("a studied form's husk is unreadable: %v", err)
	}
	ps, err := s.PatchesBetween(after, s.Version())
	if err != nil {
		t.Fatal(err)
	}
	tail, dead := false, false
	for _, vp := range ps {
		if raw, ok := vp.Patch.Entry("tail"); ok && string(raw.New) == `"owed"` {
			tail = true
		}
		if raw, ok := vp.Patch.Entry(form.KeyLibrettoAlive); ok && string(raw.New) == "false" {
			dead = true
		}
		if _, ok := vp.Patch.Entry(TombstoneKey); ok {
			t.Fatal("the tombstone reached a studier as a key")
		}
	}
	if !tail || !dead {
		t.Fatalf("after %d the studier is owed the tail (%v) and the death (%v): %+v", after, tail, dead, ps)
	}
}

func TestADeleteMidStudyKeepsTheUndeliveredTailAndTheDeath(t *testing.T) {
	be, src, _, delivered := studiedUnboundForm(t)
	if _, err := be.ApplyForm(src, setPatch(map[string]string{"tail": "owed"})); err != nil {
		t.Fatal(err)
	}
	if err := be.Remove(src, false); err != nil {
		t.Fatal(err)
	}
	requireOwed(t, be, src, delivered)
	for _, n := range be.Nodes() {
		if n.ID == src {
			t.Fatal("a husk is listed")
		}
	}
	other := newWatchers(t, be, 1)[0]
	if _, err := be.StudyForm(other, src, nil); err == nil {
		t.Fatal("a new study of a deleted form was accepted")
	}
}

func TestAHuskOutlivesARestartWhileItsStudierSleeps(t *testing.T) {
	dir := t.TempDir()
	be, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	src, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "doomed"}))
	if err != nil {
		t.Fatal(err)
	}
	w := newWatchers(t, be, 1)[0]
	if _, err := be.StudyForm(w, src, nil); err != nil {
		t.Fatal(err)
	}
	at, _ := be.FormAt(src)
	if _, err := be.ApplyForm(src, setPatch(map[string]string{"tail": "owed"})); err != nil {
		t.Fatal(err)
	}
	if err := be.Remove(src, false); err != nil {
		t.Fatal(err)
	}
	be.Close()
	again, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if n := again.CollectHusks(); n != 0 {
		t.Fatalf("a husk with a sleeping studier was collected (%d)", n)
	}
	requireOwed(t, again, src, at.Version)
}

func TestAForkAfterTheDeleteInheritsTheHusk(t *testing.T) {
	be, src, w, delivered := studiedUnboundForm(t)
	if _, err := be.ApplyForm(src, setPatch(map[string]string{"tail": "owed"})); err != nil {
		t.Fatal(err)
	}
	if err := be.Remove(src, false); err != nil {
		t.Fatal(err)
	}
	_, child, err := be.Fork(w)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.DropForm(w, src); err != nil {
		t.Fatal(err)
	}
	if n := be.CollectHusks(); n != 0 {
		t.Fatal("the husk went while the fork still studies it")
	}
	requireOwed(t, be, src, delivered)
	if _, err := be.DropForm(child, src); err != nil {
		t.Fatal(err)
	}
	if n := be.CollectHusks(); n != 0 {
		t.Fatal("the husk went before the dropped studies' rows were kept")
	}
	for _, id := range []string{w, child} {
		if err := be.SettleDroppedStudy(id, src); err != nil {
			t.Fatal(err)
		}
	}
	if n := be.CollectHusks(); n != 1 {
		t.Fatalf("collected %d husks after the last drop, want 1", n)
	}
	if _, err := be.Studied(src); err == nil {
		t.Fatal("a collected husk is still readable")
	}
}

func TestAnUnstudiedFormIsUnlinkedAtOnce(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	src, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "x"}))
	if err != nil {
		t.Fatal(err)
	}
	if err := be.Remove(src, false); err != nil {
		t.Fatal(err)
	}
	if _, err := be.Studied(src); err == nil {
		t.Fatal("a form nobody studied was kept after its delete")
	}
}

func TestADeleteKeepsTheHuskOfAStudyDeclaredButNotIndexed(t *testing.T) {
	be, src, w, delivered := studiedUnboundForm(t)
	if err := be.releaseStudy(src, w); err != nil {
		t.Fatal(err)
	}
	if _, err := be.ApplyForm(src, setPatch(map[string]string{"tail": "owed"})); err != nil {
		t.Fatal(err)
	}
	if err := be.Remove(src, false); err != nil {
		t.Fatal(err)
	}
	if _, err := be.Studied(src); err != nil {
		t.Fatalf("a declared studier is owed the tail after %d and the death, but the delete unlinked the form: %v", delivered, err)
	}
	if _, ok := startOf(be, src, w); !ok {
		t.Fatal("the delete kept the husk but left the declared studier unpinned")
	}
	requireOwed(t, be, src, delivered)
}

func TestAHuskIsNotMatchedByItsIDPrefix(t *testing.T) {
	be, src, _, _ := studiedUnboundForm(t)
	if err := be.Remove(src, false); err != nil {
		t.Fatal(err)
	}
	if _, err := be.Studied(src); err != nil {
		t.Fatalf("the studied form left no husk: %v", err)
	}
	if got := be.MatchID(src[:6], -1); slices.Contains(got, src) {
		t.Fatalf("a husk still matches its id prefix: %v", got)
	}
	for tries := 0; ; tries++ {
		live, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "alive"}))
		if err != nil {
			t.Fatal(err)
		}
		if live > src {
			break
		}
		if tries == 64 {
			t.Skip("no live form sorted after the husk")
		}
	}
	all := be.MatchID("@", -1)
	if got := be.MatchID("@", len(all)); len(got) != len(all) || slices.Contains(got, src) {
		t.Fatalf("a limited match spent its limit on a husk: %v, want %v", got, all)
	}
}

func TestACollectorPassScansTheBoundFormsOnce(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { be.Close() })
	w := newWatchers(t, be, 1)[0]
	var husks []string
	for i := 0; i < 5; i++ {
		src, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "doomed"}))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := be.StudyForm(w, src, nil); err != nil {
			t.Fatal(err)
		}
		if err := be.Remove(src, false); err != nil {
			t.Fatal(err)
		}
		husks = append(husks, src)
	}
	for _, src := range husks {
		if _, err := be.DropForm(w, src); err != nil {
			t.Fatal(err)
		}
		if err := be.SettleDroppedStudy(w, src); err != nil {
			t.Fatal(err)
		}
	}
	scans := 0
	be.scanningDeclarations = func() { scans++ }
	if n := be.CollectHusks(); n != len(husks) {
		t.Fatalf("collected %d of %d unstudied husks", n, len(husks))
	}
	if scans > 1 {
		t.Fatalf("one collector pass over %d husks scanned every bound form %d times", len(husks), scans)
	}
}
