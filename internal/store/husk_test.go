package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/internal/hierarchy"
	"github.com/jack-work/figaro/internal/hierarchy/hierarchytest"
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
	again.ReconcileStudyIndex()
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

func TestADeclarationWithoutARegistrationIsIndexedByTheReconcileNotTheDelete(t *testing.T) {
	for _, reconcile := range []bool{true, false} {
		t.Run(fmt.Sprintf("reconciled %v", reconcile), func(t *testing.T) {
			be, src, w, delivered := studiedUnboundForm(t)
			if err := be.releaseStudy(src, w); err != nil {
				t.Fatal(err)
			}
			if _, err := be.ApplyForm(src, setPatch(map[string]string{"tail": "owed"})); err != nil {
				t.Fatal(err)
			}
			if reconcile {
				be.ReconcileStudyIndex()
			}
			if err := be.Remove(src, false); err != nil {
				t.Fatal(err)
			}
			_, err := be.Studied(src)
			if !reconcile {
				if err == nil {
					t.Fatal("the delete kept a husk for a declaration it was not to read")
				}
				return
			}
			if err != nil {
				t.Fatalf("a declared studier is owed the tail after %d and the death, but the delete unlinked the form: %v", delivered, err)
			}
			if _, ok := startOf(be, src, w); !ok {
				t.Fatal("the delete kept the husk but left the declared studier unpinned")
			}
			requireOwed(t, be, src, delivered)
		})
	}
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

func requireNoDanglingStudy(t *testing.T, be *XwalBackend, w, src string) {
	t.Helper()
	snap, err := be.FormState(w)
	if err != nil {
		t.Fatal(err)
	}
	declared := slices.Contains(studiesOf(snap), src)
	_, readable := be.Studied(src)
	if declared && readable != nil {
		t.Fatalf("the studier declares %s, but the delete unlinked it: %v", src, readable)
	}
}

func racingStudyDelete(t *testing.T) (*XwalBackend, string, string) {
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
	return be, src, newWatchers(t, be, 1)[0]
}

func TestAStudyLandingWhileADeleteDecidesLeavesNoDanglingStudy(t *testing.T) {
	for _, stage := range []string{"marked", "decided"} {
		t.Run(stage, func(t *testing.T) {
			be, src, w := racingStudyDelete(t)
			be.removeStage = func(id, at string) {
				if id == src && at == stage {
					be.StudyForm(w, src, nil)
				}
			}
			if err := be.Remove(src, false); err != nil {
				t.Fatal(err)
			}
			be.removeStage = nil
			requireNoDanglingStudy(t, be, w, src)
			be.CollectHusks()
			requireNoDanglingStudy(t, be, w, src)
		})
	}
}

func TestADeleteLandingWhileAStudyChecksKeepsTheHuskTheStudyIsOwed(t *testing.T) {
	be, src, w := racingStudyDelete(t)
	be.studyLanded = func(observer, source string) {
		if source == src {
			if err := be.Remove(src, false); err != nil {
				t.Error(err)
			}
		}
	}
	_, studyErr := be.StudyForm(w, src, nil)
	be.studyLanded = nil
	if studyErr != nil {
		t.Fatalf("a study the delete saw and kept a husk for was refused: %v", studyErr)
	}
	requireNoDanglingStudy(t, be, w, src)
	be.CollectHusks()
	if _, err := be.Studied(src); err != nil {
		t.Fatalf("the husk owed to a study that landed first was collected: %v", err)
	}
}

func TestAStudyOfAReservedFormIsNotTakenForAStudyOfAGoneForm(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { be.Close() })
	if be.goneOrGoing(models.PlanUsageFormID) {
		t.Fatalf("%s, which has no trunk of its own, reads as a deleted form", models.PlanUsageFormID)
	}
}

func TestStudiesAndDeletesAtOnceLeaveNoDanglingStudy(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { be.Close() })
	const n = 8
	ws := newWatchers(t, be, n)
	srcs := make([]string, n)
	for i := range srcs {
		if srcs[i], _, err = be.CreateForm("", setPatch(map[string]string{"brief": "doomed"})); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for i := range srcs {
		wg.Add(2)
		go func() {
			defer wg.Done()
			be.Remove(srcs[i], false)
		}()
		go func() {
			defer wg.Done()
			be.StudyForm(ws[i], srcs[i], nil)
		}()
	}
	wg.Wait()
	be.CollectHusks()
	for i := range srcs {
		requireNoDanglingStudy(t, be, ws[i], srcs[i])
	}
}

