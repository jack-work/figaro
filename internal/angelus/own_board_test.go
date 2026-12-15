package angelus_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/jkrpc"
)

const boxSetsNothingPolicy = `
[roles.owner]
permissions = ["*:*"]

[[bind]]
role = "owner"
principals = ["user:SELF"]

[roles.box]
permissions = [
  "create:*",
  "mint:*",
  "use:sandbox:self",
  "read:sandboxed:self", "listen:sandboxed:self", "send:sandboxed:self", "fork:sandboxed:self",
]

[[bind]]
role = "box"
principals = ["sandbox:judge@local:box"]
`

func claimedSet(t *testing.T, c *jkrpc.Client, caller, id string, p form.Patch) error {
	t.Helper()
	raw, err := rpc.WithCaller(withAria(t, id, rpc.SetRequest{Patch: p}), caller, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out json.RawMessage
	return c.Call(context.Background(), rpc.MethodSet, raw, &out)
}

// The bound form is the figaro's own board: under a box role that grants
// no set, a boxed figaro still writes and removes its own plain keys, and
// nothing else. Its system keys, a sibling's board, its parent's board and
// a role form it holds stay judged by the policy.
func TestABoxedFigaroWritesItsOwnBoardWithNoSetGrant(t *testing.T) {
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprintf("key grants enforced %v", on), func(t *testing.T) { boxedFigaroWritesItsOwnBoard(t, on) })
	}
}

func boxedFigaroWritesItsOwnBoard(t *testing.T, enforced bool) {
	d := boxEndpointRigWith(t, boxSetsNothingPolicy, "true")
	d.a.Policies.SetEnforcement(enforcingAllBut(authz.KeyGrants, enforced))
	self, err := d.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.h[rpc.MethodSet](asOwner(), withAria(t, self.FigaroID, rpc.SetRequest{Patch: *heldPatch(t, map[string]any{form.ScopesKey: []string{"read:aria:self"}})})); err != nil {
		t.Fatal(err)
	}
	sibling, err := d.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(rpc.ForkRequest{FigaroID: self.FigaroID})
	out, err := d.h[rpc.MethodFork](asOwner(), raw)
	if err != nil {
		t.Fatal(err)
	}
	fork := out.(rpc.ForkResponse).Alternative
	raw, _ = json.Marshal(rpc.FormCreateRequest{Patch: heldPatch(t, map[string]any{"role-name": "seat", "target-aria": self.FigaroID})})
	out, err = d.h[rpc.MethodFormCreate](asOwner(), raw)
	if err != nil {
		t.Fatal(err)
	}
	role := out.(rpc.FormCreateResponse).FormID
	c := d.dial(t)

	if err := claimedSet(t, c, self.FigaroID, self.FigaroID, *mantraPatch("own")); err != nil {
		t.Fatalf("own mantra: %v", err)
	}
	if v, _ := keyOn(t, d.grantRig, self.FigaroID, "mantra"); string(v) != `"own"` {
		t.Fatalf("own mantra did not land: %s", v)
	}
	if err := claimedSet(t, c, self.FigaroID, self.FigaroID, unsetPatch("mantra")); err != nil {
		t.Fatalf("own unset: %v", err)
	}
	if v, ok := keyOn(t, d.grantRig, self.FigaroID, "mantra"); ok {
		t.Fatalf("own unset did not land: %s", v)
	}

	ttl := *heldPatch(t, map[string]any{store.SystemTTLKey: "1h"})
	mixed := *heldPatch(t, map[string]any{"mantra": "mixed", store.SystemTTLKey: "1h"})
	for name, c := range map[string]struct {
		caller, on string
		patch      form.Patch
	}{
		"own system.ttl":            {self.FigaroID, self.FigaroID, ttl},
		"own mantra beside a ttl":   {self.FigaroID, self.FigaroID, mixed},
		"a sibling's mantra":        {self.FigaroID, sibling.FigaroID, *mantraPatch("theirs")},
		"its parent's mantra":       {fork, self.FigaroID, *mantraPatch("parent")},
		"a role form it holds":      {self.FigaroID, role, *mantraPatch("seat")},
		"its own mantra unclaimed":  {"", self.FigaroID, *mantraPatch("anon")},
		"its own name":              {self.FigaroID, self.FigaroID, *heldPatch(t, map[string]any{"name": "taken"})},
		"its own role-name":         {self.FigaroID, self.FigaroID, *heldPatch(t, map[string]any{"role-name": "taken"})},
		"its own aria_id":           {self.FigaroID, self.FigaroID, *heldPatch(t, map[string]any{"aria_id": sibling.FigaroID})},
		"its own target-aria":       {self.FigaroID, self.FigaroID, *heldPatch(t, map[string]any{"target-aria": sibling.FigaroID})},
		"its own succession-policy": {self.FigaroID, self.FigaroID, *heldPatch(t, map[string]any{"succession-policy": map[string]any{"outfit": "x"}})},
	} {
		if err := claimedSet(t, d.dial(t), c.caller, c.on, c.patch); err == nil {
			t.Errorf("%s: allowed", name)
		}
	}
	for _, id := range []string{self.FigaroID, sibling.FigaroID} {
		for _, key := range []string{"mantra", store.SystemTTLKey, "target-aria", "succession-policy", "name", "role-name"} {
			if v, ok := keyOn(t, d.grantRig, id, key); ok {
				t.Errorf("a refused write left %s = %s on %s", key, v, id)
			}
		}
	}
	if v, ok := keyOn(t, d.grantRig, role, "mantra"); ok {
		t.Errorf("a refused write left mantra = %s on the role", v)
	}
}

