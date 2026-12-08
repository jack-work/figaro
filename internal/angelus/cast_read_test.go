package angelus_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
)

func TestACastStudiesTheRoleOnlyWhenItsHolderMayReadItWhole(t *testing.T) {
	for _, tc := range []struct {
		name    string
		read    func(role string) []string
		studied bool
	}{
		{"no read", func(string) []string { return nil }, false},
		{"keyed read", func(role string) []string { return []string{"read:aria:" + role + "#brief.**"} }, false},
		{"whole read", func(role string) []string { return []string{"read:aria:" + role} }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLineageRig(t, "")
			made, err := r.call(asOwner(), rpc.MethodFormCreate, rpc.FormCreateRequest{Patch: heldPatch(t, map[string]any{"name": "seat", "brief": "b", "secret": "s"})})
			if err != nil {
				t.Fatal(err)
			}
			role := made.(rpc.FormCreateResponse).FormID
			scopes := append([]string{"*:aria:self", "set:aria:" + role, "cast:" + role}, tc.read(role)...)
			r.ownerSets(t, r.child, map[string]any{form.ScopesKey: scopes})
			if err := r.ariaCall(t, true, r.child, rpc.MethodCast, r.child, rpc.CastRequest{FormID: role}); err != nil {
				t.Fatalf("the cast was refused: %v", err)
			}
			want, _ := json.Marshal(r.child)
			if v, _ := keyOn(t, r.grantRig, role, "target-aria"); string(v) != string(want) {
				t.Fatalf("the role does not point at its holder: %s", v)
			}
			snap, err := r.backend.FormState(r.child)
			if err != nil {
				t.Fatal(err)
			}
			if got := slices.Contains(form.Studies(snap), role); got != tc.studied {
				t.Fatalf("studied the role = %v, want %v (studies %v)", got, tc.studied, form.Studies(snap))
			}
		})
	}
}
