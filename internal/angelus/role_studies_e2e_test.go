package angelus_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
)

func (r lineageRig) ownerForm(t *testing.T, keys map[string]any) string {
	t.Helper()
	out, err := r.call(asOwner(), rpc.MethodFormCreate, rpc.FormCreateRequest{Patch: heldPatch(t, keys)})
	if err != nil {
		t.Fatal(err)
	}
	return out.(rpc.FormCreateResponse).FormID
}

func TestARolesDeclaredStudyIsJudgedByTheHoldersReadNotTheCasters(t *testing.T) {
	r := newLineageRig(t, "")
	open := r.ownerForm(t, map[string]any{"queue.a": "x"})
	secret := r.ownerForm(t, map[string]any{"queue.a": "y"})
	keyed := r.ownerForm(t, map[string]any{"queue.a": "z", "other": "w"})
	keyedWhole := r.ownerForm(t, map[string]any{"queue.a": "v"})
	r.ownerSets(t, r.child, map[string]any{form.ScopesKey: []string{
		"read:aria:" + open, "read:aria:" + keyed + "#queue.**", "read:aria:" + keyedWhole + "#queue.**", "read:aria:self",
	}})
	role := r.ownerForm(t, map[string]any{
		"name":                           "seat",
		form.RoleStudiesPath(open):       nil,
		form.RoleStudiesPath(secret):     nil,
		form.RoleStudiesPath(keyed):      []string{"queue.**"},
		form.RoleStudiesPath(keyedWhole): nil,
	})

	out, err := r.h[rpc.MethodCast](asOwner(), withAria(t, r.child, rpc.CastRequest{FormID: role}))
	if err != nil {
		t.Fatal(err)
	}
	res := out.(rpc.CastResponse)

	snap, err := r.backend.FormState(r.child)
	if err != nil {
		t.Fatal(err)
	}
	studies := form.Studies(snap)
	if !slices.Contains(studies, open) || !slices.Contains(studies, keyed) {
		t.Fatalf("the holder studies %v; want %s and %s, which it may read", studies, open, keyed)
	}
	for _, f := range []string{secret, keyedWhole} {
		if slices.Contains(studies, f) {
			t.Errorf("the holder studies %s, which it may not read as declared; the caster's wider read must not help", f)
		}
		if !slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.Contains(w, f) }) {
			t.Errorf("no warning names %s: %v", f, res.Warnings)
		}
	}
	if !res.Patched {
		t.Fatal("the cast did not land")
	}
}

func TestAFigaroCannotMintARoleThatDeclaresStudies(t *testing.T) {
	r := newLineageRig(t, "")
	c := r.dial(t)
	q := r.ownerForm(t, map[string]any{"queue.a": "x"})
	role := *heldPatch(t, map[string]any{"name": "minted", form.RoleStudiesPath(q): nil})
	raw, err := json.Marshal(rpc.CastRequest{RolePatch: &role})
	if err != nil {
		t.Fatal(err)
	}
	params, err := rpc.WithAria(raw, r.child)
	if err != nil {
		t.Fatal(err)
	}
	var out rpc.CastResponse
	err = c.Call(context.Background(), rpc.MethodCast, claimed(t, r.parent, params), &out)
	if err == nil || !strings.Contains(err.Error(), form.RoleStudiesKey) {
		t.Fatalf("a figaro minted a role declaring a study of %s: %+v %v", q, out, err)
	}
}

func TestAFigaroCannotDeclareStudiesOnARole(t *testing.T) {
	r := newLineageRig(t, "")
	q := r.ownerForm(t, map[string]any{"queue.a": "x"})
	role := r.ownerForm(t, map[string]any{"name": "seat"})
	err := r.setLabeled(t, r.parent, role, map[string]any{form.RoleStudiesPath(q): nil})
	if err == nil || !strings.Contains(err.Error(), form.RoleStudiesKey) {
		t.Fatalf("a figaro holding *:* declared a study on a role; the key is the owner's: %v", err)
	}
}
