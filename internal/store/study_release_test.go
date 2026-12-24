package store

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/jack-work/figaro/api/form"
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

// forkWhile bears a fork and acts when it is born and declares what its parent
// studied, before any of its entries is written.
func forkWhile(t *testing.T, b *XwalBackend, parent string, act func(child string), opts ...BirthOption) string {
	t.Helper()
	acted := false
	b.store.testBorn = func(child string) {
		b.store.testBorn = nil
		acted = true
		act(child)
	}
	child, _, err := b.ForkWith(parent, 0, birth("child"), opts...)
	if err != nil {
		t.Fatal(err)
	}
	if !acted {
		t.Fatal("control: nothing happened between the birth and the entries")
	}
	return child
}

// A fork declares what its parent studied from its birth on, and is entered at
// each form a moment later. Until then the entry of the parent stands for both.
// If the parent lets go in that moment, nobody seems to study the form: it is
// neither trimmed nor deleted whole then.
func TestAFormIsKeptThatAParentLetsGoOfBeforeItsForkIsRegistered(t *testing.T) {
	drops := func(t *testing.T, b *XwalBackend, studier, source string) {
		t.Helper()
		if _, err := b.DropForm(studier, source); err != nil {
			t.Fatal(err)
		}
		if err := b.SettleDroppedStudy(studier, source); err != nil {
			t.Fatal(err)
		}
	}
	for _, how := range []struct {
		name  string
		begin func(t *testing.T, s studiedParentFixture) (source string, opts []BirthOption)
		letGo func(t *testing.T, s studiedParentFixture, source string)
	}{
		{name: "it drops the study", letGo: func(t *testing.T, s studiedParentFixture, source string) { drops(t, s.b, s.p, source) }},
		{name: "it is deleted", letGo: func(t *testing.T, s studiedParentFixture, source string) { s.b.releaseStudies(s.p) }},
		{name: "another lets go in the same moment", begin: func(t *testing.T, s studiedParentFixture) (string, []BirthOption) {
			q := newWatchers(t, s.b, 1)[0]
			if _, err := s.b.StudyForm(q, s.f, nil); err != nil {
				t.Fatal(err)
			}
			s.b.entryRemoving = func(_, studier string) {
				if bare(studier) == bare(s.p) {
					s.b.entryRemoving = nil
					drops(t, s.b, q, s.f)
				}
			}
			return s.f, nil
		}, letGo: func(t *testing.T, s studiedParentFixture, source string) { drops(t, s.b, s.p, source) }},
		{name: "it began the study after its board was read, and drops it", begin: func(t *testing.T, s studiedParentFixture) (string, []BirthOption) {
			g, begun := newBoardForm(t, s.b), false
			return g, []BirthOption{func(*birthSpec) {
				if begun {
					return
				}
				begun = true
				if _, err := s.b.StudyForm(s.p, g, nil); err != nil {
					t.Error(err)
				}
			}}
		}, letGo: func(t *testing.T, s studiedParentFixture, source string) { drops(t, s.b, s.p, source) }},
	} {
		for _, then := range []string{"trimmed", "deleted"} {
			t.Run(how.name+", and the form is "+then, func(t *testing.T) {
				s := studiedParent(t)
				b, source := s.b, s.f
				patchBoard(t, b, s.f, 60, 200)
				settleCheckpoints(t, b, s.f)
				var opts []BirthOption
				if how.begin != nil {
					source, opts = how.begin(t, s)
				}
				at, err := b.FormVersion(source)
				if err != nil {
					t.Fatal(err)
				}
				if source == s.f {
					at = s.lastFor
				}
				child := forkWhile(t, b, s.p, func(string) {
					how.letGo(t, s, source)
					if ix, err := b.StudyIndexOf(source); err != nil || len(ix.Studiers) != 0 {
						t.Errorf("control: %v still study the form (%v)", ix.Studiers, err)
					}
					if then == "deleted" {
						if err := b.Remove(source, false); err != nil {
							t.Error(err)
						}
						return
					}
					if !b.inDoubt(source) {
						cutWithoutReconcile(t, b, source)
					}
				}, opts...)
				if declared, err := b.studiesOfBoundForm(child); err != nil || !slices.ContainsFunc(declared, func(id string) bool { return bare(id) == bare(source) }) {
					t.Fatalf("control: the fork declares %v (%v)", declared, err)
				}
				if husk := b.IsHusk(source); husk != (then == "deleted") {
					t.Fatalf("the form stays hidden for its studier: %v", husk)
				}
				requireReadableFrom(t, b, source, at)
				b.ReconcileStudyIndex()
				if n := b.CollectHusks(); n != 0 {
					t.Fatalf("collected %d while the fork studies the form", n)
				}
				if _, ok := startOf(b, source, child); !ok {
					t.Fatal("the fork has no entry after the pass")
				}
			})
		}
	}
}

