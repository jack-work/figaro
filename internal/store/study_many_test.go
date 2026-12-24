package store

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestABatchOfStudiesRacingADeleteLeavesNoDanglingStudy(t *testing.T) {
	for _, stage := range []string{"marked", "decided"} {
		t.Run(stage, func(t *testing.T) {
			be, src, w := racingStudyDelete(t)
			other, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "kept"}))
			if err != nil {
				t.Fatal(err)
			}
			be.removeStage = func(id, at string) {
				if id == src && at == stage {
					be.StudyForms(w, []StudySpec{{Form: src}, {Form: other}})
				}
			}
			if err := be.Remove(src, false); err != nil {
				t.Fatal(err)
			}
			be.removeStage = nil
			requireNoDanglingStudy(t, be, w, src)
			be.CollectHusks()
			requireNoDanglingStudy(t, be, w, src)
			snap, err := be.FormState(w)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(studiesOf(snap), other) {
				t.Fatalf("the batch lost the study of %s, which no delete touched", other)
			}
		})
	}
}

func TestADeleteLandingWhileABatchChecksKeepsTheHuskItsStudyIsOwed(t *testing.T) {
	be, src, w := racingStudyDelete(t)
	other, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "kept"}))
	if err != nil {
		t.Fatal(err)
	}
	be.studyLanded = func(observer, source string) {
		if source == src {
			if err := be.Remove(src, false); err != nil {
				t.Error(err)
			}
		}
	}
	_, studyErr := be.StudyForms(w, []StudySpec{{Form: src}, {Form: other}})
	be.studyLanded = nil
	if studyErr != nil {
		t.Fatalf("a batch whose studies the delete saw was refused: %v", studyErr)
	}
	requireNoDanglingStudy(t, be, w, src)
	be.CollectHusks()
	if _, err := be.Studied(src); err != nil {
		t.Fatalf("the husk owed to a study that landed first was collected: %v", err)
	}
}

func TestABatchSaysGoingForASourceBeingDeletedOrMovedAndGoneForOneThatIsNot(t *testing.T) {
	be, src, w := racingStudyDelete(t)
	release := be.HoldGoing([]string{src})
	_, err := be.StudyForms(w, []StudySpec{{Form: src}})
	release()
	if !errors.Is(err, ErrSourceGoing) {
		t.Fatalf("a batch on a source going said %v, not that it is going", err)
	}
	if err := be.Remove(src, false); err != nil {
		t.Fatal(err)
	}
	be.CollectHusks()
	_, err = be.StudyForms(w, []StudySpec{{Form: src}})
	if err == nil || errors.Is(err, ErrSourceGoing) {
		t.Fatalf("a batch on a source that is gone said %v, not no such form", err)
	}
}

func batchOfTwo(t *testing.T, dir string) (be *XwalBackend, w string, srcs []string) {
	t.Helper()
	be, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { be.Close() })
	for range 2 {
		src, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "studied"}))
		if err != nil {
			t.Fatal(err)
		}
		srcs = append(srcs, src)
	}
	return be, newWatchers(t, be, 1)[0], srcs
}

// A delete reads the studiers a source holds, never the declarations: a batch
// that declares first and stops leaves a study the delete cannot see.
func TestABatchRegistersOnEverySourceBeforeItDeclares(t *testing.T) {
	dir := t.TempDir()
	be, w, srcs := batchOfTwo(t, dir)
	seen := 0
	be.studyRegistered = func(observer, _ string) {
		seen++
		for _, src := range srcs {
			if _, ok, _ := be.studyEntry(src, observer); !ok {
				t.Errorf("the batch goes on to declare and %s does not hold its register", src)
			}
			if declared, _ := be.StudiedBy(observer); slices.Contains(declared, src) {
				t.Errorf("%s was declared before every source held its register", src)
			}
		}
		panic(errCutHere)
	}
	func() {
		defer func() {
			if r := recover(); r != nil && r != errCutHere {
				panic(r)
			}
		}()
		be.StudyForms(w, []StudySpec{{Form: srcs[0]}, {Form: srcs[1]}})
	}()
	if seen != 1 {
		t.Fatalf("the batch passed %d times between its two steps, want one", seen)
	}
	be.studyRegistered = nil
	be.Close()
	again, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	for _, src := range srcs {
		if err := again.Remove(src, false); err != nil {
			t.Fatal(err)
		}
		if !again.IsHusk(src) {
			t.Fatalf("a delete right after the cut unlinked %s under a batch that had registered", src)
		}
	}
}

func TestABatchDeclaresOnlyWhatItsSourcesRegistered(t *testing.T) {
	for _, tc := range []struct {
		name    string
		refuse  []int
		wantErr bool
	}{
		{name: "every register lands"},
		{name: "one register is refused by its disk", refuse: []int{0}, wantErr: true},
		{name: "every register is refused by its disk", refuse: []int{0, 1}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			be, w, srcs := batchOfTwo(t, t.TempDir())
			broken := map[string]bool{}
			for _, i := range tc.refuse {
				broken[be.presentPath(srcs[i])] = true
				be.dropForm(srcs[i])
			}
			be.wrapPresent = func(p *presentFile) PresentStore {
				if broken[p.path] {
					return brokenDisk{p}
				}
				return p
			}
			t.Cleanup(func() { be.wrapPresent = nil })
			decl, err := be.StudyForms(w, []StudySpec{{Form: srcs[0]}, {Form: srcs[1]}})
			if (err != nil) != tc.wantErr {
				t.Fatalf("err %v, want an error %v", err, tc.wantErr)
			}
			declared, derr := be.StudiedBy(w)
			if derr != nil {
				t.Fatal(derr)
			}
			for i, src := range srcs {
				_, held := startOf(be, src, w)
				want := !slices.Contains(tc.refuse, i)
				if held != want || slices.Contains(declared, src) != want || slices.Contains(decl.Studies, src) != want {
					t.Fatalf("source %d: registered %v, declared %v, answered %v, want all %v", i, held,
						slices.Contains(declared, src), slices.Contains(decl.Studies, src), want)
				}
				if !want && !strings.Contains(err.Error(), src) {
					t.Fatalf("the refusal %q does not name %s", err, src)
				}
			}
		})
	}
}

func TestABatchRegistersAgainWhatWasDroppedBeforeItDeclared(t *testing.T) {
	be, w, srcs := batchOfTwo(t, t.TempDir())
	be.studyRegistered = func(observer, source string) {
		if source == srcs[1] {
			if err := be.dropStudy(source, observer); err != nil {
				t.Error(err)
			}
		}
	}
	if _, err := be.StudyForms(w, []StudySpec{{Form: srcs[0]}, {Form: srcs[1]}}); err != nil {
		t.Fatal(err)
	}
	be.studyRegistered = nil
	if e, held, err := be.studyEntry(srcs[1], w); err != nil || !held || e.Dropped {
		t.Fatalf("the batch was answered and %s holds %+v (held %v, err %v)", srcs[1], e, held, err)
	}
}
