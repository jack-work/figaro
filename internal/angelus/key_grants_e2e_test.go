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

func (r lineageRig) ownerSets(t *testing.T, id string, keys map[string]any) {
	t.Helper()
	if _, err := r.h[rpc.MethodSet](asOwner(), withAria(t, id, rpc.SetRequest{Patch: *heldPatch(t, keys)})); err != nil {
		t.Fatal(err)
	}
}

func (r lineageRig) forkAsFigaro(t *testing.T, figaro string) string {
	t.Helper()
	c := r.dial(t)
	raw, _ := json.Marshal(rpc.ForkRequest{FigaroID: figaro})
	var out rpc.ForkResponse
	if err := c.Call(context.Background(), rpc.MethodFork, claimed(t, figaro, raw), &out); err != nil {
		t.Fatal(err)
	}
	return out.Alternative
}

// Defends the per-key write check: skip it and the child writes any system
// key on its own form. Plain keys on its own board need no grant, so the
// check is seen on self-class system keys.
func TestAWriteIsCheckedKeyByKey(t *testing.T) {
	const granted, other = "system.thinking_effort", "system.verbosity"
	r := newLineageRig(t, "")
	c := r.dial(t)
	r.ownerSets(t, r.child, map[string]any{form.ScopesKey: []string{"read:*", "write:aria:self#" + granted, "delete:aria:self#" + granted}})
	if err := r.setAs(t, c, r.child, r.child, *heldPatch(t, map[string]any{granted: "low"})); err != nil {
		t.Fatalf("a granted key was refused: %v", err)
	}
	err := r.setAs(t, c, r.child, r.child, *heldPatch(t, map[string]any{other: "x"}))
	if err == nil || !strings.Contains(err.Error(), "do not reach that key") {
		t.Fatalf("an ungranted key was written: %v", err)
	}
	both := *heldPatch(t, map[string]any{granted: "high", other: "x"})
	if err := r.setAs(t, c, r.child, r.child, both); err == nil {
		t.Fatal("a patch with one ungranted key landed")
	}
	if v, _ := keyOn(t, r.grantRig, r.child, granted); string(v) != `"low"` {
		t.Fatalf("the refused patch landed in part: %s %s", granted, v)
	}
	drop := form.Build(form.Snapshot{}, nil, []string{granted})
	r.ownerSets(t, r.child, map[string]any{form.ScopesKey: []string{"read:*", "write:aria:self#" + granted}})
	if err := r.setAs(t, c, r.child, r.child, drop); err == nil || !strings.Contains(err.Error(), "may not delete "+granted) {
		t.Fatalf("a removal passed on write alone: %v", err)
	}
	r.ownerSets(t, r.child, map[string]any{form.ScopesKey: []string{"read:*", "write:aria:self#" + granted, "delete:aria:self#" + granted}})
	if err := r.setAs(t, c, r.child, r.child, drop); err != nil {
		t.Fatalf("delete granted and refused: %v", err)
	}
}

// The figaro's own board: with scopes that reach none of its plain keys it
// still writes and removes them.
func TestScopesDoNotNarrowAFigarosOwnPlainKeys(t *testing.T) {
	r := newLineageRig(t, "")
	c := r.dial(t)
	r.ownerSets(t, r.child, map[string]any{form.ScopesKey: []string{"read:aria:self"}})
	if err := r.setAs(t, c, r.child, r.child, *heldPatch(t, map[string]any{"mantra": "mine", "notes.today": "x"})); err != nil {
		t.Fatalf("own plain keys: %v", err)
	}
	if err := r.setAs(t, c, r.child, r.child, form.Build(form.Snapshot{}, nil, []string{"mantra"})); err != nil {
		t.Fatalf("own plain key removed: %v", err)
	}
	if err := r.setAs(t, c, r.child, r.child, *heldPatch(t, map[string]any{"system.thinking_effort": "low"})); err == nil {
		t.Fatal("a system key its scopes do not reach was written")
	}
}

