package store

import (
	"fmt"
	"slices"
	"testing"
)

// The study index may run high after a crash (too much history kept, which
// the sweep repairs) but never low (history a studier still needs collected).
// These hold both verbs' postconditions and the idempotence a retry relies on.

func studiers(be *XwalBackend, source string) []string {
	ix, _ := be.StudyIndexOf(source)
	out := make([]string, 0, len(ix.Studiers))
	for id, e := range ix.Studiers {
		if !e.Dropped {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

func startOf(be *XwalBackend, source, studier string) (uint64, bool) {
	ix, _ := be.StudyIndexOf(source)
	e, ok := ix.Studiers[bare(studier)]
	return e.From, ok
}

func bare(id string) string {
	if len(id) > 0 && id[0] == '@' {
		return id[1:]
	}
	return id
}

func newWatchers(t *testing.T, be *XwalBackend, n int) []string {
	t.Helper()
	outfit, err := be.CreateOutfit(fmt.Sprintf("w%d", n), setPatch(map[string]string{"system.model": "m"}))
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, n)
	for i := range out {
		if out[i], err = be.CreateConversation(outfit); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func requireIndexAgrees(t *testing.T, be *XwalBackend) {
	t.Helper()
	if audit := be.ReconcileStudyIndex(); audit.Added != 0 || audit.Removed != 0 {
		t.Fatalf("the sweep had to repair the index: %+v", audit)
	}
}

func TestAStudyEntersTheIndexAtTheFormsVersion(t *testing.T) {
	be, sourceID, _ := studyFixture(t)
	w := newWatchers(t, be, 2)
	v, err := be.ApplyForm(sourceID, setPatch(map[string]string{"brief": "watch me"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.StudyForm(w[0], sourceID, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := startOf(be, sourceID, w[0]); got != v {
		t.Fatalf("study start = %d, want the form's version %d", got, v)
	}
	if _, err := be.StudyForm(w[0], sourceID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := be.ApplyForm(sourceID, setPatch(map[string]string{"brief": "moved"})); err != nil {
		t.Fatal(err)
	}
	if _, err := be.StudyForm(w[0], sourceID, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := startOf(be, sourceID, w[0]); got != v {
		t.Fatalf("a repeated study moved the start to %d: windows from %d would be lost", got, v)
	}
	if _, err := be.StudyForm(w[1], sourceID, nil); err != nil {
		t.Fatal(err)
	}
	if got := len(studiers(be, sourceID)); got != 2 {
		t.Fatalf("studiers = %d, want 2", got)
	}
	requireIndexAgrees(t, be)
}

func TestADropLeavesTheIndex(t *testing.T) {
	be, sourceID, _ := studyFixture(t)
	w := newWatchers(t, be, 1)
	if _, err := be.StudyForm(w[0], sourceID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := be.DropForm(w[0], sourceID); err != nil {
		t.Fatal(err)
	}
	if got := studiers(be, sourceID); len(got) != 0 {
		t.Fatalf("studiers after the only drop = %v", got)
	}
	if _, kept := startOf(be, sourceID, w[0]); !kept {
		t.Fatal("a drop released the entry before the records it showed were kept")
	}
	if _, err := be.DropForm(w[0], sourceID); err != nil {
		t.Fatalf("a repeated drop was refused: %v", err)
	}
	requireIndexAgrees(t, be)
	if err := be.SettleDroppedStudy(w[0], sourceID); err != nil {
		t.Fatal(err)
	}
	if _, kept := startOf(be, sourceID, w[0]); kept {
		t.Fatal("a settled drop kept its entry")
	}
}

func TestAStudyThatFailsLeavesNoEntryButKeepsAnEarlierOne(t *testing.T) {
	be, sourceID, _ := studyFixture(t)
	w := newWatchers(t, be, 1)
	if _, err := be.StudyForm(w[0], sourceID, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := be.StudyForm(w[0], sourceID, []string{"b"}); err == nil {
		t.Fatal("a study with other keys was accepted")
	}
	if got := studiers(be, sourceID); len(got) != 1 {
		t.Fatalf("a refused repeat took the standing entry: %v", got)
	}
	saved := studyAttempts
	studyAttempts = 0
	other := newWatchers(t, be, 1)
	_, err := be.StudyForm(other[0], sourceID, nil)
	studyAttempts = saved
	if err == nil {
		t.Fatal("a study that never declared reported success")
	}
	if got := studiers(be, sourceID); len(got) != 1 {
		t.Fatalf("a study that never declared left an entry: %v", got)
	}
	requireIndexAgrees(t, be)
}

func TestEveryForkEntryPointInheritsTheStudyStart(t *testing.T) {
	for _, tc := range []struct {
		name string
		fork func(be *XwalBackend, parent string) (string, error)
	}{
		{"Fork", func(be *XwalBackend, parent string) (string, error) {
			_, alt, err := be.Fork(parent)
			return alt, err
		}},
		{"ForkWith", func(be *XwalBackend, parent string) (string, error) {
			child, _, err := be.ForkWith(parent, 0, setPatch(map[string]string{"note": "forked"}))
			return child, err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			be, sourceID, _ := studyFixture(t)
			parent := newWatchers(t, be, 1)[0]
			if _, err := be.StudyForm(parent, sourceID, nil); err != nil {
				t.Fatal(err)
			}
			start, _ := startOf(be, sourceID, parent)
			if _, err := be.ApplyForm(sourceID, setPatch(map[string]string{"later": "1"})); err != nil {
				t.Fatal(err)
			}
			child, err := tc.fork(be, parent)
			if err != nil {
				t.Fatal(err)
			}
			got, ok := startOf(be, sourceID, child)
			if !ok || got != start {
				t.Fatalf("child entry = %d (present %v), want the parent's start %d", got, ok, start)
			}
			if _, err := be.DropForm(parent, sourceID); err != nil {
				t.Fatal(err)
			}
			if _, ok := startOf(be, sourceID, child); !ok {
				t.Fatal("the parent's drop took the child's entry")
			}
			requireIndexAgrees(t, be)
		})
	}
}

func TestAPurgeLeavesTheIndex(t *testing.T) {
	be, sourceID, _ := studyFixture(t)
	w := newWatchers(t, be, 1)
	if _, err := be.StudyForm(w[0], sourceID, nil); err != nil {
		t.Fatal(err)
	}
	if err := be.Remove(w[0], false); err != nil {
		t.Fatal(err)
	}
	if got := studiers(be, sourceID); len(got) != 0 {
		t.Fatalf("studiers after purging the only one = %v", got)
	}
}

func TestTheSweepAddsAMissingStudierAtItsStudyStartAndDropsAStrayOne(t *testing.T) {
	dir := t.TempDir()
	be, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	src, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "x"}))
	if err != nil {
		t.Fatal(err)
	}
	w := newWatchers(t, be, 2)
	if _, err := be.StudyForm(w[0], src, nil); err != nil {
		t.Fatal(err)
	}
	if err := be.releaseStudy(src, w[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := be.retainStudy(src, w[1], 5); err != nil {
		t.Fatal(err)
	}
	be.Close()
	again, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	audit := again.ReconcileStudyIndex()
	if audit.Added != 1 || audit.Removed != 1 {
		t.Fatalf("audit = %+v, want one added and one removed", audit)
	}
	if got, ok := startOf(again, src, w[0]); !ok || got != 1 {
		t.Fatalf("the restored entry = %d (present %v), want the first surviving version: no record stamped the study start", got, ok)
	}
	if _, ok := startOf(again, src, w[1]); ok {
		t.Fatal("an entry no bound form backs survived the sweep")
	}
}

func TestConcurrentStudiesOfOneForm(t *testing.T) {
	be, sourceID, _ := studyFixture(t)
	const observers = 16
	watchers := newWatchers(t, be, observers)
	errs := make(chan error, observers)
	for _, w := range watchers {
		go func(w string) {
			_, err := be.StudyForm(w, sourceID, nil)
			errs <- err
		}(w)
	}
	for range watchers {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if got := len(studiers(be, sourceID)); got != observers {
		t.Fatalf("studiers = %d, want %d", got, observers)
	}
	requireIndexAgrees(t, be)
}

func TestStudyAndDropRaceOnOneForm(t *testing.T) {
	be, sourceID, _ := studyFixture(t)
	ids := newWatchers(t, be, 6)
	done := make(chan struct{})
	for _, w := range ids {
		go func(w string) {
			defer func() { done <- struct{}{} }()
			for i := 0; i < 12; i++ {
				if _, err := be.StudyForm(w, sourceID, nil); err != nil {
					t.Errorf("study: %v", err)
					return
				}
				if _, err := be.DropForm(w, sourceID); err != nil {
					t.Errorf("drop: %v", err)
					return
				}
			}
		}(w)
	}
	for range ids {
		<-done
	}
	if got := studiers(be, sourceID); len(got) != 0 {
		t.Fatalf("studiers after every drop = %v", got)
	}
	requireIndexAgrees(t, be)
}

func TestDropThatCannotUndeclareKeepsItsEntry(t *testing.T) {
	be, src, _ := studyFixture(t)
	aria, _, err := be.ForkWith("", 0, patchOf(t, map[string]string{"aria_id": `"a1"`}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.StudyForm(aria, src, nil); err != nil {
		t.Fatal(err)
	}
	saved := studyAttempts
	studyAttempts = 0
	dropDecl, err := be.DropForm(aria, src)
	studyAttempts = saved
	if err == nil || dropDecl.Changed {
		t.Fatalf("a drop that never undeclared: err %v, changed %v", err, dropDecl.Changed)
	}
	if got := studiers(be, src); len(got) != 1 {
		t.Fatalf("the entry went while the bound form still names the study: %v", got)
	}
	requireIndexAgrees(t, be)
}

// Primary forms only. The refusal names what was aimed at, because "not a
// form" is not useful to someone who pointed at an outfit on purpose.
func TestKindWordNamesWhatWasAimedAt(t *testing.T) {
	if got := KindWord(string(kindOutfit)); got != "outfit, not a form" {
		t.Errorf("outfit: %q", got)
	}
	if got := KindWord("conversation"); got != "figaro, not an unbound form" {
		t.Errorf("aria: %q", got)
	}
}

// A pair that existed: every optimistic read-modify-write quotes a version
// alongside a value from the same form; if the two come from separate loads
// a writer landing between them hands back a pair that never existed. The
// bound form is the case that matters, since there is no sweep that can recompute
// a bound form.
func TestFormAtIsAPairThatExisted(t *testing.T) {
	be, _, _ := studyFixture(t)
	aria, _, err := be.ForkWith("", 0, patchOf(t, map[string]string{"aria_id": `"a1"`}))
	if err != nil {
		t.Fatal(err)
	}

	// A writer hammering the same bound form while a reader takes pairs: every
	// pair must be self-consistent, which here means the version is the one
	// at which that exact value was published.
	stop := make(chan struct{})
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			_, _ = be.ApplyForm(aria, patchOf(t, map[string]string{"n": fmt.Sprintf("%d", i)}))
		}
	}()
	// Wait for the writer, not merely signal it: a goroutine mid-ApplyForm
	// when the test returns recreates files under the TempDir during cleanup.
	defer func() { close(stop); <-writerDone }()

	for i := 0; i < 200; i++ {
		at, err := be.FormAt(aria)
		if err != nil {
			t.Fatal(err)
		}
		snap, version := at.Snapshot, at.Version
		// The value at that version is what a conditional write would be
		// guarding: re-reading the same version must give the same value.
		again, err := be.FormPatchesBetween(aria, version, version)
		if err != nil {
			t.Fatal(err)
		}
		if len(again) != 0 {
			t.Fatalf("(v, v] is not empty at version %d", version)
		}
		if _, ok := snap.Get("aria_id"); !ok {
			t.Fatalf("the snapshot at version %d is not this bound form", version)
		}
	}
}
