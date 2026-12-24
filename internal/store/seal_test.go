package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type sealRow struct {
	name        string
	children    int
	study       map[int]bool
	drop        map[int]bool
	atMarked    map[int]bool
	atDecided   map[int]bool
	corrupt     bool
	wantHusk    map[int]bool
	wantGone    map[int]bool
	wantRefused bool
}

func TestADeleteDecidesHuskOrUnlinkInEachMembersWriter(t *testing.T) {
	cases := []sealRow{
		{name: "an unstudied form is sealed for its unlink and unlinked, its file with it",
			wantGone: map[int]bool{0: true}},
		{name: "a studied form is sealed as a husk",
			study: map[int]bool{0: true}, wantHusk: map[int]bool{0: true}},
		{name: "a dropped studier still keeps a husk",
			study: map[int]bool{0: true}, drop: map[int]bool{0: true}, wantHusk: map[int]bool{0: true}},
		{name: "a register that lands before the seal keeps a husk",
			atMarked: map[int]bool{0: true}, wantHusk: map[int]bool{0: true}},
		{name: "a register that lands after the seal is refused and leaves nothing behind",
			atDecided: map[int]bool{0: true}, wantGone: map[int]bool{0: true}, wantRefused: true},
		{name: "a studied child keeps its parent as a husk",
			children: 1, study: map[int]bool{1: true}, wantHusk: map[int]bool{0: true, 1: true}},
		{name: "an unstudied sibling beside a studied husk is unlinked",
			children: 2, study: map[int]bool{1: true}, wantHusk: map[int]bool{0: true, 1: true}, wantGone: map[int]bool{2: true}},
		{name: "a register on the sibling before its seal keeps it too",
			children: 2, study: map[int]bool{1: true}, atMarked: map[int]bool{2: true}, wantHusk: map[int]bool{0: true, 1: true, 2: true}},
		{name: "an unreadable studier set keeps a husk",
			corrupt: true, wantHusk: map[int]bool{0: true}},
		{name: "an unreadable studier set still takes a register, and the husk stays",
			corrupt: true, atMarked: map[int]bool{0: true}, wantHusk: map[int]bool{0: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			be, err := NewXwalBackend(t.TempDir(), 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { be.Close() })
			root, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "doomed"}))
			if err != nil {
				t.Fatal(err)
			}
			ids := []string{root}
			for i := 0; i < tc.children; i++ {
				c, _, err := be.CreateForm(root, setPatch(map[string]string{"brief": "child"}))
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, c)
			}
			ws := newWatchers(t, be, len(ids))
			for i := range ids {
				if tc.study[i] {
					if _, err := be.StudyForm(ws[i], ids[i], nil); err != nil {
						t.Fatal(err)
					}
				}
				if tc.drop[i] {
					if _, err := be.DropForm(ws[i], ids[i]); err != nil {
						t.Fatal(err)
					}
				}
			}
			if tc.corrupt {
				if err := os.MkdirAll(filepath.Dir(be.presentPath(root)), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(be.presentPath(root), []byte(`{"version":`), 0o600); err != nil {
					t.Fatal(err)
				}
				be.dropForm(root)
			}
			refused := false
			be.removeStage = func(id, at string) {
				for i := range ids {
					if (at == "marked" && tc.atMarked[i]) || (at == "decided" && tc.atDecided[i]) {
						if _, err := be.retainStudy(ids[i], ws[i], 1); err != nil {
							refused = true
						}
					}
				}
			}
			if err := be.Remove(root, tc.children > 0); err != nil {
				t.Fatal(err)
			}
			be.removeStage = nil
			if refused != tc.wantRefused {
				t.Fatalf("a register was refused: %v, want %v", refused, tc.wantRefused)
			}
			for i, id := range ids {
				_, here := be.store.trunks.Kind(id)
				switch {
				case tc.wantHusk[i]:
					if !here || !be.IsHusk(id) {
						t.Fatalf("member %d: here %v husk %v, want a husk", i, here, be.IsHusk(id))
					}
				case tc.wantGone[i]:
					if here {
						t.Fatalf("member %d is still here, want it unlinked", i)
					}
					if _, err := os.Stat(be.presentPath(id)); !os.IsNotExist(err) {
						t.Fatalf("member %d left its present file: %v", i, err)
					}
				}
			}
		})
	}
}

func TestAnOpenFinishesTheUnlinkTheSealRecorded(t *testing.T) {
	cases := []struct {
		name       string
		studied    bool
		lateStudy  bool
		wantHere   bool
		wantRefuse bool
	}{
		{name: "a form sealed for its unlink and cut before it is unlinked at the next open"},
		{name: "a register after the seal is refused, and the open does not decide again",
			lateStudy: true, wantRefuse: true},
		{name: "a form sealed as a husk stays a husk across the open",
			studied: true, wantHere: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			be, err := NewXwalBackend(dir, 0)
			if err != nil {
				t.Fatal(err)
			}
			src, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "doomed"}))
			if err != nil {
				t.Fatal(err)
			}
			ws := newWatchers(t, be, 2)
			if tc.studied {
				if _, err := be.StudyForm(ws[0], src, nil); err != nil {
					t.Fatal(err)
				}
			}
			husk, err := be.sealDeleted(src, false, 0)
			if err != nil {
				t.Fatal(err)
			}
			if husk != tc.studied {
				t.Fatalf("sealed husk %v, want %v", husk, tc.studied)
			}
			if tc.lateStudy {
				_, err := be.retainStudy(src, ws[1], 1)
				if (err != nil) != tc.wantRefuse {
					t.Fatalf("a register after the seal: err %v, want refused %v", err, tc.wantRefuse)
				}
			}
			if husk {
				be.buryAsHusk(src)
			} else {
				be.bury([]string{src})
			}
			be.Close()
			again, err := NewXwalBackend(dir, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer again.Close()
			if _, here := again.store.trunks.Kind(src); here != tc.wantHere {
				t.Fatalf("after the open the form is here %v, want %v", here, tc.wantHere)
			}
			if tc.wantHere && !again.IsHusk(src) {
				t.Fatal("the husk came back as something else")
			}
		})
	}
}

