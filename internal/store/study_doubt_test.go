//go:build !windows

package store

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/jack-work/figaro/api/form"
)

func reopened(t *testing.T, be *XwalBackend, dir string) *XwalBackend {
	t.Helper()
	be.Close()
	again, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { again.Close() })
	return again
}

func formsIn(t *testing.T, be *XwalBackend, n int) []string {
	t.Helper()
	var ids []string
	for range n {
		id, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "studied"}))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

func requireDelete(t *testing.T, be *XwalBackend, id string, wantHusk bool) {
	t.Helper()
	if err := be.Remove(id, false); err != nil {
		t.Fatal(err)
	}
	_, here := be.store.trunks.Kind(id)
	if here != wantHusk || be.IsHusk(id) != wantHusk {
		t.Fatalf("the delete left %s here %v, a husk %v, want both %v", id, here, be.IsHusk(id), wantHusk)
	}
}

// A stop may have lost an entry whose declaration stands, so the first
// deletes after a start keep what they cannot know to be unstudied. They do
// not look: a kill may not wait for a scan of every figaro.
func TestADeleteBeforeTheFirstPassKeepsAHuskAndScansNothing(t *testing.T) {
	dir := t.TempDir()
	be, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	ids := formsIn(t, be, 3)
	requireDelete(t, be, ids[2], false)
	be = reopened(t, be, dir)
	scans := 0
	be.scanningDeclarations = func() { scans++ }
	requireDelete(t, be, ids[0], true)
	requireDelete(t, be, ids[1], true)
	if n := be.CollectHusks(); n != 0 || scans != 0 {
		t.Fatalf("before the first pass %d husks went and the declarations were scanned %d times, want none of either", n, scans)
	}
	be.ReconcileStudyIndex()
	if n := be.CollectHusks(); n != 2 || be.StudiersInDoubt() {
		t.Fatalf("after the pass %d husks went, want 2 (in doubt %v)", n, be.StudiersInDoubt())
	}
}

// A closed store and one short of file handles answer the reads alike: not
// this figaro's damage, so what was not read is not known.
func TestAPassThatCouldNotReadSettlesNothing(t *testing.T) {
	be, src, w := racingStudyDelete(t)
	if _, err := be.StudyForm(w, src, nil); err != nil {
		t.Fatal(err)
	}
	if err := be.releaseStudy(src, w); err != nil {
		t.Fatal(err)
	}
	be.doubtAllStudiers()
	be.dropForm(w)
	be.scanningDeclarations = func() { be.closed.Store(true) }
	be.declarationsScanned = func() { be.closed.Store(false) }
	be.ReconcileStudyIndex()
	be.scanningDeclarations, be.declarationsScanned = nil, nil
	if _, held := startOf(be, src, w); held {
		t.Fatal("the pass read the studier: the row says nothing")
	}
	requireDelete(t, be, src, true)
	be.ReconcileStudyIndex()
	if _, held := startOf(be, src, w); !held || be.StudiersInDoubt() {
		t.Fatalf("the next pass left the studier held %v, a doubt %v", held, be.StudiersInDoubt())
	}
}

// The store remembers that a channel read once and asks no second time. A
// channel that will not open now, for want of a file handle or on a disk
// error, may not pass for one that holds nothing: its figaro would study
// nothing and lose every entry.
func TestAStudierWhoseChannelWillNotOpenIsUnreadableAndNotEmpty(t *testing.T) {
	dir := t.TempDir()
	be, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	src := formsIn(t, be, 1)[0]
	w := newWatchers(t, be, 1)[0]
	if _, err := be.StudyForm(w, src, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := be.ApplyForm(w, setPatch(map[string]string{"zzmark": "zz-its-channel"})); err != nil {
		t.Fatal(err)
	}
	be = reopened(t, be, dir)
	be.settleDoubts(be.doubtsRaised(), nil)
	be.checkMu.Lock()
	be.readable[w] = map[string]bool{chanForm: true}
	be.checkMu.Unlock()
	var channel string
	_ = filepath.Walk(filepath.Join(dir, chanForm), func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			if raw, _ := os.ReadFile(p); bytes.Contains(raw, []byte("zz-its-channel")) {
				channel = filepath.Dir(p)
			}
		}
		return nil
	})
	if channel == "" {
		t.Fatal("no directory holds the studier's form")
	}
	if err := os.Chmod(channel, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(channel, 0o700) })
	if snap, err := be.FormState(w); err == nil {
		t.Fatalf("a form whose channel will not open reads as %v", snap)
	}
	be.ReconcileStudyIndex()
	if err := os.Chmod(channel, 0o700); err != nil {
		t.Fatal(err)
	}
	if e, held, err := be.studyEntry(src, w); err != nil || !held || e.Dropped {
		t.Fatalf("the pass left the studier's entry as %+v, held %v (%v)", e, held, err)
	}
	requireDelete(t, be, src, true)
}

