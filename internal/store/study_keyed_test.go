package store

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jack-work/figaro/api/form"
)

// Studies are keyed entries on the bound form: one path per study and one per
// glob, so study, widen and drop are single-path writes that commute.

func keyedFixture(t *testing.T) (*XwalBackend, string, string) {
	t.Helper()
	be, sourceID, _ := studyFixture(t)
	return be, sourceID, newWatchers(t, be, 1)[0]
}

func globsOf(t *testing.T, be *XwalBackend, watcher, source string) []string {
	t.Helper()
	snap, err := be.FormState(watcher)
	if err != nil {
		t.Fatal(err)
	}
	return form.StudyGlobs(snap, source)
}

func TestAStudyIsOneEntryAndEachGlobIsOneLeaf(t *testing.T) {
	be, src, w := keyedFixture(t)
	if _, err := be.StudyForm(w, src, []string{"queue.**", "brief"}); err != nil {
		t.Fatal(err)
	}
	snap, err := be.FormState(w)
	if err != nil {
		t.Fatal(err)
	}
	if raw, ok := snap.Get(form.StudyPath(src)); !ok || string(raw) != "true" {
		t.Fatalf("%s = %s %v, want true", form.StudyPath(src), raw, ok)
	}
	for _, g := range []string{"brief", "queue.**"} {
		if raw, ok := snap.Get(form.StudyGlobPath(src, g)); !ok || string(raw) != "true" {
			t.Fatalf("%s = %s %v, want true", form.StudyGlobPath(src, g), raw, ok)
		}
	}
}

func TestAWholeFormStudyIsTheExplicitStarStarLeaf(t *testing.T) {
	be, src, w := keyedFixture(t)
	if _, err := be.StudyForm(w, src, nil); err != nil {
		t.Fatal(err)
	}
	if got := globsOf(t, be, w, src); !slices.Equal(got, []string{form.WholeFormGlob}) {
		t.Fatalf("globs = %v, want [**]", got)
	}
}

func TestWideningAStudyAddsItsGlobsWithoutADrop(t *testing.T) {
	be, src, w := keyedFixture(t)
	if _, err := be.StudyForm(w, src, []string{"queue.**"}); err != nil {
		t.Fatal(err)
	}
	if _, err := be.StudyForm(w, src, []string{"brief"}); err != nil {
		t.Fatalf("widening refused: %v", err)
	}
	if got := globsOf(t, be, w, src); !slices.Equal(got, []string{"brief", "queue.**"}) {
		t.Fatalf("globs = %v, want [brief queue.**]", got)
	}
}

func TestAWholeFormStudyWidenedByAGlobStaysWhole(t *testing.T) {
	be, src, w := keyedFixture(t)
	if _, err := be.StudyForm(w, src, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := be.StudyForm(w, src, []string{"queue.**"}); err != nil {
		t.Fatal(err)
	}
	snap, err := be.FormState(w)
	if err != nil {
		t.Fatal(err)
	}
	if keys := form.StudyKeys(snap, src); keys != nil {
		t.Fatalf("study keys = %v, want nil (whole form)", keys)
	}
}

func TestStudyingTwiceWritesOnce(t *testing.T) {
	be, src, w := keyedFixture(t)
	if _, err := be.StudyForm(w, src, []string{"queue.**"}); err != nil {
		t.Fatal(err)
	}
	decl, err := be.StudyForm(w, src, []string{"queue.**"})
	if err != nil {
		t.Fatal(err)
	}
	if decl.Changed {
		t.Fatal("a repeated study wrote again")
	}
}

func TestTwoConcurrentWideningsBothLand(t *testing.T) {
	for round := 0; round < 20; round++ {
		be, src, w := keyedFixture(t)
		var wg sync.WaitGroup
		errs := make(chan error, 8)
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				if _, err := be.StudyForm(w, src, []string{fmt.Sprintf("queue.k%d", i)}); err != nil {
					errs <- err
				}
			}(i)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
		got := globsOf(t, be, w, src)
		if len(got) != 8 {
			t.Fatalf("round %d: globs = %v, want all 8", round, got)
		}
	}
}

func TestDropRemovesTheEntryAndItsLeaves(t *testing.T) {
	be, src, w := keyedFixture(t)
	if _, err := be.StudyForm(w, src, []string{"queue.**"}); err != nil {
		t.Fatal(err)
	}
	if _, err := be.DropForm(w, src); err != nil {
		t.Fatal(err)
	}
	snap, err := be.FormState(w)
	if err != nil {
		t.Fatal(err)
	}
	if ids := form.Studies(snap); len(ids) != 0 {
		t.Fatalf("studies after drop = %v", ids)
	}
	if got := form.StudyGlobs(snap, src); len(got) != 0 {
		t.Fatalf("globs after drop = %v", got)
	}
}

