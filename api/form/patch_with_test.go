package form

import (
	"encoding/json"
	"testing"
)

func TestWithSetsTheMemberAndKeepsTheRestOfThePatch(t *testing.T) {
	base := Patch{}.With("name", json.RawMessage(`"a seat"`))
	base.Object.Update = map[string]Patch{"target-aria": {Scalar: &ScalarPatch{
		Before: NewValue(json.RawMessage(`"old"`)), After: NewValue(json.RawMessage(`"older"`)),
	}}}

	got := base.With("target-aria", json.RawMessage(`"me"`))

	if _, ok := base.Object.Set["target-aria"]; ok {
		t.Fatal("With changed the patch it was given")
	}
	if _, ok := got.Object.Update["target-aria"]; ok {
		t.Fatal("With left an update of the member it sets")
	}
	snap, err := got.Apply(NewValue(json.RawMessage(`{}`)))
	if err != nil {
		t.Fatal(err)
	}
	if string(snap.Raw()) != `{"name":"a seat","target-aria":"me"}` {
		t.Fatalf("applied to empty: %s", snap.Raw())
	}
}

func TestWithOnIdentityMatchesBuildFromEmpty(t *testing.T) {
	raw := json.RawMessage(`"me"`)
	want := Build(Snapshot{}, map[string]json.RawMessage{"target-aria": raw}, nil)
	got := Patch{}.With("target-aria", raw)
	a, _ := json.Marshal(want)
	b, _ := json.Marshal(got)
	if string(a) != string(b) {
		t.Fatalf("With %s, Build %s", b, a)
	}
}