func TestNoGrantWritesARuntimeKey(t *testing.T) {
	r := newLineageRig(t, "")
	c := r.dial(t)
	for _, key := range []string{form.ForkedFromKey, form.RetiredKey, "runtime.anything"} {
		if err := r.setAs(t, c, r.parent, r.child, *heldPatch(t, map[string]any{key: "x"})); err == nil {
			t.Errorf("a figaro holding *:* wrote %s", key)
		}
		if _, err := r.h[rpc.MethodSet](asOwner(), withAria(t, r.child, rpc.SetRequest{Patch: *heldPatch(t, map[string]any{key: "x"})})); err == nil {
			t.Errorf("the owner wrote %s", key)
		}
	}
	if err := r.setAs(t, c, r.parent, r.child, grantsPatch(t, []string{"write:*#runtime.**"})); err == nil {
		t.Error("a grant on runtime.* was accepted")
	}
	role := *heldPatch(t, map[string]any{"name": "minted", form.ForkedFromKey: "x"})
	if _, err := r.h[rpc.MethodCast](asOwner(), withAria(t, r.child, rpc.CastRequest{RolePatch: &role})); err == nil || !strings.Contains(err.Error(), "runtime") {
		t.Errorf("the owner minted a role carrying %s: %v", form.ForkedFromKey, err)
	}
}

func TestAWriterOnAnotherFigarosScopesGrantsOnlyWhatItHolds(t *testing.T) {
	r := newLineageRig(t, "")
	c := r.dial(t)
	r.ownerSets(t, r.child, map[string]any{form.ScopesKey: []string{"read:*", "fork:aria:self", "set:children#mantra", "set:children#system.scopes"}})
	grandkid := r.forkAsFigaro(t, r.child)
	for scopes, ok := range map[string]bool{
		`["send:parent","set:aria:self#mantra"]`: false,
		`["read:*","set:aria:self#mantra"]`:      true,
		`["set:aria:self#mantra"]`:               true,
		`["set:aria:self"]`:                      false,
		`["send:*"]`:                             false,
		`["*:*"]`:                                false,
	} {
		var v []string
		_ = json.Unmarshal([]byte(scopes), &v)
		err := r.setAs(t, c, r.child, grandkid, grantsPatch(t, v))
		if (err == nil) != ok {
			t.Errorf("child gives its child %s: %v, want ok=%v", scopes, err, ok)
		}
	}
}

func TestAForkMadeByAFigaroCanReachOnlyItsParent(t *testing.T) {
	r := newLineageRig(t, "")
	kid := r.forkAsFigaro(t, r.parent)
	if got := grantsOn(t, r, kid); got != `["send:parent","read:aria:self","write:aria:self#@self","delete:aria:self#@self"]` {
		t.Fatalf("default child scopes %s", got)
	}
	if got := strings.Join(grantsOf(t, r.grantRig, kid).Effective, ", "); got != "read:aria:"+kid+", send:aria:"+r.parent+", set:aria:"+kid+"#@self, delete:aria:"+kid+"#@self" {
		t.Fatalf("effective %s", got)
	}
	out, err := r.call(asOwner(), rpc.MethodFork, rpc.ForkRequest{FigaroID: r.parent})
	if err != nil {
		t.Fatal(err)
	}
	if got := grantsOn(t, r, out.(rpc.ForkResponse).Alternative); !strings.Contains(got, "*:*") {
		t.Fatalf("a fork the owner makes keeps its parent's scopes, got %s", got)
	}
}

func TestAChildPolicyIsAppliedAtBirthAndNotKeptLinked(t *testing.T) {
	r := newLineageRig(t, "")
	r.ownerSets(t, r.parent, map[string]any{form.ChildPolicyKey: map[string]any{
		form.ScopesKey: []string{"read:*", "send:aria:self"},
		"mantra":       "a lane",
	}})
	kid := r.forkAsFigaro(t, r.parent)
	if got := grantsOn(t, r, kid); got != `["read:*","send:aria:self"]` {
		t.Fatalf("policy scopes %s", got)
	}
	if v, _ := keyOn(t, r.grantRig, kid, "mantra"); string(v) != `"a lane"` {
		t.Fatalf("policy mantra %s", v)
	}
	eff := grantsOf(t, r.grantRig, kid).Effective
	if slices.Contains(eff, "send:aria:"+r.parent) {
		t.Fatalf("a policy without send:parent still reaches the parent: %s", eff)
	}
	r.ownerSets(t, r.parent, map[string]any{form.ChildPolicyKey: map[string]any{"mantra": "changed"}})
	if v, _ := keyOn(t, r.grantRig, kid, "mantra"); string(v) != `"a lane"` {
		t.Fatalf("a policy edit reached a living child: %s", v)
	}
	r.ownerSets(t, r.parent, map[string]any{form.ChildPolicyKey: map[string]any{"system.model": "picked"}})
	if kid := r.forkAsFigaro(t, r.parent); keyOnString(t, r, kid, "system.model") != `"picked"` {
		t.Fatalf("the owner's policy model did not reach the child: %s", keyOnString(t, r, kid, "system.model"))
	}
	c := r.dial(t)
	if err := r.setAs(t, c, r.parent, r.child, *heldPatch(t, map[string]any{form.ChildPolicyKey: map[string]any{"system.provider": "other"}})); err == nil || !strings.Contains(err.Error(), "only the owner puts it in a child policy") {
		t.Fatalf("an ancestor figaro put an owner-held key in a child policy: %v", err)
	}
	_, err := r.h[rpc.MethodSet](asOwner(), withAria(t, r.parent, rpc.SetRequest{Patch: *heldPatch(t, map[string]any{form.ChildPolicyKey: map[string]any{form.ForkedFromKey: "x"}})}))
	if err == nil || !strings.Contains(err.Error(), "runtime") {
		t.Fatalf("a policy carrying a runtime key was accepted: %v", err)
	}
}