func TestAStudyAndADeleteStartedTogetherNeverLeaveAGoneFormDeclared(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { be.Close() })
	const n = 120
	ws := newWatchers(t, be, n)
	lost := 0
	for i := 0; i < n; i++ {
		src, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "doomed"}))
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var studyErr error
		start := make(chan struct{})
		wg.Add(2)
		go func() { defer wg.Done(); <-start; _, studyErr = be.StudyForm(ws[i], src, nil) }()
		go func() { defer wg.Done(); <-start; be.Remove(src, false) }()
		close(start)
		wg.Wait()
		snap, _ := be.FormState(ws[i])
		declared := slices.Contains(studiesOf(snap), src)
		_, gone := be.Studied(src)
		if studyErr == nil && declared && gone != nil {
			lost++
		}
		if studyErr != nil {
			if declared {
				t.Fatalf("race %d: the refused study left its declaration", i)
			}
			if _, indexed := startOf(be, src, ws[i]); indexed {
				t.Fatalf("race %d: the refused study left its index entry", i)
			}
		}
	}
	if lost > 0 {
		t.Fatalf("%d of %d studies raced by a delete succeeded on a form the delete unlinked", lost, n)
	}
}

// The race above, held still: the source's form is closed while the refused
// study's drop waits in its queue. The drop is asked of the reopened form.
func TestARefusedStudyIsWithdrawnThoughItsFormIsClosedUnderTheDrop(t *testing.T) {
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
	f, err := be.form(src)
	if err != nil {
		t.Fatal(err)
	}
	var armed atomic.Bool
	queued, release := make(chan struct{}), make(chan struct{})
	drainThrough(f, func(batch []*formWrite) {
		if slices.ContainsFunc(batch, func(w *formWrite) bool { return w.decide != nil }) && armed.CompareAndSwap(true, false) {
			close(queued)
			<-release
		}
	})
	var going []string
	be.studyLanded = func(string, string) {
		going = be.markRemoving(src)
		if husk, err := be.sealDeleted(src, false, 0); err != nil || !husk {
			t.Errorf("sealed husk %v, err %v", husk, err)
		}
		armed.Store(true)
	}
	refused := make(chan error, 1)
	go func() {
		_, err := be.StudyForm(w, src, nil)
		refused <- err
	}()
	<-queued
	be.dropForm(src)
	close(release)
	if err := <-refused; !errors.Is(err, ErrSourceGoing) {
		t.Fatalf("the study of a form being deleted: %v, want ErrSourceGoing", err)
	}
	be.buryAsHusk(src)
	be.unmarkRemoving(going)
	if snap, err := be.FormState(w); err != nil || slices.Contains(studiesOf(snap), src) {
		t.Fatalf("the refused study left its declaration (%v)", err)
	}
	if _, indexed := startOf(be, src, w); indexed {
		t.Fatal("the refused study left its index entry")
	}
	be.CollectHusks()
	if _, here := be.store.trunks.Kind(src); here {
		t.Fatal("the husk nobody studies was not collected")
	}
}

func TestARegisterWhoseFormIsClosedUnderItIsAskedAgain(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { be.Close() })
	src, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "source"}))
	if err != nil {
		t.Fatal(err)
	}
	w := newWatchers(t, be, 1)[0]
	f, err := be.form(src)
	if err != nil {
		t.Fatal(err)
	}
	queued, release := make(chan struct{}), make(chan struct{})
	drainThrough(f, func([]*formWrite) {
		close(queued)
		<-release
	})
	added := make(chan bool, 1)
	go func() {
		fresh, err := be.retainStudy(src, w, 7)
		if err != nil {
			t.Errorf("the register: %v", err)
		}
		added <- fresh
	}()
	<-queued
	be.dropForm(src)
	close(release)
	if !<-added {
		t.Error("the register did not say that it added the studier")
	}
	if from, held := startOf(be, src, w); !held || from != 7 {
		t.Fatalf("the source holds the studier %v from %d, want it from 7", held, from)
	}
}