func TestAPassThatCouldNotReadTakesNoStray(t *testing.T) {
	be, src, w := racingStudyDelete(t)
	if _, err := be.retainStudy(src, w, 1); err != nil {
		t.Fatal(err)
	}
	be.dropForm(w)
	be.scanningDeclarations = func() { be.closed.Store(true) }
	be.declarationsScanned = func() { be.closed.Store(false) }
	be.ReconcileStudyIndex()
	be.scanningDeclarations, be.declarationsScanned = nil, nil
	if e, held, err := be.studyEntry(src, w); err != nil || !held || e.Dropped {
		t.Fatalf("a pass that read no bound form left the entry as %+v, held %v (%v)", e, held, err)
	}
	be.ReconcileStudyIndex()
	if _, held := startOf(be, src, w); held {
		t.Fatal("the next pass left the stray: the row says nothing")
	}
}

// A form may land between the pass's look at it and the forgetting of what an
// earlier one of its id left. While somebody declares it, its set stays.
func TestAPassForgetsTheSetOfAFormThatIsGoneOnlyWhenNobodyDeclaresIt(t *testing.T) {
	be, _, w := racingStudyDelete(t)
	const gone = "feedf00dfeedf00dfeedf00dfeedf00d"
	file := &presentFile{path: be.presentPath(gone)}
	if err := file.Reset(form.Snapshot{}.SetPath(studierKey(w), json.RawMessage(`{"from":1}`)), 1); err != nil {
		t.Fatal(err)
	}
	var audit StudyIndexAudit
	be.reconcileSource(gone, map[string]string{bare(w): w}, map[string]studyStampsRead{}, &audit, true)
	if _, err := os.Stat(file.path); err != nil {
		t.Fatalf("the set of a form somebody declares was forgotten: %v", err)
	}
	be.reconcileSource(gone, map[string]string{}, map[string]studyStampsRead{}, &audit, true)
	if _, err := os.Stat(file.path); !os.IsNotExist(err) {
		t.Fatalf("the set of a form nobody declares stays: %v", err)
	}
}

func TestARegisterThatFailsWhileAPassRunsKeepsOnlyItsSourceInDoubt(t *testing.T) {
	be, src, w := racingStudyDelete(t)
	other := formsIn(t, be, 1)[0]
	if _, err := be.StudyForm(w, src, nil); err != nil {
		t.Fatal(err)
	}
	be.doubtAllStudiers()
	var child string
	be.declarationsScanned = func() {
		be.declarationsScanned = nil
		be.dropForm(src)
		be.wrapPresent = func(p *presentFile) PresentStore {
			if p.path == be.presentPath(src) {
				return diskWithoutSync{p}
			}
			return p
		}
		var err error
		if _, child, err = be.Fork(w); err != nil {
			t.Error(err)
		}
		be.dropForm(src)
		be.wrapPresent = nil
	}
	be.ReconcileStudyIndex()
	if _, held := startOf(be, src, child); held {
		t.Fatal("the fork's register landed: the row says nothing")
	}
	if !be.inDoubt(src) || be.inDoubt(other) {
		t.Fatalf("in doubt: the failed source %v, another %v, want only the first", be.inDoubt(src), be.inDoubt(other))
	}
	if err := be.releaseStudy(src, w); err != nil {
		t.Fatal(err)
	}
	requireDelete(t, be, other, false)
	requireDelete(t, be, src, true)
	be.ReconcileStudyIndex()
	if _, held := startOf(be, src, child); !held || be.inDoubt(src) {
		t.Fatalf("the next pass left the fork held %v, its source in doubt %v", held, be.inDoubt(src))
	}
}

