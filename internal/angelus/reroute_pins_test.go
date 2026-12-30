package angelus_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
)

// Inspector H2 (2026-12-08): reroute pins were checked leaf by leaf, then
// merged raw and set as the owner, so a pin that Set the whole system branch
// passed as two route keys and wiped scopes, ttl and grants.

func pinsOf(raw string) *form.Patch {
	var p form.Patch
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		panic(err)
	}
	return &p
}

var wholeSystemPins = `{"object":{"Set":{"system":{"provider":"mock","model":"pinned"}}}}`

type reroutePinsRig struct {
	grantRig
	t *testing.T
}

func newReroutePinsRig(t *testing.T) reroutePinsRig {
	return reroutePinsRig{grantRig: newRigWith(t, defaultPolicy), t: t}
}

func (r reroutePinsRig) born(kv map[string]any) string {
	r.t.Helper()
	c, err := r.create(asOwner(), "mock")
	if err != nil {
		r.t.Fatal(err)
	}
	if kv != nil {
		if _, err := r.h[rpc.MethodSet](asOwner(), withAria(r.t, c.FigaroID, rpc.SetRequest{Patch: *heldPatch(r.t, kv)})); err != nil {
			r.t.Fatal(err)
		}
	}
	return c.FigaroID
}

func (r reroutePinsRig) reroute(ctx context.Context, id string, pins *form.Patch) error {
	r.t.Helper()
	_, err := r.h[rpc.MethodReroute](ctx, withAria(r.t, id, rpc.RerouteRequest{FigaroID: id, Outfits: []string{"mock"}, Pins: pins}))
	return err
}

func (r reroutePinsRig) key(id, key string) string {
	r.t.Helper()
	v, _ := keyOn(r.t, r.grantRig, id, key)
	return string(v)
}

func (r reroutePinsRig) requireKept(id string, want map[string]string) {
	r.t.Helper()
	for k, v := range want {
		if got := r.key(id, k); got != v {
			r.t.Errorf("%s on %s: got %s, want %s", k, id, got, v)
		}
	}
}

func (r reroutePinsRig) held(id string) map[string]string {
	out := map[string]string{}
	for _, k := range []string{form.ScopesKey, "system.ttl", form.OutfitGrantsKey, "system.provider", "system.model"} {
		out[k] = r.key(id, k)
	}
	return out
}

func TestAFigaroReroutingItselfCannotPinTheWholeSystemBranch(t *testing.T) {
	r := newReroutePinsRig(t)
	x := r.born(map[string]any{"system.ttl": "24h", form.OutfitGrantsKey: []string{"mock"}})
	before := r.held(x)
	if err := r.reroute(toolOf(x), x, pinsOf(wholeSystemPins)); err == nil {
		t.Error("a pin that sets the system branch was accepted")
	}
	r.requireKept(x, before)
}

func TestAParentReroutingANarrowedChildLeavesItsLimits(t *testing.T) {
	r := newReroutePinsRig(t)
	p := r.born(map[string]any{form.OutfitGrantsKey: []string{"mock"}})
	narrow := *heldPatch(t, map[string]any{"system.ttl": "1h", form.ScopesKey: []string{"send:parent", "read:aria:self"}, form.OutfitGrantsKey: []string{"mock"}})
	out, err := r.h[rpc.MethodFork](asOwner(), withAria(t, p, rpc.ForkRequest{FigaroID: p, Patch: &narrow}))
	if err != nil {
		t.Fatal(err)
	}
	c := out.(rpc.ForkResponse).Alternative
	child, parent := r.held(c), r.held(p)
	if child[form.ScopesKey] == "" || child["system.ttl"] == "" || child[form.OutfitGrantsKey] == "" {
		t.Fatalf("canary: the child was born without its limits: %v", child)
	}
	if err := r.reroute(toolOf(p), c, pinsOf(wholeSystemPins)); err == nil {
		t.Error("the parent's whole-system pin on its child was accepted")
	}
	r.requireKept(c, child)
	_ = r.reroute(toolOf(c), p, pinsOf(wholeSystemPins))
	r.requireKept(p, parent)
}