func TestAWideningRacingADropLeavesNoOrphanGlob(t *testing.T) {
	for round := 0; round < 200; round++ {
		be, src, w := keyedFixture(t)
		if _, err := be.StudyForm(w, src, []string{"queue.**"}); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			if _, err := be.StudyForm(w, src, []string{fmt.Sprintf("brief.r%d", round)}); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := be.DropForm(w, src); err != nil {
				t.Error(err)
			}
		}()
		wg.Wait()
		snap, err := be.FormState(w)
		if err != nil {
			t.Fatal(err)
		}
		studied := slices.Contains(form.Studies(snap), src)
		globs := form.StudyGlobs(snap, src)
		if !studied && len(globs) > 0 {
			t.Fatalf("round %d: globs %v outlived the study", round, globs)
		}
		if studied && len(globs) == 0 {
			t.Fatalf("round %d: a study with no globs", round)
		}
	}
}

func TestADollarSegmentIsRefusedInAGlob(t *testing.T) {
	be, src, w := keyedFixture(t)
	if _, err := be.StudyForm(w, src, []string{"queue.$"}); err == nil {
		t.Fatal("a glob with a '$' segment was accepted")
	}
}

func TestAStudyDeclarationCarriesTheStateAtItsVersion(t *testing.T) {
	be, src, w := keyedFixture(t)
	other, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "other"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.StudyForm(w, other, nil); err != nil {
		t.Fatal(err)
	}
	saved := betweenStudyWriteAndRead
	defer func() { betweenStudyWriteAndRead = saved }()
	betweenStudyWriteAndRead = func(observer string) {
		betweenStudyWriteAndRead = saved
		if _, err := be.DropForm(observer, other); err != nil {
			t.Error(err)
		}
	}
	decl, err := be.StudyForm(w, src, []string{"queue.**"})
	if err != nil {
		t.Fatal(err)
	}
	at, err := be.FormStateAt(w, decl.Version)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := at.Get(form.StudiesKey)
	if string(decl.Declared[form.StudiesKey]) != string(want) {
		t.Fatalf("a declaration tagged v%d carries studies %s; the form at v%d holds %s", decl.Version, decl.Declared[form.StudiesKey], decl.Version, want)
	}
}

func TestAStudiedFormIDMustBeOnePathSegment(t *testing.T) {
	be, src, w := keyedFixture(t)
	if _, err := be.StudyForm(w, src, []string{"queue.**"}); err != nil {
		t.Fatal(err)
	}
	if _, err := be.StudyForm(w, src+".x", nil); err == nil {
		t.Error("a study of a dotted form id was accepted")
	}
	if _, err := be.DropForm(w, src+".queue"); err == nil {
		t.Error("a drop of a dotted form id was accepted")
	}
	if got := globsOf(t, be, w, src); !slices.Equal(got, []string{"queue.**"}) {
		t.Fatalf("globs = %v after dotted calls, want [queue.**]", got)
	}
}

func TestAMalformedLiteralStudyMemberIsInertAndDroppable(t *testing.T) {
	be, src, w := keyedFixture(t)
	if _, err := be.StudyForm(w, src, []string{"brief"}); err != nil {
		t.Fatal(err)
	}
	bad := src + ".secret"
	snap, err := be.FormState(w)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := snap.Get(form.StudiesKey)
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatal(err)
	}
	entries[bad] = json.RawMessage("true")
	obj, _ := json.Marshal(entries)
	if _, err := be.ApplyFormPrivileged(w, form.Build(form.Snapshot{}, map[string]json.RawMessage{form.StudiesKey: obj}, nil)); err != nil {
		t.Fatal(err)
	}
	if snap, _ = be.FormState(w); slices.Contains(form.Studies(snap), bad) {
		t.Fatalf("a malformed member reads as a study: %v", form.Studies(snap))
	}
	if _, err := be.DropForm(w, bad); err != nil {
		t.Fatalf("the malformed member could not be dropped: %v", err)
	}
	snap, err = be.FormState(w)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = snap.Get(form.StudiesKey)
	if strings.Contains(string(raw), "secret") {
		t.Fatalf("the malformed member is still on the form: %s", raw)
	}
	if got := form.StudyKeys(snap, src); !slices.Equal(got, []string{"brief"}) {
		t.Fatalf("the well-formed study changed: %v", got)
	}
}

func TestAWideningRacingADropNeverLeavesADeclaredStudyUnpinned(t *testing.T) {
	for round := 0; round < 100; round++ {
		be, src, w := keyedFixture(t)
		if _, err := be.StudyForm(w, src, []string{"queue.**"}); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			if _, err := be.StudyForm(w, src, []string{fmt.Sprintf("brief.r%d", round)}); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := be.DropForm(w, src); err != nil {
				t.Error(err)
			}
		}()
		wg.Wait()
		snap, err := be.FormState(w)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(form.Studies(snap), src) {
			continue
		}
		ix, err := be.StudyIndexOf(src)
		if err != nil {
			t.Fatal(err)
		}
		e, ok := ix.Studiers[strings.TrimPrefix(w, "@")]
		if !ok || e.Dropped {
			t.Fatalf("round %d: the study is declared but its index entry is %+v (present %v)", round, e, ok)
		}
	}
}
