package store_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/formdelta"
	"github.com/jack-work/figaro/internal/store"
)

func restudyBackend(t *testing.T, dir string) *store.XwalBackend {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
	}
	be, err := store.NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { be.Close() })
	return be
}

func restudyPatch(kv map[string]string) message.Patch {
	set := map[string]json.RawMessage{}
	for k, v := range kv {
		set[k] = json.RawMessage(v)
	}
	return form.Build(form.Snapshot{}, set, nil)
}

func restudyRecord(t *testing.T, be *store.XwalBackend, w string, mark *message.StudyMark) arialog.Entry[message.Message] {
	t.Helper()
	log, err := be.OpenFigIR(w)
	if err != nil {
		t.Fatal(err)
	}
	role := message.RoleOutput
	if mark != nil {
		role = message.RoleInput
	}
	e, err := log.Append(arialog.Entry[message.Message]{Payload: message.Message{Role: role, Study: mark}})
	if err != nil {
		t.Fatal(err)
	}
	if err := formdelta.RecordDelivered(be, w, log, e); err != nil {
		t.Fatal(err)
	}
	return e
}

func restudyRow(t *testing.T, be *store.XwalBackend, w string, lt uint64) (map[string]livedoc.FormDelta, bool) {
	t.Helper()
	rows, err := be.OpenStudyDeltas(w)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows.Read() {
		if r.FigaroLT != lt || len(r.Payload) != 1 {
			continue
		}
		var ds map[string]livedoc.FormDelta
		if err := json.Unmarshal(r.Payload[0], &ds); err != nil {
			t.Fatal(err)
		}
		return ds, true
	}
	return nil, false
}

func restudyKeys(m map[string]livedoc.FormDelta) []string {
	var out []string
	for k, d := range m {
		out = append(out, k+":"+string(d.Event))
	}
	slices.Sort(out)
	return out
}

func restudyStudy(t *testing.T, be *store.XwalBackend, w, a string) {
	t.Helper()
	decl, err := be.StudyForm(w, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	be.SetObservedForms(w, decl.Studies)
}

func restudyDrop(t *testing.T, be *store.XwalBackend, w, a string) {
	t.Helper()
	decl, err := be.DropForm(w, a)
	if err != nil {
		t.Fatal(err)
	}
	be.SetObservedForms(w, decl.Studies)
}

// A drop then a restudy is a fresh study: the restudy's first row is the whole
// form, whether or not the drop mark itself carried a stamp.
func TestADropThenARestudyStartsWhole(t *testing.T) {
	for _, mode := range []string{"changed", "unchanged", "otherStudy"} {
		t.Run(mode, func(t *testing.T) {
			be := restudyBackend(t, "")
			outfit, err := be.CreateOutfit("o", restudyPatch(map[string]string{"system.model": `"m"`}))
			if err != nil {
				t.Fatal(err)
			}
			w, _ := be.CreateConversation(outfit)
			a, _, err := be.CreateForm("", restudyPatch(map[string]string{"brief": `"b"`}))
			if err != nil {
				t.Fatal(err)
			}
			if mode == "otherStudy" {
				g, _, err := be.CreateForm("", restudyPatch(map[string]string{"x": `"1"`}))
				if err != nil {
					t.Fatal(err)
				}
				restudyStudy(t, be, w, g)
			}
			restudyStudy(t, be, w, a)
			restudyRecord(t, be, w, &message.StudyMark{FormID: a, Began: true})
			if _, err := be.ApplyForm(a, restudyPatch(map[string]string{"k": `"1"`})); err != nil {
				t.Fatal(err)
			}
			restudyRecord(t, be, w, nil)
			restudyDrop(t, be, w, a)
			restudyRecord(t, be, w, &message.StudyMark{FormID: a, Began: false})
			if mode != "unchanged" {
				if _, err := be.ApplyForm(a, restudyPatch(map[string]string{"k2": `"2"`})); err != nil {
					t.Fatal(err)
				}
			}
			restudyStudy(t, be, w, a)
			s := restudyRecord(t, be, w, &message.StudyMark{FormID: a, Began: true})
			row, _ := restudyRow(t, be, w, s.LT)
			_, brief := row[a+".brief"]
			_, k := row[a+".k"]
			if !brief || !k {
				t.Errorf("the restudy's first row is not the whole form (brief %v, k %v): %v", brief, k, restudyKeys(row))
			}
		})
	}
}

// A rebaseline owed to a study is owed to that study only: a drop forgets it,
// so a restudy before the drop settles starts whole, not rebased on the old view.
func TestADropForgetsTheRebaselineItsStudyWasOwed(t *testing.T) {
	be := restudyBackend(t, "")
	outfit, err := be.CreateOutfit("o", restudyPatch(map[string]string{"system.model": `"m"`}))
	if err != nil {
		t.Fatal(err)
	}
	w, _ := be.CreateConversation(outfit)
	a, _, err := be.CreateForm("", restudyPatch(map[string]string{"brief": `"b"`}))
	if err != nil {
		t.Fatal(err)
	}
	restudyStudy(t, be, w, a)
	if err := be.MarkStudyRebase(w, a, true); err != nil {
		t.Fatal(err)
	}
	restudyDrop(t, be, w, a)
	if be.StudyRebaseOwed(w, a) {
		t.Fatal("the dropped study's rebaseline is still owed: a restudy before settle is rebased on the view from before the drop")
	}
}