// A claim the box endpoint cannot pin is no self: a box naming a figaro that
// runs outside it writes nothing on that figaro's board.
func TestABoxClaimingAFigaroOutsideItWritesNothingOnItsBoard(t *testing.T) {
	d := boxEndpointRigWith(t, boxSetsNothingPolicy, "true")
	outside, err := d.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	if err := claimedSet(t, d.dial(t), outside.FigaroID, outside.FigaroID, *mantraPatch("forged")); err == nil {
		t.Fatal("the box wrote an outside figaro's board by naming it")
	}
	if v, ok := keyOn(t, d.grantRig, outside.FigaroID, "mantra"); ok {
		t.Fatalf("mantra %s landed", v)
	}
}

// With protected_keys open the per-path guard no longer holds lineage keys,
// so the own-board rule itself must keep every key a figaro does not write
// out of reach: a scoped tool caller still cannot set its own target-aria.
func TestOpenProtectedKeysLeaveAFigarosLineageKeysToItsScopes(t *testing.T) {
	r := newRigConfigured(t, defaultPolicy, protectedOpen)
	r.a.Policies.SetEnforcement(enforcingAllBut(authz.KeyGrants, true))
	a, err := r.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	other, err := r.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.h[rpc.MethodSet](localOwner(), withAria(t, a.FigaroID, rpc.SetRequest{Patch: *heldPatch(t, map[string]any{form.ScopesKey: []string{"read:aria:self"}})})); err != nil {
		t.Fatal(err)
	}
	set := func(kv map[string]any) error {
		_, err := r.h[rpc.MethodSet](toolOf(a.FigaroID), withAria(t, a.FigaroID, rpc.SetRequest{Patch: *heldPatch(t, kv)}))
		return err
	}
	if err := set(map[string]any{"mantra": "mine"}); err != nil {
		t.Fatalf("own mantra: %v", err)
	}
	if err := set(map[string]any{"target-aria": other.FigaroID}); err == nil {
		t.Fatal("a scoped figaro set its own target-aria")
	}
	if v, ok := keyOn(t, r, a.FigaroID, "target-aria"); ok {
		t.Fatalf("target-aria = %s", v)
	}
}
