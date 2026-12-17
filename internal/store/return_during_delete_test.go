package store_test

import (
	"encoding/json"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/internal/store"
)

func shipWhole(t *testing.T, from, to *store.XwalBackend, id, token string) {
	t.Helper()
	out, err := from.ExportComponent(id, token)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	digest, err := out.Digest()
	if err != nil {
		t.Fatal(err)
	}
	g, err := to.BeginImport(token, out.Component)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range out.Files {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		if err := g.Write(f.Node, f.Channel, f.Name, 0, data); err != nil {
			t.Fatal(err)
		}
	}
	if err := to.CommitImport(g, digest, out.Metas); err != nil {
		t.Fatal(err)
	}
	if err := from.RemoveMoved(out.Component, token, from.StudiersOfEach(out.Component.TrunkIDs())); err != nil {
		t.Fatal(err)
	}
}

func declaredBy(t *testing.T, be *store.XwalBackend, w string) []string {
	t.Helper()
	snap, err := be.FormState(w)
	if err != nil {
		t.Fatal(err)
	}
	return form.Studies(snap)
}

func toldOf(t *testing.T, be *store.XwalBackend, w, src, tail string) (deaths int, sawTail bool) {
	t.Helper()
	rows, err := be.OpenStudyDeltas(w)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range rows.Read() {
		for _, p := range e.Payload {
			if strings.Contains(string(p), tail) {
				sawTail = true
			}
			var ds map[string]livedoc.FormDelta
			if json.Unmarshal(p, &ds) == nil {
				if d, ok := ds[src]; ok && d.Event == livedoc.FormDeleted {
					deaths++
				}
			}
		}
	}
	return deaths, sawTail
}

// awayWhileItChanges studies src from a studier on home, moves the studier
// away, then changes src while it is gone: that change is the tail its study
// still owes it.
func awayWhileItChanges(t *testing.T) (home, away *store.XwalBackend, src, w string) {
	t.Helper()
	home, away = restudyBackend(t, ""), restudyBackend(t, "")
	outfit, err := home.CreateOutfit("o", restudyPatch(map[string]string{"credo": `"figaro"`}))
	if err != nil {
		t.Fatal(err)
	}
	src, _, err = home.CreateForm("", restudyPatch(map[string]string{"brief": `"b"`}))
	if err != nil {
		t.Fatal(err)
	}
	w, err = home.CreateConversation(outfit)
	if err != nil {
		t.Fatal(err)
	}
	restudyStudy(t, home, w, src)
	restudyRecord(t, home, w, nil)
	shipWhole(t, home, away, w, "feedf00d")
	if _, err := home.ApplyForm(src, restudyPatch(map[string]string{"tail": `"owed while away"`})); err != nil {
		t.Fatal(err)
	}
	return home, away, src, w
}

// A studier comes back while a delete of the form it studies runs. Back
// before the seal, it is told the death and the change made while it was
// away; back after it, its register is refused and it is told the death
// alone, the limit of a studier that was away when the form died.
func TestAStudierReturningDuringADeleteIsToldTheDeathAndTheTail(t *testing.T) {
	for stage, wantTail := range map[string]bool{"marked": true, "decided": false} {
		t.Run(stage, func(t *testing.T) {
			home, away, src, w := awayWhileItChanges(t)
			var once sync.Once
			home.SetRemoveStageForTest(func(id, at string) {
				if id == src && at == stage {
					once.Do(func() { shipWhole(t, away, home, w, "beefcafe") })
				}
			})
			err := home.Remove(src, false)
			home.SetRemoveStageForTest(nil)
			if err != nil {
				t.Fatal(err)
			}
			home.SetObservedForms(w, declaredBy(t, home, w))
			restudyRecord(t, home, w, nil)
			restudyRecord(t, home, w, nil)
			deaths, tail := toldOf(t, home, w, src, "owed while away")
			if deaths != 1 {
				t.Fatalf("the returned studier was told the death %d times", deaths)
			}
			if tail != wantTail {
				t.Fatalf("the change made while the studier was away was told %v, want %v", tail, wantTail)
			}
		})
	}
}

// The form is held going by a move of it that does not leave (or by any
// going that ends with the form still here). A studier returning inside that
// window keeps its study and is told what changed.
func TestAStudierReturningWhileItsFormIsGoingKeepsTheStudy(t *testing.T) {
	home, away, src, w := awayWhileItChanges(t)
	release := home.HoldGoing([]string{src})
	shipWhole(t, away, home, w, "beefcafe")
	release()
	declared := declaredBy(t, home, w)
	if !slices.Contains(declared, src) {
		t.Fatalf("the study of a form that stayed here was ended with no word: declares %v", declared)
	}
	home.SetObservedForms(w, declared)
	restudyRecord(t, home, w, nil)
	if deaths, tail := toldOf(t, home, w, src, "owed while away"); deaths != 0 || !tail {
		t.Fatalf("deaths %d, tail told %v", deaths, tail)
	}
}
