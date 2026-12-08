package store

import (
	"encoding/json"
	"strings"
	"testing"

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

func TestACollectionKilledBeforeItsRecordIsSavedForgetsTheGoneForm(t *testing.T) {
	be, err := NewXwalBackend(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	gone := "@0000000000000000000000000000dead"
	if err := be.saveSupersededDefaultForms([]DefaultFormRecord{{FormID: gone, BirthVersion: 1}}); err != nil {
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
	declared, _ := json.Marshal([]string{old})
	if _, err := be.ApplyFormPrivileged(studier, form.Build(form.Snapshot{}, map[string]json.RawMessage{StudiesKey: declared}, nil)); err != nil {
		t.Fatal(err)
	}
	current, cv, err := be.CreateForm("", form.Build(form.Snapshot{}, bigOutfit(), nil), Template())
	if err != nil {
		t.Fatal(err)
	}
	if err := be.SaveDefaultForm(&DefaultFormRecord{FormID: current, BirthVersion: cv}); err != nil {
		t.Fatal(err)
	}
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
