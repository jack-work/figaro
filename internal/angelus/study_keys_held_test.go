package angelus_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
)

func studyKeysRig(t *testing.T) (lineageRig, string) {
	t.Helper()
	r := newLineageRig(t, "")
	made, err := r.call(asOwner(), rpc.MethodFormCreate, rpc.FormCreateRequest{Patch: heldPatch(t, map[string]any{"allowed": map[string]any{"top": "x", "deep": map[string]any{"secret": "y"}}, "hidden": "z"})})
	if err != nil {
		t.Fatal(err)
	}
	f := made.(rpc.FormCreateResponse).FormID
	r.ownerSets(t, r.child, map[string]any{form.ScopesKey: []string{"*:aria:self", "read:aria:" + f + "#allowed.deep.**"}})
	return r, f
}

func TestAFigaroCannotSetItsOwnStudyKeys(t *testing.T) {
	r, f := studyKeysRig(t)
	for _, glob := range []string{form.WholeFormGlob, "hidden"} {
		p := heldPatch(t, map[string]any{form.StudyGlobPath(f, glob): true})
		if err := r.ariaCall(t, true, r.child, rpc.MethodSet, r.child, rpc.SetRequest{Patch: *p}); err == nil {
			t.Errorf("a figaro set %s on its own form", form.StudyGlobPath(f, glob))
		}
	}
	snap, err := r.backend.FormState(r.child)
	if err != nil {
		t.Fatal(err)
	}
	if got := form.StudyGlobs(snap, f); len(got) != 0 {
		t.Fatalf("study keys on the figaro's form after refused sets: %v", got)
	}
}

func TestAHeldGlobTheStudierMayNotReadNeitherMergesNorRenders(t *testing.T) {
	r, f := studyKeysRig(t)
	orphan := form.Build(form.Snapshot{}, map[string]json.RawMessage{form.StudyGlobPath(f, "hidden"): json.RawMessage("true")}, nil)
	if _, err := r.backend.ApplyFormPrivileged(r.child, orphan); err != nil {
		t.Fatal(err)
	}
	if err := r.ariaCall(t, true, r.child, rpc.MethodStudy, r.child, rpc.StudyRequest{FormID: f, Keys: []string{"allowed.deep"}}); err == nil {
		t.Error("a study merged a held glob its studier may not read")
	}
	snap, err := r.backend.FormState(r.child)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(form.Studies(snap), f) && slices.Contains(form.StudyKeys(snap, f), "hidden") {
		t.Fatalf("the study renders the unreadable glob: keys %v", form.StudyKeys(snap, f))
	}
}