func TestAHuskIsKeptThatAParentLetsGoOfBeforeItsForkIsRegistered(t *testing.T) {
	be, src, w, _ := studiedUnboundForm(t)
	if err := be.Remove(src, false); err != nil {
		t.Fatal(err)
	}
	forkWhile(t, be, w, func(string) {
		if _, err := be.DropForm(w, src); err != nil {
			t.Error(err)
		}
		if err := be.SettleDroppedStudy(w, src); err != nil {
			t.Error(err)
		}
		if n := be.CollectHusks(); n != 0 {
			t.Errorf("%d husks collected while the fork declares one", n)
		}
	})
	be.ReconcileStudyIndex()
	if n := be.CollectHusks(); n != 0 {
		t.Fatalf("collected %d while the fork studies the husk", n)
	}
	if _, err := be.Studied(src); err != nil {
		t.Fatalf("the fork is owed the death, but the husk is gone: %v", err)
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
	declare := form.Build(form.Snapshot{}, map[string]json.RawMessage{
		form.StudyPath(s.f):                         json.RawMessage("true"),
		form.StudyGlobPath(s.f, form.WholeFormGlob): json.RawMessage("true"),
	}, nil)
	if _, err := b.declareStudyPaths(w, declare); err != nil {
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

func TestTheSettleRepinsAForkTheIndexLostBeforeTheCollectorDecides(t *testing.T) {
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
	be.ReconcileStudyIndex()
	if n := be.CollectHusks(); n != 0 {
		t.Fatalf("the collector unlinked a husk two figaros still declare, with no index entry left")
	}
	if _, ok := startOf(be, src, c); !ok {
		t.Fatal("the settle did not re-pin the declared fork")
	}
}

func TestASettleAfterTheStudierStudiedAgainKeepsThePin(t *testing.T) {
	be, src, w, _ := studiedUnboundForm(t)
	if _, err := be.DropForm(w, src); err != nil {
		t.Fatal(err)
	}
	if _, err := be.StudyForm(w, src, nil); err != nil {
		t.Fatal(err)
	}
	if err := be.SettleDroppedStudy(w, src); err != nil {
		t.Fatal(err)
	}
	e, ok, err := be.studyEntry(src, w)
	if err != nil || !ok || e.Dropped {
		t.Fatalf("after a re-study the settle took the pin: entry %+v present %v err %v", e, ok, err)
	}
}

func TestADropOfAFormNotDeclaredWritesNothing(t *testing.T) {
	be, src, _, _ := studiedUnboundForm(t)
	other := newWatchers(t, be, 1)[0]
	if _, err := be.DropForm(other, src); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := be.studyEntry(src, other); ok {
		t.Fatal("a drop of a form the figaro never studied wrote an index entry")
	}
}

func TestAStudyOfANonNodeWritesNothing(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	w := newWatchers(t, be, 1)[0]
	for _, id := range []string{"@../../escape", "@0123456789abcdef0123456789abcdef", "@a/b"} {
		if _, err := be.StudyForm(w, id, nil); err == nil {
			t.Errorf("a study of %q was accepted", id)
		}
	}
	if ents, _ := os.ReadDir(filepath.Join(be.root, "_studiers")); len(ents) != 0 {
		t.Fatalf("a refused study wrote under _studiers: %v", ents)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(be.root), "escape")); err == nil {
		t.Fatal("a study id escaped the index directory")
	}
}

func TestAnUnreadableEntryOwedATailKeepsItsPin(t *testing.T) {
	be, src, w, _ := studiedUnboundForm(t)
	if _, err := be.DropForm(w, src); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(be.presentPath(src), []byte(`{"from": `), 0o600); err != nil {
		t.Fatal(err)
	}
	be.ReconcileStudyIndex()
	e, ok, err := be.studyEntry(src, w)
	if err != nil || !ok || !e.Dropped {
		t.Fatalf("an unreadable owed entry was rebuilt away: %+v present %v err %v", e, ok, err)
	}
}

func TestAReconcileThatCannotWriteCountsNothing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the directory mode")
	}
	be, src, w, _ := studiedUnboundForm(t)
	if err := be.releaseStudy(src, w); err != nil {
		t.Fatal(err)
	}
	dir := studyIndexRoot(be.root)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	sidecar := (&presentFile{path: be.presentPath(src)}).logPath()
	if err := os.Chmod(sidecar, 0o400); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(sidecar, 0o600) })
	if audit := be.ReconcileStudyIndex(); audit.Added != 0 {
		t.Fatalf("a write that failed was counted: %+v", audit)
	}
}

