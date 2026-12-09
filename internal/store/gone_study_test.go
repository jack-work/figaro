//go:build !windows

package store

import (
	"slices"
	"testing"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/arialog"
)

func appendIR(t *testing.T, be *XwalBackend, aria string) arialog.Entry[message.Message] {
	t.Helper()
	log, err := be.OpenFigIR(aria)
	if err != nil {
		t.Fatal(err)
	}
	e, err := log.Append(arialog.Entry[message.Message]{Payload: message.Message{Role: message.RoleInput}})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestADeclaredFormThatIsGoneIsToldOnceAndTheStudyEnds(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { be.Close() })
	src, _, err := be.CreateForm("", setPatch(map[string]string{"brief": "dangling"}))
	if err != nil {
		t.Fatal(err)
	}
	w := newWatchers(t, be, 1)[0]
	decl, err := be.StudyForm(w, src, nil)
	if err != nil {
		t.Fatal(err)
	}
	be.SetObservedForms(w, decl.Studies)
	if e := appendIR(t, be, w); e.StudyVersions[src] == 0 || len(e.StudyGone) > 0 {
		t.Fatalf("a live studied form is stamped %v, gone %v", e.StudyVersions, e.StudyGone)
	}
	if err := be.store.removeLeaf(src, false, nil, nil, be.bury, be.unlinked); err != nil {
		t.Fatal(err)
	}
	e := appendIR(t, be, w)
	if !slices.Equal(e.StudyGone, []string{src}) {
		t.Fatalf("a declared form that is gone is not told: gone %v", e.StudyGone)
	}
	if v, ok := e.StudyVersions[src]; ok {
		t.Fatalf("the gone form's stamp %d leaks into the study versions", v)
	}
	for i := 0; i < 2; i++ {
		if err := be.DropGoneStudy(w, src); err != nil {
			t.Fatalf("drop %d: %v", i, err)
		}
	}
	snap, err := be.FormState(w)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(studiesOf(snap), src) {
		t.Fatal("the study of a gone form outlived its death")
	}
	if e := appendIR(t, be, w); len(e.StudyGone) > 0 {
		t.Fatalf("a dropped study is still told gone: %v", e.StudyGone)
	}
}