func keyOnString(t *testing.T, r lineageRig, id, key string) string {
	t.Helper()
	v, _ := keyOn(t, r.grantRig, id, key)
	return string(v)
}

// A default child writes its own board (mantra above all) and nothing of
// another class on itself, and nothing at all on anyone else.
func TestADefaultChildWritesOnlyItsOwnSelfClassKeys(t *testing.T) {
	r := newLineageRig(t, "")
	c := r.dial(t)
	kid := r.forkAsFigaro(t, r.parent)
	r.ownerSets(t, kid, map[string]any{"system.ttl": "30m"})
	for keys, ok := range map[string]bool{
		`{"mantra":"lane"}`:                      true,
		`{"notes.today":"x"}`:                    true,
		`{"system.thinking_effort":"low"}`:       true,
		`{"system.scopes":["*:*"]}`:              false,
		`{"system.child_policy":{"mantra":"x"}}`: false,
		`{"system.model":"x"}`:                   false,
		`{"system.ttl":"1h"}`:                    false,
		`{"runtime.forked_from":"x"}`:            false,
		`{"system.fanout.max_children":3}`:       false,
	} {
		var m map[string]any
		_ = json.Unmarshal([]byte(keys), &m)
		err := r.setAs(t, c, kid, kid, *heldPatch(t, m))
		if (err == nil) != ok {
			t.Errorf("default child sets %s on itself: %v, want ok=%v", keys, err, ok)
		}
	}
	if err := r.setAs(t, c, kid, kid, form.Build(form.Snapshot{}, nil, []string{"mantra"})); err != nil {
		t.Errorf("default child could not unset its own mantra: %v", err)
	}
	if err := r.setAs(t, c, kid, r.parent, *heldPatch(t, map[string]any{"mantra": "x"})); err == nil {
		t.Error("default child set its parent's mantra")
	}
}

// Defends the child policy's shapes: a policy that would give a child a value
// outside its row's shape is refused when it is written, owner included, and
// a leaf it carries is judged as the key it lands under.
func TestAChildPolicyCarriesOnlyWellShapedValues(t *testing.T) {
	r := newLineageRig(t, "")
	for want, policy := range map[string]map[string]any{
		"system.fanout.max_children": {form.FanoutMaxChildrenKey: "many"},
		form.ScopesKey:               {form.ScopesKey: "read:*"},
		"system.study_incantation":   {"system.study_incantation.onstudied": "x"},
	} {
		_, err := r.h[rpc.MethodSet](asOwner(), withAria(t, r.parent, rpc.SetRequest{Patch: *heldPatch(t, map[string]any{form.ChildPolicyKey: policy})}))
		if err == nil || !strings.Contains(err.Error(), "a child would be born with "+want) {
			t.Errorf("policy %v: %v", policy, err)
		}
	}
	r.ownerSets(t, r.parent, map[string]any{form.ChildPolicyKey: map[string]any{
		"system.study_incantation.onstudy": "hello",
		"system.thinking_budget":           2048,
	}})
	kid := r.forkAsFigaro(t, r.parent)
	if v, _ := keyOn(t, r.grantRig, kid, "system.study_incantation"); string(v) != `{"onstudy":"hello"}` {
		t.Fatalf("policy incantation %s", v)
	}
	if v, _ := keyOn(t, r.grantRig, kid, "system.thinking_budget"); string(v) != `2048` {
		t.Fatalf("policy thinking_budget %s", v)
	}
}