func TestAConditionalDeleteSealsOnlyAtTheVersionItRead(t *testing.T) {
	cases := []struct {
		name     string
		between  string
		children int
		wantErr  error
		wantHere bool
		wantHusk bool
	}{
		{name: "nothing between the read and the rm: unlinked"},
		{name: "a patched write between: refused naming the version, nothing sealed",
			between: "write", wantErr: ErrFormMoved, wantHere: true},
		{name: "a study between: not refused, the form is kept as a husk",
			between: "study", wantHere: true, wantHusk: true},
		{name: "a form with a child: refused, nothing sealed",
			children: 1, wantErr: errConditionalSet, wantHere: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			be, err := NewXwalBackend(t.TempDir(), 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { be.Close() })
			src, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "doomed"}))
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < tc.children; i++ {
				if _, _, err := be.CreateForm(src, setPatch(map[string]string{"brief": "child"})); err != nil {
					t.Fatal(err)
				}
			}
			read, err := be.FormVersion(src)
			if err != nil {
				t.Fatal(err)
			}
			switch tc.between {
			case "write":
				if _, err := be.ApplyForm(src, setPatch(map[string]string{"brief": "changed"})); err != nil {
					t.Fatal(err)
				}
			case "study":
				if _, err := be.StudyForm(newWatchers(t, be, 1)[0], src, nil); err != nil {
					t.Fatal(err)
				}
			}
			err = be.HierarchyEngine().Remove(src, tc.children > 0, nil, nil, read)
			if tc.wantErr == errConditionalSet {
				if err == nil || !strings.Contains(err.Error(), "a conditional delete takes one form") {
					t.Fatalf("err %v, want the one-form refusal", err)
				}
			} else if !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && err != nil) {
				t.Fatalf("err %v, want %v", err, tc.wantErr)
			}
			_, here := be.store.trunks.Kind(src)
			if here != tc.wantHere || be.IsHusk(src) != tc.wantHusk {
				t.Fatalf("here %v husk %v, want here %v husk %v", here, be.IsHusk(src), tc.wantHere, tc.wantHusk)
			}
			if tc.wantErr != nil {
				if f, err := be.form(src); err != nil || f.Tombstoned() {
					t.Fatalf("a refused conditional delete sealed the form (%v)", err)
				}
			}
		})
	}
}

var errConditionalSet = errors.New("a conditional delete takes one form")

func TestAStudyRegistersOnTheSourceBeforeItDeclares(t *testing.T) {
	for _, crash := range []bool{false, true} {
		t.Run(fmt.Sprintf("cut between the two %v", crash), func(t *testing.T) {
			dir := t.TempDir()
			be, err := NewXwalBackend(dir, 0)
			if err != nil {
				t.Fatal(err)
			}
			src, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "studied"}))
			if err != nil {
				t.Fatal(err)
			}
			w := newWatchers(t, be, 1)[0]
			seen := false
			be.studyRegistered = func(observer, source string) {
				seen = true
				if _, ok, _ := be.studyEntry(source, observer); !ok {
					t.Error("the study declared before the source held its registration")
				}
				if declared, _ := be.StudiedBy(observer); slices.Contains(declared, source) {
					t.Error("the bound form declared the study before the source registered it")
				}
				if crash {
					panic(errCutHere)
				}
			}
			func() {
				defer func() {
					if r := recover(); r != nil && r != errCutHere {
						panic(r)
					}
				}()
				if _, err := be.StudyForm(w, src, nil); err != nil {
					t.Fatal(err)
				}
			}()
			if !seen {
				t.Fatal("the study never passed between its two steps")
			}
			be.studyRegistered = nil
			be.Close()
			again, err := NewXwalBackend(dir, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer again.Close()
			if _, held, err := again.studyEntry(src, w); err != nil || !held {
				t.Fatalf("after the reopen the source does not hold the registration (%v)", err)
			}
			if err := again.HierarchyEngine().Remove(src, false, nil, nil, 0); err != nil {
				t.Fatal(err)
			}
			if !again.IsHusk(src) {
				t.Fatal("a registration, declared or not, did not keep a husk")
			}
			if !crash {
				return
			}
			again.ReconcileStudyIndex()
			if n := again.CollectHusks(); n != 1 {
				t.Fatalf("the reconcile left the stray registration: collected %d, want 1", n)
			}
		})
	}
}

var errCutHere = errors.New("cut between register and declare")

func TestAConditionalDeleteRefusesWhatHasNoVersionToJudge(t *testing.T) {
	be := moveBackend(t)
	outfit, err := be.CreateOutfit("o", setPatch(map[string]string{"credo": "figaro"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := be.sealForDelete([]string{outfit}, 7); err == nil {
		t.Fatal("a delete at a version went on over a node whose version nobody judged")
	}
	if _, _, err := be.sealForDelete([]string{outfit}, 0); err != nil {
		t.Fatalf("a delete with no version is refused: %v", err)
	}
}