// The other half of the same withdraw: the source is unlinked after the drop
// found it live and before its form opened.
func TestADropWhoseSourceIsUnlinkedAsItsFormOpensStillEndsTheStudy(t *testing.T) {
	be := moveBackend(t)
	src, _, w := movingPair(t, be)
	c, err := be.Component(src)
	if err != nil {
		t.Fatal(err)
	}
	be.dropForm(src)
	be.forgetReadable(src)
	check, unlinked := be.checkChannel, false
	be.checkChannel = func(node, channel string) error {
		if node == src && !unlinked {
			unlinked = true
			if _, err := be.store.trunks.RemoveComponent(c, "feedf00d"); err != nil {
				t.Error(err)
			}
		}
		return check(node, channel)
	}
	if _, err := be.DropForm(w, src); err != nil {
		t.Fatalf("the drop: %v", err)
	}
	if !unlinked {
		t.Fatal("the drop did not open the source's form")
	}
	if snap, err := be.FormState(w); err != nil || slices.Contains(studiesOf(snap), src) {
		t.Fatalf("the studier still declares a form that is gone (%v)", err)
	}
}

func TestARegistrationKeepsAHuskWhileItsStudierCannotBeRead(t *testing.T) {
	for _, registered := range []bool{true, false} {
		t.Run(fmt.Sprintf("registered %v", registered), func(t *testing.T) {
			unreadableStudierDelete(t, registered)
		})
	}
}

func unreadableStudierDelete(t *testing.T, registered bool) {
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
	if _, err := be.ApplyForm(w, setPatch(map[string]string{"zzmark": "zz-corrupt-me"})); err != nil {
		t.Fatal(err)
	}
	if _, err := be.StudyForm(w, src, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := be.ApplyForm(w, setPatch(map[string]string{"after": "valid"})); err != nil {
		t.Fatal(err)
	}
	if !registered {
		if err := be.releaseStudy(src, w); err != nil {
			t.Fatal(err)
		}
	}
	be.Close()
	var seg string
	_ = filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			if b, _ := os.ReadFile(p); bytes.Contains(b, []byte("zz-corrupt-me")) {
				seg = p
			}
		}
		return nil
	})
	if seg == "" {
		t.Fatal("no segment holds the marker")
	}
	raw, _ := os.ReadFile(seg)
	hit := bytes.Index(raw, []byte("zz-corrupt-me"))
	raw[hit] ^= 0x01
	if err := os.WriteFile(seg, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	be2, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { be2.Close() })
	if _, err := be2.FormState(w); err == nil {
		t.Fatal("the fixture's studier form still reads")
	}
	be2.ReconcileStudyIndex()
	if err := be2.Remove(src, false); err != nil {
		t.Fatal(err)
	}
	_, err = be2.Studied(src)
	if registered && err != nil {
		t.Fatalf("a registered studier whose form cannot be read: the delete unlinked the source (%v)", err)
	}
	if !registered && err == nil {
		t.Fatal("a declaration nobody registered kept a husk: the delete read the bound forms")
	}
}

func TestALegacyHuskIsKeptForAStudyDeclaredButNotIndexed(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { be.Close() })
	src, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "old"}))
	if err != nil {
		t.Fatal(err)
	}
	writeLegacyLibretto(t, be, src)
	w := newWatchers(t, be, 1)[0]
	declare := form.Build(form.Snapshot{}, map[string]json.RawMessage{
		form.StudyPath(src):                         json.RawMessage("true"),
		form.StudyGlobPath(src, form.WholeFormGlob): json.RawMessage("true"),
	}, nil)
	if _, err := be.declareStudyPaths(w, declare); err != nil {
		t.Fatal(err)
	}
	be.ReconcileStudyIndex()
	be.CollectHusks()
	for _, st := range be.store.trunks.Stumps() {
		if st.Name == legacyLibrettoPrefix+trimSigil(src) {
			return
		}
	}
	t.Fatal("a legacy husk a studier declares was collected because the index had no entry")
}

// landStudyPastItsChecks registers, then declares, as StudyForm does once its
// entry checks have passed: a study that checked the source while it was live
// and lands only now.
func landStudyPastItsChecks(t *testing.T, be *XwalBackend, w, src string) {
	t.Helper()
	if _, err := be.retainStudy(src, w, 1); err != nil {
		return
	}
	declare := form.Build(form.Snapshot{}, map[string]json.RawMessage{
		form.StudyPath(src):                         json.RawMessage("true"),
		form.StudyGlobPath(src, form.WholeFormGlob): json.RawMessage("true"),
	}, nil)
	if _, err := be.declareStudyPaths(w, declare); err != nil {
		t.Fatal(err)
	}
	if be.goneOrGoing(src) {
		be.withdrawStudy(w, src)
	}
}