// Defends give-only-what-you-hold on a child policy's max_children: above the
// figaro's own it is refused when written, and at or below it the policy beats
// the cap of 0 a figaro's fork is born with when the policy is silent.
func TestAChildPolicyGivesMaxChildrenUpToItsHoldersOwn(t *testing.T) {
	r := newLineageRig(t, "")
	c := r.dial(t)
	r.ownerSets(t, r.child, map[string]any{form.FanoutMaxChildrenKey: 3})
	over := *heldPatch(t, map[string]any{form.ChildPolicyKey: map[string]any{form.FanoutMaxChildrenKey: 4}})
	if err := r.setAs(t, c, r.parent, r.child, over); err == nil || !strings.Contains(err.Error(), "more than this figaro's own 3") {
		t.Fatalf("an ancestor wrote a policy above the holder's own: %v", err)
	}
	if _, err := r.h[rpc.MethodSet](asOwner(), withAria(t, r.child, rpc.SetRequest{Patch: over})); err == nil || !strings.Contains(err.Error(), "more than this figaro's own 3") {
		t.Fatalf("the owner wrote a policy above the holder's own: %v", err)
	}
	if err := r.setAs(t, c, r.parent, r.child, *heldPatch(t, map[string]any{form.ChildPolicyKey: map[string]any{form.FanoutMaxChildrenKey: 2}})); err != nil {
		t.Fatalf("a policy under the holder's own was refused: %v", err)
	}
	kid := r.forkAsFigaro(t, r.child)
	if v, _ := keyOn(t, r.grantRig, kid, form.FanoutMaxChildrenKey); string(v) != `2` {
		t.Fatalf("the policy's max_children lost to the birth cap: %s", v)
	}
	if _, err := r.h[rpc.MethodSet](asOwner(), withAria(t, r.child, rpc.SetRequest{Patch: form.Build(form.Snapshot{}, nil, []string{form.ChildPolicyKey})})); err != nil {
		t.Fatal(err)
	}
	r.ownerSets(t, r.child, map[string]any{form.ChildPolicyKey: map[string]any{"mantra": "quiet on fanout"}})
	kid = r.forkAsFigaro(t, r.child)
	if v, _ := keyOn(t, r.grantRig, kid, form.FanoutMaxChildrenKey); string(v) != `0` {
		t.Fatalf("a policy silent on fanout gave a figaro's fork %s, not the cap of 0", v)
	}
}

func (r lineageRig) setLocal(t *testing.T, figaro, target string, keys map[string]any) error {
	t.Helper()
	_, err := r.h[rpc.MethodSet](localOwner(), claimed(t, figaro, withAria(t, target, rpc.SetRequest{Patch: *heldPatch(t, keys)})))
	return err
}

// Defends the local endpoint against a label: a labelled call is never the owner
// and takes every key rule the box endpoint does. The four refusals are the
// P2+P5 review's EndpointLocal repros (F5); each landed before.
func TestOnTheLocalEndpointALabelOnlyNarrows(t *testing.T) {
	r := newLineageRig(t, "")
	kid := r.forkAsFigaro(t, r.parent)
	r.ownerSets(t, kid, map[string]any{"system.ttl": "30m"})
	for _, key := range []string{"system.model", "system.ttl"} {
		if err := r.setLocal(t, kid, kid, map[string]any{key: "1h"}); err == nil {
			t.Errorf("a default child set %s on itself through the local endpoint", key)
		}
	}
	if err := r.setLocal(t, kid, kid, map[string]any{"mantra": "mine"}); err != nil {
		t.Errorf("a default child could not set its own mantra through the local endpoint: %v", err)
	}

	r.ownerSets(t, r.child, map[string]any{form.ScopesKey: []string{"read:*", "write:aria:self#mantra"}})
	if err := r.setLocal(t, r.child, r.child, map[string]any{"ungranted_key": "x"}); err == nil {
		t.Error("a figaro holding only its mantra wrote another key through the local endpoint")
	}

	r.ownerSets(t, r.parent, map[string]any{form.ScopesKey: []string{"read:*", "set:children#system.scopes"}})
	if err := r.setLocal(t, r.parent, r.sibling, map[string]any{form.ScopesKey: []string{"*:*"}}); err == nil || !strings.Contains(err.Error(), "does not hold") {
		t.Errorf("a holder of set:children#system.scopes granted *:* through the local endpoint: %v", err)
	}
	if err := r.setLocal(t, r.parent, r.sibling, map[string]any{form.ScopesKey: []string{"read:*"}}); err != nil {
		t.Errorf("a holder granted what it holds through the local endpoint and was refused: %v", err)
	}

	r.ownerSets(t, r.sibling, map[string]any{form.ScopesKey: []string{"read:*", "write:aria:self#@lineage"}})
	if err := r.setLocal(t, r.sibling, r.sibling, map[string]any{form.ScopesKey: []string{"*:*"}}); err == nil {
		t.Error("a figaro holding write:aria:self#@lineage set its own scopes through the local endpoint")
	}
}

