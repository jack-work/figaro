package store

import (
	"context"
	"testing"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
)

type studiedParentFixture struct {
	b       *XwalBackend
	f, p    string
	lastFor uint64
}

func stampOutput(t *testing.T, b *XwalBackend, aria string) arialog.Entry[message.Message] {
	t.Helper()
	log, err := b.OpenFigIR(aria)
	if err != nil {
		t.Fatal(err)
	}
	e, err := log.Append(arialog.Entry[message.Message]{Payload: message.Message{Role: message.RoleOutput}})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func studiedParent(t *testing.T) studiedParentFixture {
	t.Helper()
	checkpointEvery(t, 0, 5)
	b, err := NewXwalBackend(t.TempDir(), 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	f := newBoardForm(t, b)
	patchBoard(t, b, f, 0, 20)
	p := newWatchers(t, b, 1)[0]
	if _, err := b.StudyForm(p, f, nil); err != nil {
		t.Fatal(err)
	}
	b.SetObservedForms(p, []string{f})
	stampOutput(t, b, p)
	patchBoard(t, b, f, 20, 40)
	last := stampOutput(t, b, p)
	return studiedParentFixture{b: b, f: f, p: p, lastFor: last.StudyVersions[f]}
}

func requireReadableFrom(t *testing.T, b *XwalBackend, f string, after uint64) {
	t.Helper()
	b.dropForm(f)
	src, err := b.form(f)
	if err != nil {
		t.Fatal(err)
	}
	head := src.Read().Version
	if _, err := src.StateAt(after); err != nil {
		t.Fatalf("StateAt(%d) on %s (head %d, floor %d): %v", after, f, head, src.PatchFloor(), err)
	}
	if _, err := src.PatchesBetween(after, head); err != nil {
		t.Fatalf("PatchesBetween(%d,%d): %v", after, head, err)
	}
}

func cutWithoutReconcile(t *testing.T, b *XwalBackend, f string) {
	t.Helper()
	for key, n := range b.store.trunks.Nodes() {
		if n.Trunk != f || n.Kind != "form" {
			continue
		}
		floor, skip := b.retentionFloor(key)
		if skip {
			return
		}
		if _, err := b.store.trunks.RetainBelow(key, chanForm, floor, false); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAParentsReleaseKeepsAForksPinWhoseEntryIsNotWrittenYet(t *testing.T) {
	s := studiedParent(t)
	b := s.b
	_, c, err := b.Fork(s.p)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.releaseStudy(s.f, c); err != nil {
		t.Fatal(err)
	}
	patchBoard(t, b, s.f, 60, 200)
	settleCheckpoints(t, b, s.f)
	if _, err := b.DropForm(s.p, s.f); err != nil {
		t.Fatal(err)
	}
	if err := b.SettleDroppedStudy(s.p, s.f); err != nil {
		t.Fatal(err)
	}
	if _, ok := startOf(b, s.f, c); !ok {
		t.Fatal("the parent's release left the form unpinned while the fork declares it")
	}
	cutWithoutReconcile(t, b, s.f)
	requireReadableFrom(t, b, s.f, s.lastFor)
}

func TestAPurgeKeepsAForksPinWhoseEntryIsNotWrittenYet(t *testing.T) {
	s := studiedParent(t)
	b := s.b
	_, c, err := b.Fork(s.p)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.releaseStudy(s.f, c); err != nil {
		t.Fatal(err)
	}
	b.releaseStudies(s.p)
	if _, ok := startOf(b, s.f, c); !ok {
		t.Fatal("a purge of the parent left the form unpinned while the fork declares it")
	}
}

func TestAHuskStaysWhileAForkDeclaresIt(t *testing.T) {
	be, src, w, _ := studiedUnboundForm(t)
	if _, err := be.ApplyForm(src, setPatch(map[string]string{"tail": "owed"})); err != nil {
		t.Fatal(err)
	}
	if err := be.Remove(src, false); err != nil {
		t.Fatal(err)
	}
	_, c, err := be.Fork(w)
	if err != nil {
		t.Fatal(err)
	}
	if err := be.releaseStudy(src, c); err != nil {
		t.Fatal(err)
	}
	if _, err := be.DropForm(w, src); err != nil {
		t.Fatal(err)
	}
	if err := be.SettleDroppedStudy(w, src); err != nil {
		t.Fatal(err)
	}
	if n := be.CollectHusks(); n != 0 {
		t.Fatalf("the husk was collected while fork %s still declares it", c)
	}
	if _, err := be.Studied(src); err != nil {
		t.Fatalf("the fork is owed the tail and the death, but the husk is gone: %v", err)
	}
}

func TestAReconcileBetweenDeclareAndIndexLeavesTheStudyPinned(t *testing.T) {
	s := studiedParent(t)
	b := s.b
	w := newWatchers(t, b, 1)[0]
	head, err := b.FormVersion(s.f)
	if err != nil {
		t.Fatal(err)
	}
	at, err := b.FormAt(w)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.setStudies(w, []string{s.f}, studyKeysEdit{}, at.Version); err != nil {
		t.Fatal(err)
	}
	b.ReconcileStudyIndex()
	from, ok := startOf(b, s.f, w)
	if !ok || from > head {
		t.Fatalf("a declared study the sweep found unindexed got %d (present %v), want an entry at or below %d", from, ok, head)
	}
	if _, err := b.StudyForm(w, s.f, nil); err != nil {
		t.Fatal(err)
	}
	if again, _ := startOf(b, s.f, w); again != from {
		t.Fatalf("the study moved its pin from %d to %d", from, again)
	}
	if _, err := b.RetainForms(context.Background(), false, 0); err != nil {
		t.Fatal(err)
	}
	requireReadableFrom(t, b, s.f, from)
}

func TestTheHuskCollectorRepinsAForkTheIndexLost(t *testing.T) {
	be, src, w, _ := studiedUnboundForm(t)
	if err := be.Remove(src, false); err != nil {
		t.Fatal(err)
	}
	_, c, err := be.Fork(w)
	if err != nil {
		t.Fatal(err)
	}
	if err := be.releaseStudy(src, c); err != nil {
		t.Fatal(err)
	}
	if err := be.releaseStudy(src, w); err != nil {
		t.Fatal(err)
	}
	if n := be.CollectHusks(); n != 0 {
		t.Fatalf("the collector unlinked a husk two figaros still declare, with no index entry left")
	}
	if _, ok := startOf(be, src, c); !ok {
		t.Fatal("the collector did not re-pin the declared fork")
	}
}