func TestAPutThatFailsInThePassKeepsItsSourceInDoubtAndUntrimmed(t *testing.T) {
	s := studiedParent(t)
	b := s.b
	if err := b.releaseStudy(s.f, s.p); err != nil {
		t.Fatal(err)
	}
	patchBoard(t, b, s.f, 60, 200)
	settleCheckpoints(t, b, s.f)
	b.dropForm(s.f)
	b.wrapPresent = func(p *presentFile) PresentStore {
		if p.path == b.presentPath(s.f) {
			return brokenDisk{p}
		}
		return p
	}
	t.Cleanup(func() { b.wrapPresent = nil })
	trimmed, _, err := b.RetainFormsCounted(context.Background(), false, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range trimmed {
		if f.ID == s.f {
			t.Fatalf("a form whose studier could not be registered was trimmed: %+v", f)
		}
	}
	if !b.inDoubt(s.f) {
		t.Fatal("a put of the pass failed and its source is not in doubt")
	}
	b.wrapPresent = nil
	b.dropForm(s.f)
	b.ReconcileStudyIndex()
	if _, held := startOf(b, s.f, s.p); !held || b.inDoubt(s.f) {
		t.Fatalf("the next pass left the studier held %v, in doubt %v", held, b.inDoubt(s.f))
	}
	requireReadableFrom(t, b, s.f, s.lastFor)
}

// The studier came first and declares a form this node did not hold yet, so
// nobody registered it when the form came.
func TestAFormThatArrivesAfterItsStudierIsKeptUntilAPass(t *testing.T) {
	for _, passBetween := range []bool{false, true} {
		t.Run(fmt.Sprintf("a pass runs before it lands %v", passBetween), func(t *testing.T) { arrivesAfterItsStudier(t, passBetween) })
	}
}

func arrivesAfterItsStudier(t *testing.T, passBetween bool) {
	home, away := moveBackend(t), moveBackend(t)
	ws := newWatchers(t, home, 2)
	src, w := ws[0], ws[1]
	talk(t, home, src, 1, "alpha")
	talk(t, home, w, 1, "beta")
	if _, err := home.StudyForm(w, src, nil); err != nil {
		t.Fatal(err)
	}
	moveWhole(t, home, away, w, "feedf00d")
	away.ReconcileStudyIndex()
	passed := false
	away.removeStage = func(_, stage string) {
		if passBetween && stage == "arriving" {
			away.ReconcileStudyIndex()
			passed = true
		}
	}
	moveWhole(t, home, away, src, "beefcafe")
	away.removeStage = nil
	if passed != passBetween {
		t.Fatal("no pass ran between the arrival's doubt and its landing")
	}
	if declared, err := away.StudiedBy(w); err != nil || len(declared) != 1 {
		t.Fatalf("the studier declares %v after its move (%v): the row says nothing", declared, err)
	}
	requireDelete(t, away, src, true)
	away.ReconcileStudyIndex()
	away.CollectHusks()
	if !away.IsHusk(src) {
		t.Fatal("the pass did not index the studier that had come first")
	}
}

func TestAFormWhoseQuarantineIsReleasedPutsWhatItDeclaresInDoubt(t *testing.T) {
	dir := t.TempDir()
	be, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	ids := formsIn(t, be, 2)
	w := newWatchers(t, be, 1)[0]
	if _, err := be.StudyForm(w, ids[0], nil); err != nil {
		t.Fatal(err)
	}
	corruptBoundForm(t, dir, be, w)
	if be, err = NewXwalBackend(dir, 0); err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	be.ReconcileStudyIndex()
	releaseOnly(t, be, w, chanForm)
	if !be.inDoubt(ids[0]) || be.inDoubt(ids[1]) {
		t.Fatalf("in doubt after the release: what the figaro studies %v, what it does not %v", be.inDoubt(ids[0]), be.inDoubt(ids[1]))
	}
}

func TestADoubtIsSettledOnlyByAPassThatBeganAfterIt(t *testing.T) {
	b := &XwalBackend{}
	b.doubtStudiersOf("@early")
	before := b.doubtsRaised()
	b.doubtStudiersOf("late", "both")
	b.settleDoubts(before, []string{"failed"})
	for source, want := range map[string]bool{"early": false, "@late": true, "both": true, "failed": true, "other": false} {
		if b.inDoubt(source) != want {
			t.Errorf("%s in doubt %v, want %v", source, !want, want)
		}
	}
	b.doubtAllStudiers()
	b.settleDoubts(before, nil)
	if !b.inDoubt("other") {
		t.Error("a pass that began before every source was put in doubt cleared them")
	}
	b.settleDoubts(b.doubtsRaised(), nil)
	if b.StudiersInDoubt() || b.mayBeStudied("late")(form.Snapshot{}) {
		t.Error("a pass that saw every doubt and failed nowhere left one")
	}
}

// The child of a birth that is under way may be missing in what a pass has read,
// and its parent may have let go already. The doubt about that stays for the
// next pass.
func TestAPassSettlesNoDoubtWhileABirthIsUnderWay(t *testing.T) {
	be, src, w := racingStudyDelete(t)
	born := be.bears(w)
	be.doubtStudiersOf(src)
	be.ReconcileStudyIndex()
	if !be.inDoubt(src) {
		t.Fatal("a pass settled a doubt while a birth was under way")
	}
	born()
	be.ReconcileStudyIndex()
	if be.StudiersInDoubt() {
		t.Fatal("a doubt stays after the birth and a pass")
	}
}