// Defends the dressed check: an outfit's keys are judged as the caller's own
// patch, so naming an outfit gives the caller or its child nothing the caller
// could not write. The box rows are the P2+P5 review's F2 repros (seatfull is
// on the box's list); the runtime rows its F7 outfit gap.
func TestAnOutfitIsCheckedAsTheCallersOwnPatch(t *testing.T) {
	r := newLineageRig(t, "outfits = [\"judged\", \"seatfull\"]\n")
	c := r.dial(t)
	r.ownerSets(t, r.child, map[string]any{form.ScopesKey: []string{"read:*", "fork:*", "use:*", "write:aria:self#mantra"}, form.OutfitGrantsKey: []string{"judged*", "seatfull"}})
	mantra := *heldPatch(t, map[string]any{"mantra": "dressed"})
	if err := c.Call(t.Context(), rpc.MethodSet, claimed(t, r.child, withAria(t, r.child, rpc.SetRequest{Patch: mantra, Outfits: []string{"seatfull"}})), nil); err == nil {
		t.Error("a box figaro dressed itself in an outfit carrying scopes")
	}
	if got := grantsOn(t, r, r.child); strings.Contains(got, `"*:*"`) {
		t.Fatalf("the outfit's scopes landed: %s", got)
	}
	forkIn := func(ctx context.Context, figaro string, outfits ...string) error {
		raw, _ := json.Marshal(rpc.ForkRequest{FigaroID: r.child, Outfits: outfits})
		if ctx == nil {
			return c.Call(t.Context(), rpc.MethodFork, claimed(t, figaro, raw), nil)
		}
		_, err := r.h[rpc.MethodFork](ctx, claimed(t, figaro, raw))
		return err
	}
	if err := forkIn(nil, r.child, "seatfull"); err == nil {
		t.Error("a box figaro gave its child an outfit's scopes and fanout")
	}
	if err := forkIn(nil, r.child, "judged"); err != nil {
		t.Fatalf("canary: a fork in a listed outfit with nothing to grant was refused: %v", err)
	}

	if err := forkIn(localOwner(), r.child, "judged-elsewhere"); err != nil {
		t.Errorf("an outfit's owner-held values (another provider) were refused to a labelled fork: %v", err)
	}
	if err := forkIn(localOwner(), r.child, "seatfull"); err == nil || !strings.Contains(err.Error(), "only the owner names an outfit") {
		t.Errorf("a labelled figaro forked a child in an outfit carrying scopes: %v", err)
	}
	if _, err := r.h[rpc.MethodSet](localOwner(), claimed(t, r.child, withAria(t, r.child, rpc.SetRequest{Patch: mantra, Outfits: []string{"seatfull"}}))); err == nil || !strings.Contains(err.Error(), "only the owner names an outfit") {
		t.Errorf("state outfit seatfull: a labelled figaro dressed itself in scopes: %v", err)
	}
	if got := grantsOn(t, r, r.child); strings.Contains(got, `"*:*"`) {
		t.Fatalf("the outfit's scopes landed through the local endpoint: %s", got)
	}
	if _, err := r.h[rpc.MethodFork](localOwner(), rawJSON(t, rpc.ForkRequest{FigaroID: r.child, Outfits: []string{"judged-elsewhere"}})); err != nil {
		t.Errorf("the owner forked in another provider's outfit and was refused: %v", err)
	}

	if _, err := r.h[rpc.MethodFork](localOwner(), rawJSON(t, rpc.ForkRequest{FigaroID: r.child, Outfits: []string{"runtimebad"}})); err == nil || !strings.Contains(err.Error(), "runtime") {
		t.Errorf("the owner forked in an outfit carrying runtime.forked_from: %v", err)
	}
	if _, err := r.h[rpc.MethodCreate](localOwner(), rawJSON(t, rpc.CreateRequest{Outfits: []string{"runtimebad"}})); err == nil || !strings.Contains(err.Error(), "runtime") {
		t.Errorf("the owner minted in an outfit carrying runtime.forked_from: %v", err)
	}
}

func rawJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func (r lineageRig) ariaCall(t *testing.T, local bool, figaro, method, id string, req any) error {
	t.Helper()
	raw := claimed(t, figaro, withAria(t, id, req))
	if local {
		_, err := r.h[method](localOwner(), raw)
		return err
	}
	return r.dial(t).Call(t.Context(), method, raw, nil)
}