func TestAReconcileWhoseScanMissedAFreshStudyKeepsItsPin(t *testing.T) {
	s := studiedParent(t)
	b := s.b
	const pinned = 3
	if err := b.putStudyEntry(s.f, s.p, StudyEntry{From: pinned}); err != nil {
		t.Fatal(err)
	}
	var audit StudyIndexAudit
	b.reconcileSource(bare(s.f), map[string]string{}, map[string]studyStampsRead{}, &audit, true)
	if from, ok := startOf(b, s.f, s.p); !ok || from != pinned {
		t.Fatalf("a sweep that scanned before the study landed lifted the declared studier's pin: from %d (present %v), want %d; audit %+v", from, ok, pinned, audit)
	}
	if audit.Removed != 0 {
		t.Fatalf("the sweep counted a declared studier as stray: %+v", audit)
	}
}

func TestAStudyDeclaredWhileTheSweepRemovesItsEntryIsPinnedAgain(t *testing.T) {
	s := studiedParent(t)
	b := s.b
	w := newWatchers(t, b, 1)[0]
	if err := b.putStudyEntry(s.f, w, StudyEntry{From: 1}); err != nil {
		t.Fatal(err)
	}
	fired := false
	b.entryRemoving = func(source, studier string) {
		if fired || studier != w {
			return
		}
		fired = true
		declare := form.Build(form.Snapshot{}, map[string]json.RawMessage{
			form.StudyPath(s.f):                         json.RawMessage("true"),
			form.StudyGlobPath(s.f, form.WholeFormGlob): json.RawMessage("true"),
		}, nil)
		if _, err := b.declareStudyPaths(w, declare); err != nil {
			t.Error(err)
		}
	}
	var audit StudyIndexAudit
	b.reconcileSource(bare(s.f), map[string]string{}, map[string]studyStampsRead{}, &audit, true)
	if !fired {
		t.Fatal("the sweep never removed the stray entry")
	}
	if _, ok := startOf(b, s.f, w); !ok {
		t.Fatalf("a study declared between the sweep's check and its remove was left unpinned (audit %+v)", audit)
	}
}

func declareWholeStudy(b *XwalBackend, studier, source string) error {
	_, err := b.declareStudyPaths(studier, form.Build(form.Snapshot{}, map[string]json.RawMessage{
		form.StudyPath(source):                         json.RawMessage("true"),
		form.StudyGlobPath(source, form.WholeFormGlob): json.RawMessage("true"),
	}, nil))
	return err
}

func TestAStudyDeclaredAgainWhileItsDropSettlesKeepsItsPin(t *testing.T) {
	for _, tc := range []struct {
		name  string
		again func(b *XwalBackend, studier, source string) error
	}{
		{"studied again", func(b *XwalBackend, studier, source string) error {
			_, err := b.StudyForm(studier, source, nil)
			return err
		}},
		{"only declared again", declareWholeStudy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := studiedParent(t)
			b := s.b
			if _, err := b.DropForm(s.p, s.f); err != nil {
				t.Fatal(err)
			}
			fired := false
			b.entryRemoving = func(source, studier string) {
				if fired || studier != s.p {
					return
				}
				fired = true
				if err := tc.again(b, s.p, s.f); err != nil {
					t.Error(err)
				}
			}
			if err := b.SettleDroppedStudy(s.p, s.f); err != nil {
				t.Fatal(err)
			}
			if !fired {
				t.Fatal("the settle never removed the dropped entry")
			}
			from, ok := startOf(b, s.f, s.p)
			if !ok {
				t.Fatal("a study declared again while its drop settled was left unpinned")
			}
			cutWithoutReconcile(t, b, s.f)
			requireReadableFrom(t, b, s.f, from)
		})
	}
}

// watchedEntry sees every present change a form stages and says whether one
// of them left the studier out.
type watchedEntry struct {
	*presentFile
	studier string
	lost    *atomic.Bool
	marked  func()
}