func TestAStudyLandingAfterTheCollectorDecidesLeavesNoDanglingStudy(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { be.Close() })
	ws := newWatchers(t, be, 2)
	var husks []string
	for i := 0; i < 2; i++ {
		src, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "doomed"}))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := be.StudyForm(ws[0], src, nil); err != nil {
			t.Fatal(err)
		}
		if err := be.Remove(src, false); err != nil {
			t.Fatal(err)
		}
		if _, err := be.DropForm(ws[0], src); err != nil {
			t.Fatal(err)
		}
		if err := be.SettleDroppedStudy(ws[0], src); err != nil {
			t.Fatal(err)
		}
		husks = append(husks, src)
	}
	landed := false
	be.removeStage = func(id, at string) {
		if at != "decided" || landed {
			return
		}
		landed = true
		for _, h := range husks {
			landStudyPastItsChecks(t, be, ws[1], h)
		}
	}
	be.CollectHusks()
	be.removeStage = nil
	if !landed {
		t.Fatal("the collector never reached a decision")
	}
	for _, h := range husks {
		requireNoDanglingStudy(t, be, ws[1], h)
	}
}

func TestADeleteDecidesWithoutScanningTheBoundForms(t *testing.T) {
	be, src, _ := racingStudyDelete(t)
	h := hierarchy.New(be.HierarchyEngine(), hierarchytest.Open{})
	scans := 0
	be.scanningDeclarations = func() { scans++ }
	if _, err := h.Apply(context.Background(), hierarchy.Principal{Name: "test"}, hierarchy.Plan{Op: hierarchy.Kill, Node: src}); err != nil {
		t.Fatal(err)
	}
	be.scanningDeclarations = nil
	if scans != 0 {
		t.Fatalf("the delete scanned the bound forms %d times", scans)
	}
	if _, err := be.Studied(src); err == nil {
		t.Fatal("an unstudied form outlived its delete")
	}
}

func TestABuriedFormIsGoingUnlessItIsAHusk(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { be.Close() })
	buried, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "buried"}))
	if err != nil {
		t.Fatal(err)
	}
	husk, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "husk"}))
	if err != nil {
		t.Fatal(err)
	}
	be.bury([]string{buried})
	be.buryAsHusk(husk)
	if !be.goneOrGoing(buried) {
		t.Fatal("a form buried for its unlink reads as alive to a study")
	}
	if be.goneOrGoing(husk) {
		t.Fatal("a husk kept for its studiers reads as gone")
	}
}

func TestTheCollectorWritesNoEntryForAHuskItAlreadyUnlinked(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { be.Close() })
	ws := newWatchers(t, be, 2)
	src, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "doomed"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.StudyForm(ws[0], src, nil); err != nil {
		t.Fatal(err)
	}
	if err := be.Remove(src, false); err != nil {
		t.Fatal(err)
	}
	if _, err := be.DropForm(ws[0], src); err != nil {
		t.Fatal(err)
	}
	if err := be.SettleDroppedStudy(ws[0], src); err != nil {
		t.Fatal(err)
	}
	if n := be.CollectHusks(); n != 1 {
		t.Fatalf("collected %d husks, want 1", n)
	}
	be.CollectHusks()
	if _, err := be.retainStudy(src, ws[1], 1); err == nil {
		t.Fatal("a register on an unlinked husk was accepted")
	}
	if _, err := os.Stat(be.presentPath(src)); !os.IsNotExist(err) {
		t.Fatalf("a second look at an unlinked husk wrote a study entry for it: %v", err)
	}
}

func TestAStudyRefusedWhileItsSourceIsGoingSaysToRetry(t *testing.T) {
	be, src, w := racingStudyDelete(t)
	var studyErr error
	be.removeStage = func(id, at string) {
		if id == src && at == "decided" {
			_, studyErr = be.StudyForm(w, src, nil)
		}
	}
	if err := be.Remove(src, false); err != nil {
		t.Fatal(err)
	}
	be.removeStage = nil
	if !errors.Is(studyErr, ErrSourceGoing) {
		t.Fatalf("a study refused mid-delete said %v, not that the form is on its way out", studyErr)
	}
	if _, err := be.StudyForm(w, src, nil); err == nil || errors.Is(err, ErrSourceGoing) {
		t.Fatalf("a study after the delete finished said %v, not no such form", err)
	}
}