// Defends study, drop and cast against a keyed set: a mantra grant must not
// let one figaro make another study a form (prompt injection), take a seat,
// or mint a role. The rows are the P2+P5 review's F3 repros, on the box endpoint
// and on the local endpoint.
func TestStudyDropAndCastNeedMoreThanAKeyedSet(t *testing.T) {
	r := newLineageRig(t, "")
	note, err := r.call(asOwner(), rpc.MethodFormCreate, rpc.FormCreateRequest{Patch: heldPatch(t, map[string]any{"public": "read me"})})
	if err != nil {
		t.Fatal(err)
	}
	pub := note.(rpc.FormCreateResponse).FormID
	parent, _ := json.Marshal(r.parent)
	seat, err := r.call(asOwner(), rpc.MethodFormCreate, rpc.FormCreateRequest{Patch: heldPatch(t, map[string]any{"name": "seat", "target-aria": json.RawMessage(parent)})})
	if err != nil {
		t.Fatal(err)
	}
	role := seat.(rpc.FormCreateResponse).FormID
	r.ownerSets(t, r.child, map[string]any{form.ScopesKey: []string{
		"read:aria:" + r.sibling, "read:aria:" + pub, "write:aria:" + r.sibling + "#mantra", "write:aria:" + role + "#notes", "write:aria:self#mantra",
	}})
	for _, local := range []bool{false, true} {
		endpoint := map[bool]string{false: "box", true: "local"}[local]
		if err := r.ariaCall(t, local, r.child, rpc.MethodStudy, r.sibling, rpc.StudyRequest{FormID: pub}); err == nil {
			t.Errorf("%s endpoint: a mantra grant made another figaro study a form", endpoint)
		}
		if err := r.ariaCall(t, local, r.child, rpc.MethodDrop, r.sibling, rpc.StudyRequest{FormID: pub}); err == nil {
			t.Errorf("%s endpoint: a mantra grant dropped another figaro's study", endpoint)
		}
		if err := r.ariaCall(t, local, r.child, rpc.MethodCast, r.child, rpc.CastRequest{FormID: role}); err == nil {
			t.Errorf("%s endpoint: a notes grant on a role cast its holder's descendant into it", endpoint)
		}
		minted := heldPatch(t, map[string]any{"name": "minted " + endpoint})
		if err := r.ariaCall(t, local, r.child, rpc.MethodCast, r.child, rpc.CastRequest{RolePatch: minted}); err == nil {
			t.Errorf("%s endpoint: a figaro holding no create minted a role through cast", endpoint)
		}
	}
	if v, _ := keyOn(t, r.grantRig, role, "target-aria"); string(v) != string(parent) {
		t.Fatalf("the seat moved: target-aria %s", v)
	}
	if err := r.ariaCall(t, true, r.parent, rpc.MethodStudy, r.sibling, rpc.StudyRequest{FormID: pub}); err != nil {
		t.Fatalf("canary: a figaro holding set on the observer was refused a study: %v", err)
	}
	if err := r.ariaCall(t, true, r.parent, rpc.MethodDrop, r.sibling, rpc.StudyRequest{FormID: pub}); err != nil {
		t.Fatalf("canary: a figaro holding set on the observer was refused a drop: %v", err)
	}
}

func studiesOn(t *testing.T, r lineageRig, id string) string {
	t.Helper()
	v, _ := keyOn(t, r.grantRig, id, form.StudiesKey)
	return string(v)
}