func (w watchedEntry) Stage(c PresentChange) (bool, error) {
	if !c.Snapshot.Has(studierKey(w.studier)) {
		w.lost.Store(true)
	}
	if e, held, _ := studierAt(c.Snapshot, w.studier); held && e.Dropped {
		w.marked()
	}
	return w.presentFile.Stage(c)
}

// A delete may seal the source between any two of its batches: an answered
// study has to be in the set at every one of them, not only at the end.
func TestAnAnsweredStudyNeverLeavesTheSetUnderARemoval(t *testing.T) {
	for _, tc := range []struct {
		name   string
		before func(t *testing.T, b *XwalBackend, studier, source string)
		remove func(b *XwalBackend, studier, source string)
		marked bool
	}{
		{name: "it declared while the sweep marked it", marked: true,
			before: func(t *testing.T, b *XwalBackend, studier, source string) {
				if _, err := b.retainStudy(source, studier, 1); err != nil {
					t.Fatal(err)
				}
			},
			remove: func(b *XwalBackend, studier, source string) {
				var audit StudyIndexAudit
				b.reconcileSource(bare(source), map[string]string{}, map[string]studyStampsRead{}, &audit, true)
			}},
		{name: "the sweep found it registered and not yet declared",
			before: func(t *testing.T, b *XwalBackend, studier, source string) {
				if _, err := b.retainStudy(source, studier, 1); err != nil {
					t.Fatal(err)
				}
			},
			remove: func(b *XwalBackend, studier, source string) {
				var audit StudyIndexAudit
				b.reconcileSource(bare(source), map[string]string{}, map[string]studyStampsRead{}, &audit, true)
			}},
		{name: "its drop was being settled",
			before: func(t *testing.T, b *XwalBackend, studier, source string) {
				if _, err := b.StudyForm(studier, source, nil); err != nil {
					t.Fatal(err)
				}
				if _, err := b.DropForm(studier, source); err != nil {
					t.Fatal(err)
				}
			},
			remove: func(b *XwalBackend, studier, source string) {
				if err := b.SettleDroppedStudy(studier, source); err != nil {
					t.Error(err)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			be, src, w := racingStudyDelete(t)
			tc.before(t, be, w, src)
			be.dropForm(src)
			var lost, answered atomic.Bool
			be.wrapPresent = func(p *presentFile) PresentStore {
				if p.path != be.presentPath(src) {
					return p
				}
				return watchedEntry{p, w, &lost, func() {
					if !tc.marked || answered.Swap(true) {
						return
					}
					if err := declareWholeStudy(be, w, src); err != nil {
						t.Error(err)
					}
				}}
			}
			t.Cleanup(func() { be.wrapPresent = nil })
			be.entryRemoving = func(string, string) {
				if tc.marked {
					return
				}
				if _, err := be.StudyForm(w, src, nil); err != nil {
					t.Error(err)
				}
				answered.Store(true)
			}
			tc.remove(be, w, src)
			be.entryRemoving = nil
			if !answered.Load() {
				t.Fatal("the removal never came to the step the study meets it at")
			}
			if lost.Load() {
				t.Fatal("the removal took the entry of a study that had been answered")
			}
			if err := be.Remove(src, false); err != nil {
				t.Fatal(err)
			}
			if !be.IsHusk(src) {
				t.Fatal("the delete unlinked a form under an answered study")
			}
		})
	}
}

func TestAStudyRepeatedOverAnUnreadableEntryLeavesItForTheSweep(t *testing.T) {
	be, src, w, _ := studiedUnboundForm(t)
	path := be.presentPath(src)
	garbled := []byte(`{"from": `)
	if err := os.WriteFile(path, garbled, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := be.ApplyForm(src, setPatch(map[string]string{"tail": "owed"})); err != nil {
		t.Fatal(err)
	}
	if _, err := be.StudyForm(w, src, nil); err != nil {
		t.Fatalf("a repeated study failed on an index entry it cannot read: %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != string(garbled) {
		t.Fatalf("a repeated study rewrote an entry it could not read (to %s), lifting whatever pin it held", got)
	}
}

func TestALastReleaseReadsNoOtherBoard(t *testing.T) {
	be, src, w, _ := studiedUnboundForm(t)
	if _, err := be.DropForm(w, src); err != nil {
		t.Fatal(err)
	}
	scans := 0
	be.scanningDeclarations = func() { scans++ }
	if err := be.SettleDroppedStudy(w, src); err != nil {
		t.Fatal(err)
	}
	be.releaseStudies(w)
	if scans != 0 {
		t.Fatalf("the last release of a form scanned every bound form %d times", scans)
	}
}
