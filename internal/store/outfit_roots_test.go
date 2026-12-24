package store

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
)

func bigOutfit() map[string]json.RawMessage {
	credo, _ := json.Marshal(strings.Repeat("a long credo line. ", 400))
	return map[string]json.RawMessage{
		"system.provider":       json.RawMessage(`"mock"`),
		"credo":                 credo,
		"system.outfit_version": json.RawMessage(`"v1"`),
	}
}

func TestABirthWritesOnlyWhatItChangesOfItsInheritedForm(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	root, _, err := be.CreateForm("", form.Build(form.Snapshot{}, bigOutfit(), nil))
	if err != nil {
		t.Fatal(err)
	}
	redress := bigOutfit()
	redress["note"] = json.RawMessage(`"child"`)
	child, _, err := be.ForkWith(root, 0, form.Build(form.Snapshot{}, redress, nil))
	if err != nil {
		t.Fatal(err)
	}
	birth := lastFormPatch(t, be, child)
	raw, err := json.Marshal(birth)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "long credo") {
		t.Fatalf("birth patch rewrites the inherited credo: %d bytes", len(raw))
	}
	got, err := be.FormState(child)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range redress {
		v, ok := got.Get(key)
		if !ok || !form.NewValue(v).Equal(form.NewValue(want)) {
			t.Fatalf("child %s = %s, want %s", key, v, want)
		}
	}
}

func TestABoundBirthIsReducedAfterTheBoundIsWritten(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	parent, _, err := be.CreateForm("", form.Build(form.Snapshot{}, bigOutfit(), nil))
	if err != nil {
		t.Fatal(err)
	}
	held := map[string]json.RawMessage{
		"system.sandbox.bound": json.RawMessage(`true`),
		"credo":                bigOutfit()["credo"],
	}
	bound := BoundBy(func(form.Snapshot) (message.Patch, error) {
		return form.Build(form.Snapshot{}, held, nil), nil
	})
	redress := bigOutfit()
	delete(redress, "credo")
	redress["note"] = json.RawMessage(`"child"`)
	child, _, err := be.ForkWith(parent, 0, form.Build(form.Snapshot{}, redress, nil), bound)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(lastFormPatch(t, be, child))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "long credo") {
		t.Fatalf("a bound birth rewrites the inherited credo: %d bytes", len(raw))
	}
	got, err := be.FormState(child)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range held {
		v, ok := got.Get(key)
		if !ok || !form.NewValue(v).Equal(form.NewValue(want)) {
			t.Fatalf("child %s = %s, want %s", key, v, want)
		}
	}
}