// Defends the study read filter (P2+P5 review, F6): a key is admitted only
// when a read glob reaches everything under it, a standing study ends at the
// observer's next prompt once its read is revoked, and a fork keeps only the
// studies its own grants can read.
func TestAStudyReadsOnlyWhatItsObserverMayRead(t *testing.T) {
	r := newLineageRig(t, "")
	made, err := r.call(asOwner(), rpc.MethodFormCreate, rpc.FormCreateRequest{Patch: heldPatch(t, map[string]any{"allowed": map[string]any{"top": "x", "deep": map[string]any{"secret": "y"}}})})
	if err != nil {
		t.Fatal(err)
	}
	f := made.(rpc.FormCreateResponse).FormID
	r.ownerSets(t, r.child, map[string]any{form.ScopesKey: []string{"*:aria:self", "read:aria:" + f + "#allowed.top", "read:aria:" + f + "#allowed.deep.**"}})
	if err := r.ariaCall(t, true, r.child, rpc.MethodStudy, r.child, rpc.StudyRequest{FormID: f, Keys: []string{"allowed.top"}}); err == nil {
		t.Error("a read of allowed.top admitted a study of everything under it")
	}
	if err := r.ariaCall(t, true, r.child, rpc.MethodStudy, r.child, rpc.StudyRequest{FormID: f, Keys: []string{"allowed.deep"}}); err != nil {
		t.Fatalf("a read of allowed.deep.** was refused a study of allowed.deep: %v", err)
	}
	if !strings.Contains(studiesOn(t, r, r.child), f) {
		t.Fatalf("the admitted study is missing: %s", studiesOn(t, r, r.child))
	}

	if _, err := r.h[rpc.MethodStudy](asOwner(), withAria(t, r.parent, rpc.StudyRequest{FormID: f})); err != nil {
		t.Fatal(err)
	}
	kid := r.forkAsFigaro(t, r.parent)
	if strings.Contains(studiesOn(t, r, kid), f) {
		t.Errorf("a figaro's fork kept a study its grants cannot read: %s", studiesOn(t, r, kid))
	}
	ownerKid, err := r.call(asOwner(), rpc.MethodFork, rpc.ForkRequest{FigaroID: r.parent})
	if err != nil {
		t.Fatal(err)
	}
	if id := ownerKid.(rpc.ForkResponse).Alternative; !strings.Contains(studiesOn(t, r, id), f) {
		t.Errorf("the owner's fork lost a study it may read: %s", studiesOn(t, r, id))
	}

	free, err := r.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	m := free.FigaroID
	r.ownerSets(t, m, map[string]any{form.ScopesKey: []string{"*:aria:self", "read:aria:" + f}})
	if err := r.ariaCall(t, true, m, rpc.MethodStudy, m, rpc.StudyRequest{FormID: f}); err != nil {
		t.Fatal(err)
	}
	r.ownerSets(t, m, map[string]any{form.ScopesKey: []string{"*:aria:self"}})
	if _, err := r.h[rpc.MethodQua](asOwner(), withAria(t, m, rpc.QuaRequest{Text: "next turn"})); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(studiesOn(t, r, m), f) {
		t.Errorf("a revoked read left the study standing: %s", studiesOn(t, r, m))
	}
}

// Defends a seat's grant through a hard succession (P2+P5 review, F1): the
// successor `figaro succeed` forks with Seat inherits its holder's scopes,
// fanout and child policy, whether the holder or the owner runs it; the
// child policy is for the holder's lanes. A stranger's seat fork stays a lane.
func TestASeatForkInheritsItsHoldersGrant(t *testing.T) {
	r := newLineageRig(t, "")
	r.ownerSets(t, r.parent, map[string]any{
		form.ScopesKey:            []string{"*:*"},
		form.FanoutMaxChildrenKey: 8,
		form.ChildPolicyKey:       map[string]any{form.ScopesKey: []string{"send:parent", "read:aria:self"}},
	})
	holder, _ := json.Marshal(r.parent)
	made, err := r.call(asOwner(), rpc.MethodFormCreate, rpc.FormCreateRequest{Patch: heldPatch(t, map[string]any{"name": "seat", "target-aria": json.RawMessage(holder)})})
	if err != nil {
		t.Fatal(err)
	}
	role := made.(rpc.FormCreateResponse).FormID
	seatFork := func(ctx context.Context, figaro string) string {
		t.Helper()
		raw := rawJSON(t, rpc.ForkRequest{FigaroID: r.parent, Seat: role})
		if figaro != "" {
			raw = claimed(t, figaro, raw)
		}
		out, err := r.h[rpc.MethodFork](ctx, raw)
		if err != nil {
			t.Fatalf("seat fork by %q: %v", figaro, err)
		}
		return out.(rpc.ForkResponse).Alternative
	}
	for who, ctx := range map[string]context.Context{r.parent: localOwner(), "": asOwner()} {
		heir := seatFork(ctx, who)
		if got := grantsOn(t, r, heir); got != `["*:*"]` {
			t.Errorf("successor forked by %q holds scopes %s, want the holder's", who, got)
		}
		if got := keyOnString(t, r, heir, form.FanoutMaxChildrenKey); got != `8` {
			t.Errorf("successor forked by %q holds max_children %s, want 8", who, got)
		}
		if got := keyOnString(t, r, heir, form.ChildPolicyKey); !strings.Contains(got, "send:parent") {
			t.Errorf("successor forked by %q lost the child policy: %s", who, got)
		}
	}
	lane := seatFork(localOwner(), r.child)
	if got := grantsOn(t, r, lane); got == `["*:*"]` {
		t.Errorf("a stranger's seat fork took the holder's grant: %s", got)
	}
}

