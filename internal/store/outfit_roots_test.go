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