func corruptBoundForm(t *testing.T, dir string, be *XwalBackend, w string) {
	t.Helper()
	if _, err := be.ApplyForm(w, setPatch(map[string]string{"zzmark": "zz-corrupt-me"})); err != nil {
		t.Fatal(err)
	}
	if _, err := be.ApplyForm(w, setPatch(map[string]string{"after": "valid"})); err != nil {
		t.Fatal(err)
	}
	be.Close()
	var seg string
	_ = filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			if b, _ := os.ReadFile(p); bytes.Contains(b, []byte("zz-corrupt-me")) {
				seg = p
			}
		}
		return nil
	})
	if seg == "" {
		t.Fatal("no segment holds the marker")
	}
	raw, _ := os.ReadFile(seg)
	raw[bytes.Index(raw, []byte("zz-corrupt-me"))] ^= 0x01
	if err := os.WriteFile(seg, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestAnUnreadableBoundFormKeepsNoHuskAndCanBeDeleted(t *testing.T) {
	dir := t.TempDir()
	be, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	w := newWatchers(t, be, 1)[0]
	var forms []string
	for i := 0; i < 2; i++ {
		f, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "unrelated"}))
		if err != nil {
			t.Fatal(err)
		}
		forms = append(forms, f)
	}
	corruptBoundForm(t, dir, be, w)
	be2, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { be2.Close() })
	if _, err := be2.FormState(w); err == nil {
		t.Fatal("the fixture's bound form still reads")
	}
	be2.ReconcileStudyIndex()
	if err := be2.Remove(forms[0], false); err != nil {
		t.Fatal(err)
	}
	if _, err := be2.Studied(forms[0]); err == nil {
		t.Fatal("a form nobody registered on was kept as a husk because some bound form cannot be read")
	}
	if err := be2.Remove(w, false); err != nil {
		t.Fatalf("the owner could not delete the unreadable form: %v", err)
	}
	if err := be2.Remove(forms[1], false); err != nil {
		t.Fatal(err)
	}
	if _, err := be2.Studied(forms[1]); err == nil {
		t.Fatal("a delete after the unreadable form was deleted kept a husk")
	}
}

func TestADeleteOfAStudiedFormDoesNotScanTheBoundForms(t *testing.T) {
	be, src, w := racingStudyDelete(t)
	if _, err := be.StudyForm(w, src, nil); err != nil {
		t.Fatal(err)
	}
	scans := 0
	be.scanningDeclarations = func() { scans++ }
	if err := be.Remove(src, false); err != nil {
		t.Fatal(err)
	}
	be.scanningDeclarations = nil
	if scans != 0 {
		t.Fatalf("a delete the index already answers scanned the bound forms %d times", scans)
	}
	if _, err := be.Studied(src); err != nil {
		t.Fatalf("the studied form was not kept as a husk: %v", err)
	}
}

// A delete, a pass and a move can each mark one form. It goes for as long as
// one of them holds it.
func TestAFormGoesUntilTheLastWhoMarkedItLetsGo(t *testing.T) {
	be, src, w := racingStudyDelete(t)
	first, second := be.markRemoving(src), be.markRemoving(src)
	be.unmarkRemoving(first)
	if _, err := be.StudyForm(w, src, nil); !errors.Is(err, ErrSourceGoing) {
		t.Fatalf("a study while one of two still holds the form: %v, want ErrSourceGoing", err)
	}
	be.unmarkRemoving(second)
	if _, err := be.StudyForm(w, src, nil); err != nil {
		t.Fatalf("a study after both let go: %v", err)
	}
}

type refusingGuard struct {
	hierarchytest.Open
	checked func()
}

func (g refusingGuard) Check(context.Context, hierarchy.Principal, hierarchy.Plan) (hierarchy.Verdict, error) {
	g.checked()
	return hierarchy.Verdict{}, errors.New("not yours to delete")
}

func TestARefusedDeleteMarksNothingAndScansNothing(t *testing.T) {
	be, src, w := racingStudyDelete(t)
	scans := 0
	be.scanningDeclarations = func() { scans++ }
	goingAtCheck := false
	h := hierarchy.New(be.HierarchyEngine(), refusingGuard{checked: func() { goingAtCheck = goingAtCheck || be.goingNow(src) }})
	if _, err := h.Apply(context.Background(), hierarchy.Principal{Name: "stranger"}, hierarchy.Plan{Op: hierarchy.Kill, Node: src}); err == nil {
		t.Fatal("the guard's refusal did not stop the delete")
	}
	be.scanningDeclarations = nil
	if goingAtCheck {
		t.Fatal("a delete plan the guard refuses marked the form going before it was refused")
	}
	if scans != 0 {
		t.Fatalf("a refused delete scanned the bound forms %d times", scans)
	}
	if _, err := be.StudyForm(w, src, nil); err != nil {
		t.Fatalf("a study after a refused delete was refused: %v", err)
	}
}