// Defends the context a send carries: the per-turn datetime rides on the send
// grant, and any other context key is a write on the receiver that needs its
// own grant.
func TestASendCarriesItsDatetimeAndNoOtherUngrantedKey(t *testing.T) {
	r := newLineageRig(t, "")
	kid := r.forkAsFigaro(t, r.parent)
	send := func(keys map[string]any) rpc.QuaRequest {
		ctx := map[string]json.RawMessage{}
		for k, v := range keys {
			ctx[k] = rawJSON(t, v)
		}
		return rpc.QuaRequest{Text: "hi", Form: &rpc.FormInput{Context: ctx}}
	}
	for _, local := range []bool{true, false} {
		if err := r.ariaCall(t, local, kid, rpc.MethodQua, r.parent, send(map[string]any{"datetime": "Wednesday"})); err != nil {
			t.Errorf("local endpoint %v: a default child's send to its parent was refused: %v", local, err)
		}
		err := r.ariaCall(t, local, kid, rpc.MethodQua, r.parent, send(map[string]any{"datetime": "Wednesday", "mantra": "taken"}))
		if err == nil || !strings.Contains(err.Error(), "mantra") {
			t.Errorf("local endpoint %v: a send wrote the parent's mantra through its context: %v", local, err)
		}
	}
}

// Defends a child policy carried by an outfit: a figaro dressed in it gives
// its lanes the outfit's policy key by key over the one it inherited, and the
// lane keeps the rest of its board.
func TestAnOutfitsChildPolicyReachesTheLanesOfWhatItDresses(t *testing.T) {
	r := newLineageRig(t, "")
	r.ownerSets(t, r.parent, map[string]any{form.ChildPolicyKey: map[string]any{form.ScopesKey: []string{"send:parent", "read:*"}}})
	out, err := r.call(asOwner(), rpc.MethodFork, rpc.ForkRequest{FigaroID: r.parent, Outfits: []string{"lanepolicy"}})
	if err != nil {
		t.Fatal(err)
	}
	dressed := out.(rpc.ForkResponse).Alternative
	r.ownerSets(t, dressed, map[string]any{form.ScopesKey: []string{"*:*"}})
	lane := r.forkAsFigaro(t, dressed)
	if got := grantsOn(t, r, lane); got != `["send:parent","read:aria:self"]` {
		t.Errorf("the lane of a figaro dressed in a child policy holds %s, want the outfit's", got)
	}
	if got := keyOnString(t, r, lane, "mantra"); got != `"a lane"` {
		t.Errorf("lane mantra %s", got)
	}
	if got := keyOnString(t, r, lane, "system.model"); got != `"m"` {
		t.Errorf("the lane lost its model: %s", got)
	}
}

// Defends the lifetime rule under key grants: no grant names system.ttl, so
// a figaro shortens a lifetime on itself or below it, retires there with a
// ttl, and never lengthens one or reaches outside its lineage ungranted.
func TestALifetimeIsShortenedOnlyWithinTheLineage(t *testing.T) {
	r := newLineageRig(t, "")
	kid := r.forkAsFigaro(t, r.parent)
	r.ownerSets(t, kid, map[string]any{"system.ttl": "1h"})
	if err := r.setLocal(t, kid, kid, map[string]any{"system.ttl": "10m"}); err != nil {
		t.Errorf("a figaro could not shorten its own lifetime: %v", err)
	}
	if err := r.setLocal(t, kid, kid, map[string]any{"system.ttl": "2h"}); err == nil {
		t.Error("a figaro lengthened its own lifetime")
	}
	if err := r.setLocal(t, kid, kid, map[string]any{"system.retired": "manual", "system.ttl": "5m"}); err != nil {
		t.Errorf("a default child could not retire itself with a ttl: %v", err)
	}
	if err := r.setLocal(t, r.parent, r.sibling, map[string]any{"system.ttl": "30m"}); err != nil {
		t.Errorf("a figaro could not shorten the lifetime of a figaro below it: %v", err)
	}
	r.ownerSets(t, r.child, map[string]any{form.ScopesKey: []string{"read:*", "write:aria:self#@self"}})
	if err := r.setLocal(t, r.child, r.sibling, map[string]any{"system.ttl": "5m"}); err == nil {
		t.Error("a figaro with no grant there set the lifetime of a figaro outside its lineage")
	}
	if err := r.setLocal(t, r.parent, r.sibling, map[string]any{"system.retired": "manual", "system.ttl": "5m"}); err != nil {
		t.Errorf("a figaro could not retire a figaro below it with a ttl: %v", err)
	}
}