func TestASupersededDefaultFormGoesWhenNothingIsBornFromIt(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	mint := func() string {
		t.Helper()
		id, version, err := be.CreateForm("", form.Build(form.Snapshot{}, bigOutfit(), nil), Template())
		if err != nil {
			t.Fatal(err)
		}
		if err := be.SaveDefaultForm(&DefaultFormRecord{FormID: id, BirthVersion: version}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	hosting := mint()
	if _, _, err := be.ForkWith(hosting, 0, form.Build(form.Snapshot{}, map[string]json.RawMessage{"note": json.RawMessage(`"aria"`)}, nil)); err != nil {
		t.Fatal(err)
	}
	empty := mint()
	edited := mint()
	if _, err := be.ApplyFormPrivileged(edited, form.Build(form.Snapshot{}, map[string]json.RawMessage{"note": json.RawMessage(`"kept edit"`)}, nil)); err != nil {
		t.Fatal(err)
	}
	userForm, _, err := be.CreateForm("", form.Build(form.Snapshot{}, bigOutfit(), nil), MintedBy("owner"), AtRoot())
	if err != nil {
		t.Fatal(err)
	}
	current := mint()

	collected := be.CollectSupersededDefaultForms()
	if len(collected) != 1 || collected[0] != empty {
		t.Fatalf("collected %v, want only %s", collected, empty)
	}
	for _, id := range []string{hosting, edited, userForm, current} {
		if _, ok := be.NodeLink(id); !ok {
			t.Fatalf("%s was collected", id)
		}
	}
	if _, ok := be.NodeLink(empty); ok {
		t.Fatalf("%s survived its collection", empty)
	}
}

// Most figaros are drawn under another figaro and not under the default form
// they were born from, but their history runs through it. It stays for them: to
// collect it would copy that history into each, under the lock of the deletes.
func TestASupersededDefaultFormStaysForWhoeverWasBornFromIt(t *testing.T) {
	b := drawnBackend(t, t.TempDir())
	mint := func() string {
		t.Helper()
		id, version, err := b.CreateForm("", form.Build(form.Snapshot{}, bigOutfit(), nil), Template())
		if err != nil {
			t.Fatal(err)
		}
		if err := b.SaveDefaultForm(&DefaultFormRecord{FormID: id, BirthVersion: version}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	home := newWatchers(t, b, 1)[0]
	old := mint()
	drawn := map[string]string{}
	for _, name := range []string{"one", "two", "three"} {
		id, _, err := b.ForkWith(old, 0, birth(name))
		if err != nil {
			t.Fatal(err)
		}
		drawn[id] = home
	}
	if err := b.Arrange(drawn, nil, nil); err != nil {
		t.Fatal(err)
	}
	mint()
	b.SetDetachCarry(func(ids []string) error {
		t.Errorf("%v are cut free of a form that nobody deleted", ids)
		return nil
	})
	if got := b.CollectSupersededDefaultForms(); len(got) != 0 {
		t.Fatalf("collected %v, though three figaros were born from it", got)
	}
	for id := range drawn {
		if up, _ := b.store.TopologyAdjacency().From(id); up != old {
			t.Fatalf("the history of %s runs through %q, want %s", id, up, old)
		}
	}
	if _, _, err := b.ForkWith(old, 0, birth("late")); err != nil {
		t.Fatalf("a birth from the form that stayed: %v", err)
	}
}

func TestACollectionKilledBeforeItsRecordIsSavedForgetsTheGoneForm(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	gone := "@0000000000000000000000000000dead"
	live, liveVersion, err := be.CreateForm("", form.Build(form.Snapshot{}, bigOutfit(), nil), Template())
	if err != nil {
		t.Fatal(err)
	}
	if err := be.SaveDefaultForm(&DefaultFormRecord{FormID: live, BirthVersion: liveVersion}); err != nil {
		t.Fatal(err)
	}
	if err := be.recordDefaultForm(DefaultFormRecord{FormID: gone, BirthVersion: 1}); err != nil {
		t.Fatal(err)
	}
	if got := be.CollectSupersededDefaultForms(); len(got) != 0 {
		t.Fatalf("collected %v from a record whose form is gone", got)
	}
	left, err := be.supersededDefaultForms()
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("records %v still name a form that is gone", left)
	}
}

func TestASupersededDefaultFormADeclaredStudierReadsStays(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	old, version, err := be.CreateForm("", form.Build(form.Snapshot{}, bigOutfit(), nil), Template())
	if err != nil {
		t.Fatal(err)
	}
	if err := be.SaveDefaultForm(&DefaultFormRecord{FormID: old, BirthVersion: version}); err != nil {
		t.Fatal(err)
	}
	studier, _, err := be.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{"note": json.RawMessage(`"studier"`)}, nil), MintedBy("owner"), AtRoot())
	if err != nil {
		t.Fatal(err)
	}
	declared := map[string]json.RawMessage{
		form.StudyPath(old):                         json.RawMessage("true"),
		form.StudyGlobPath(old, form.WholeFormGlob): json.RawMessage("true"),
	}
	if _, err := be.ApplyFormPrivileged(studier, form.Build(form.Snapshot{}, declared, nil)); err != nil {
		t.Fatal(err)
	}
	current, cv, err := be.CreateForm("", form.Build(form.Snapshot{}, bigOutfit(), nil), Template())
	if err != nil {
		t.Fatal(err)
	}
	if err := be.SaveDefaultForm(&DefaultFormRecord{FormID: current, BirthVersion: cv}); err != nil {
		t.Fatal(err)
	}
	be.ReconcileStudyIndex()
	if got := be.CollectSupersededDefaultForms(); len(got) != 0 {
		t.Fatalf("collected %v, which a figaro declares it studies", got)
	}
	if _, ok := be.NodeLink(old); !ok {
		t.Fatalf("%s was collected while declared", old)
	}
}

func TestACollectedDefaultFormLeavesNoCachedForm(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	old, version, err := be.CreateForm("", form.Build(form.Snapshot{}, bigOutfit(), nil), Template())
	if err != nil {
		t.Fatal(err)
	}
	if err := be.SaveDefaultForm(&DefaultFormRecord{FormID: old, BirthVersion: version}); err != nil {
		t.Fatal(err)
	}
	if _, err := be.form(old); err != nil {
		t.Fatal(err)
	}
	current, cv, err := be.CreateForm("", form.Build(form.Snapshot{}, bigOutfit(), nil), Template())
	if err != nil {
		t.Fatal(err)
	}
	if err := be.SaveDefaultForm(&DefaultFormRecord{FormID: current, BirthVersion: cv}); err != nil {
		t.Fatal(err)
	}
	if got := be.CollectSupersededDefaultForms(); len(got) != 1 || got[0] != old {
		t.Fatalf("collected %v, want %s", got, old)
	}
	be.mu.Lock()
	_, cached := be.forms[old]
	be.mu.Unlock()
	if cached {
		t.Fatalf("%s is still cached after its collection", old)
	}
}

func TestASaveDoesNotWaitForARunningCollection(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	mint := func() string {
		t.Helper()
		id, version, err := be.CreateForm("", form.Build(form.Snapshot{}, bigOutfit(), nil), Template())
		if err != nil {
			t.Fatal(err)
		}
		if err := be.SaveDefaultForm(&DefaultFormRecord{FormID: id, BirthVersion: version}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	old := mint()
	mint()
	deciding := make(chan struct{})
	release := make(chan struct{})
	be.SetRemoveStageForTest(func(id, stage string) {
		if id == old && stage == "decided" {
			close(deciding)
			<-release
		}
	})
	collected := make(chan []string, 1)
	go func() { collected <- be.CollectSupersededDefaultForms() }()
	<-deciding
	saved := make(chan error, 1)
	go func() {
		id, version, err := be.CreateForm("", form.Build(form.Snapshot{}, bigOutfit(), nil), Template())
		if err == nil {
			err = be.SaveDefaultForm(&DefaultFormRecord{FormID: id, BirthVersion: version})
		}
		saved <- err
	}()
	select {
	case err := <-saved:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a save waited for a collection that was still deciding")
	}
	close(release)
	if got := <-collected; len(got) != 1 || got[0] != old {
		t.Fatalf("collected %v, want only %s", got, old)
	}
}

func TestEveryDefaultFormSavedAtOnceIsCurrentOrSuperseded(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	const savers = 8
	ids := make([]string, savers)
	var wg sync.WaitGroup
	for i := range savers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, version, err := be.CreateForm("", form.Build(form.Snapshot{}, bigOutfit(), nil), Template())
			if err != nil {
				t.Error(err)
				return
			}
			ids[i] = id
			if err := be.SaveDefaultForm(&DefaultFormRecord{FormID: id, BirthVersion: version}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	current, err := be.LoadDefaultForm()
	if err != nil || current == nil {
		t.Fatalf("current %v, %v", current, err)
	}
	superseded, err := be.supersededDefaultForms()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if id != current.FormID && !hasDefaultForm(superseded, id) {
			t.Fatalf("%s is neither current nor superseded: it would never be collected", id)
		}
	}
}

func hasDefaultForm(records []DefaultFormRecord, id string) bool {
	for _, rec := range records {
		if rec.FormID == id {
			return true
		}
	}
	return false
}

func TestADefaultFormNotYetSavedIsNotCollected(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	mint := func() (string, uint64) {
		t.Helper()
		id, version, err := be.CreateForm("", form.Build(form.Snapshot{}, bigOutfit(), nil), Template())
		if err != nil {
			t.Fatal(err)
		}
		return id, version
	}
	first, fv := mint()
	if err := be.SaveDefaultForm(&DefaultFormRecord{FormID: first, BirthVersion: fv}); err != nil {
		t.Fatal(err)
	}
	second, sv := mint()
	if err := be.SaveDefaultForm(&DefaultFormRecord{FormID: second, BirthVersion: sv}); err != nil {
		t.Fatal(err)
	}
	unsaved, _ := mint()
	got := be.CollectSupersededDefaultForms()
	if len(got) != 1 || got[0] != first {
		t.Fatalf("collected %v, want only %s", got, first)
	}
	if _, ok := be.NodeLink(unsaved); !ok {
		t.Fatalf("%s was collected before it was saved", unsaved)
	}
}