func TestAKeyedSetHolderCannotPinARootScalar(t *testing.T) {
	r := newReroutePinsRig(t)
	target := r.born(map[string]any{"system.ttl": "24h", form.ScopesKey: []string{"read:aria:self"}, form.OutfitGrantsKey: []string{"mock"}})
	x := r.born(map[string]any{form.ScopesKey: []string{"set:aria:" + target, "read:aria:" + target}})
	before := r.held(target)
	snap, err := r.backend.FormState(target)
	if err != nil {
		t.Fatal(err)
	}
	wide := snap.Apply(form.Build(snap, map[string]json.RawMessage{
		form.ScopesKey: json.RawMessage(`["*:*"]`), "system.ttl": json.RawMessage(`"0"`), form.OutfitGrantsKey: json.RawMessage(`["*"]`),
	}, nil))
	pins := form.Patch{Scalar: &form.ScalarPatch{Before: snap.Root(), After: wide.Root()}}
	if err := r.reroute(toolOf(x), target, &pins); err == nil {
		t.Error("a root Scalar pin was accepted")
	}
	r.requireKept(target, before)
}

func TestRerouteRefusesEveryPinThatIsNotARouteLeaf(t *testing.T) {
	r := newReroutePinsRig(t)
	for name, raw := range map[string]string{
		"root scalar":          `{"scalar":{"Before":{},"After":{"system":{"provider":"mock","model":"pinned"}}}}`,
		"set system":           wholeSystemPins,
		"scalar at system":     `{"object":{"Update":{"system":{"scalar":{"Before":null,"After":{"provider":"mock","model":"pinned"}}}}}}`,
		"list at system":       `{"object":{"Update":{"system":{"list":{"Create":[{"Key":"a","Value":1}]}}}}}`,
		"delete system":        `{"object":{"Delete":{"system":null}}}`,
		"route key beside ttl": `{"object":{"Update":{"system":{"object":{"Set":{"model":"pinned","ttl":"0"}}}}}}`,
	} {
		id := r.born(map[string]any{"system.ttl": "24h", form.ScopesKey: []string{"*:*"}})
		before := r.held(id)
		if err := r.reroute(asOwner(), id, pinsOf(raw)); err == nil {
			t.Errorf("%s: accepted", name)
		}
		r.requireKept(id, before)
	}
}

func TestTheOwnersRerouteStillLandsItsLeafPins(t *testing.T) {
	r := newReroutePinsRig(t)
	id := r.born(map[string]any{"system.ttl": "24h", form.ScopesKey: []string{"*:*"}, "system.model": "drifted"})
	pins := heldPatch(t, map[string]any{"system.model": "pinned", "system.thinking_effort": "high"})
	if err := r.reroute(asOwner(), id, pins); err != nil {
		t.Fatal(err)
	}
	r.requireKept(id, map[string]string{"system.model": `"pinned"`, "system.thinking_effort": `"high"`, "system.provider": `"mock"`, "system.ttl": `"24h"`, form.ScopesKey: `["*:*"]`})
}

func TestAWholeSetFigaroStillPinsAModel(t *testing.T) {
	r := newReroutePinsRig(t)
	target := r.born(map[string]any{"system.ttl": "24h", form.ScopesKey: []string{"read:aria:self"}, form.OutfitGrantsKey: []string{"mock"}})
	x := r.born(map[string]any{form.ScopesKey: []string{"set:aria:" + target, "read:aria:" + target}})
	before := r.held(target)
	for _, raw := range []string{
		`{"object":{"Update":{"system":{"object":{"Set":{"model":"leaf"}}}}}}`,
		`{"object":{"Set":{"system.model":"dotted"}}}`,
	} {
		if err := r.reroute(toolOf(x), target, pinsOf(raw)); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	before["system.model"] = `"dotted"`
	r.requireKept(target, before)
	snap, err := r.backend.FormState(target)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(snap.Root().Raw(), &root); err != nil {
		t.Fatal(err)
	}
	if _, literal := root["system.model"]; literal {
		t.Error("a dotted pin landed as a literal root member")
	}
}

func TestRerouteRefusesAStructuredOrUnnamedPin(t *testing.T) {
	r := newReroutePinsRig(t)
	for name, raw := range map[string]string{
		"object model":        `{"object":{"Update":{"system":{"object":{"Set":{"model":{"name":"x"}}}}}}}`,
		"array model":         `{"object":{"Set":{"system.model":["x"]}}}`,
		"object scalar model": `{"object":{"Update":{"system.model":{"scalar":{"Before":"orig","After":{"name":"x"}}}}}}`,
		"empty root member":   `{"object":{"Update":{"":{"object":{"Set":{"system.model":"x"}}}}}}`,
		"empty inner member":  `{"object":{"Update":{"system":{"object":{"Update":{"":{"object":{"Set":{"model":"x"}}}}}}}}}`,
	} {
		id := r.born(map[string]any{"system.model": "orig"})
		if err := r.reroute(asOwner(), id, pinsOf(raw)); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if got := r.key(id, "system.model"); got != `"orig"` {
			t.Errorf("%s: model is %s", name, got)
		}
	}
}
