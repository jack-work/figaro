package formapply

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
)

func snapshot(t *testing.T, raw string) form.Snapshot {
	t.Helper()
	var s form.Snapshot
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestManagedLeavesPreserveOccupancyAndUnmanagedValues(t *testing.T) {
	current := snapshot(t, `{"charter":{"purpose":"old","note":"keep"},"target-aria":"holder","handoff":"keep.md","system":{"provider":"keep"},"comment_1":{"body":"keep"}}`)
	desired := snapshot(t, `{"charter":{"purpose":"new"},"target-aria":"wrong","system":{"provider":"wrong"}}`)
	managed := []string{"charter.purpose"}
	patch, err := Plan(current, desired, managed, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := current.Apply(patch)
	want := snapshot(t, `{"charter":{"purpose":"new","note":"keep"},"target-aria":"holder","handoff":"keep.md","system":{"provider":"keep"},"comment_1":{"body":"keep"}}`)
	if !got.Diff(want).IsIdentity() {
		t.Fatalf("wrong managed result: %s", got.Root().Raw())
	}
	repeated, err := Plan(got, desired, managed, nil, nil)
	if err != nil || !repeated.IsIdentity() {
		t.Fatalf("second application must be a no-op: %v, %v", repeated, err)
	}
	if !reflect.DeepEqual(managed, []string{"charter.purpose"}) {
		t.Fatal("planner mutated its caller's managed paths")
	}
}

func TestOnlyExplicitlyManagedMissingValuesAreRemoved(t *testing.T) {
	current := snapshot(t, `{"charter":{"purpose":"old","obsolete":"remove","note":"keep"}}`)
	desired := snapshot(t, `{"charter":{"purpose":"new"}}`)
	patch, err := Plan(current, desired, []string{"charter.purpose", "charter.obsolete", "charter.absent"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := current.Apply(patch)
	want := snapshot(t, `{"charter":{"purpose":"new","note":"keep"}}`)
	if !got.Diff(want).IsIdentity() {
		t.Fatalf("unmanaged data changed: %s", got.Root().Raw())
	}
}

func TestManagedPathsCannotClaimRuntimeStateOrOverlap(t *testing.T) {
	for _, paths := range [][]string{
		nil, {""}, {"charter..purpose"}, {" charter"}, {"charter.*"}, {"charter[0]"},
		{"system"}, {"system.provider"}, {"target-aria"}, {"aria_id"}, {"handoff"},
		{"comment_1.body"}, {"thread_1"}, {"credentials"}, {"permissions"},
		{"charter", "charter.purpose"}, {"charter", "charter-extra", "charter.purpose"},
		{"charter.purpose", "charter.purpose"},
	} {
		t.Run(strings.Join(paths, ","), func(t *testing.T) {
			if p, err := Plan(form.Snapshot{}, form.Snapshot{}, paths, nil, nil); err == nil || !p.IsIdentity() {
				t.Fatalf("managed paths %q accepted: %v", paths, err)
			}
		})
	}
	for _, path := range []string{"runtime", "runtime.forked_from", "runtime.anything.below", "model", "token_budget"} {
		if _, err := Plan(form.Snapshot{}, form.Snapshot{}, []string{path}, nil, OperatorPrefixes); err == nil || !strings.Contains(err.Error(), "written only by the daemon") {
			t.Errorf("the owner's managed path %q: %v", path, err)
		}
	}
}

func TestManagedChildCannotReplaceAnUnmanagedScalarAncestor(t *testing.T) {
	for _, pair := range [][2]string{
		{`{"charter":"keep"}`, `{"charter":{"purpose":"new"}}`},
		{`{"charter":{"purpose":"keep"}}`, `{"charter":"wrong"}`},
		{`{"charter":null}`, `{}`},
		{`{"charter":[]}`, `{}`},
	} {
		if _, err := Plan(snapshot(t, pair[0]), snapshot(t, pair[1]), []string{"charter.purpose"}, nil, nil); err == nil {
			t.Fatalf("accepted a scalar/list ancestor: %v", pair)
		}
	}
}

func TestManagedPathsCannotCoverOrEnterAHeldKey(t *testing.T) {
	held := []string{"succession-policy", "worker.pool", "charter.handoff"}
	for _, path := range []string{"succession-policy", "succession-policy.outfit", "worker", "worker.pool", "charter", "charter.handoff", "charter.handoff.file"} {
		if p, err := Plan(form.Snapshot{}, form.Snapshot{}, []string{path}, held, nil); err == nil || !p.IsIdentity() {
			t.Fatalf("managed path %q touches a held key and was accepted: %v", path, err)
		}
	}
	for _, path := range []string{"charter.purpose", "worker-notes", "workers.pool", "charter.handoffs"} {
		if _, err := Plan(form.Snapshot{}, form.Snapshot{}, []string{path}, held, nil); err != nil {
			t.Fatalf("managed path %q is beside the held keys, not on them: %v", path, err)
		}
	}
}

func TestOperatorPrefixesOpenOnlyThemselvesEvenWhereHeld(t *testing.T) {
	current := snapshot(t, `{"system":{"provider":"keep","fanout":{"max_children":2,"mint":true}}}`)
	desired := snapshot(t, `{"system":{"provider":"wrong","fanout":{"max_children":3}}}`)
	held := []string{"system.fanout.max_children", "system.fanout.mint", "system.sandbox"}
	patch, err := Plan(current, desired, []string{"system.fanout.max_children", "system.fanout.mint"}, held, OperatorPrefixes)
	if err != nil {
		t.Fatal(err)
	}
	want := snapshot(t, `{"system":{"provider":"keep","fanout":{"max_children":3}}}`)
	if got := current.Apply(patch); !got.Diff(want).IsIdentity() {
		t.Fatalf("wrong operator result: %s", got.Root().Raw())
	}
	for _, path := range []string{"system", "system.provider", "system.sandbox", "system.fanoutx", "target-aria"} {
		if _, err := Plan(current, desired, []string{path}, held, OperatorPrefixes); err == nil {
			t.Fatalf("operator managed %q outside its prefixes", path)
		}
	}
	if _, err := Plan(current, desired, []string{"system.fanout.max_children"}, held, nil); err == nil {
		t.Fatal("a caller without the operator prefixes managed system.fanout")
	}
}

func TestTheOperatorManagesARolesOutfitGrantsAndNothingBesideThem(t *testing.T) {
	current := snapshot(t, `{"system":{"model":"keep"}}`)
	desired := snapshot(t, `{"system":{"model":"wrong","grants":{"outfits":["hk","model-*"],"other":["x"]}}}`)
	patch, err := Plan(current, desired, []string{form.OutfitGrantsKey}, form.ProtectedKeys(), OperatorPrefixes)
	if err != nil {
		t.Fatal(err)
	}
	want := snapshot(t, `{"system":{"model":"keep","grants":{"outfits":["hk","model-*"]}}}`)
	if got := current.Apply(patch); !got.Diff(want).IsIdentity() {
		t.Fatalf("wrong operator result: %s", got.Root().Raw())
	}
	for _, path := range []string{form.GrantsKey, form.GrantsKey + ".other"} {
		if _, err := Plan(current, desired, []string{path}, form.ProtectedKeys(), OperatorPrefixes); err == nil {
			t.Fatalf("operator managed %q", path)
		}
	}
	if _, err := Plan(current, desired, []string{form.OutfitGrantsKey}, form.ProtectedKeys(), nil); err == nil {
		t.Fatal("a caller without the operator prefixes managed system.grants.outfits")
	}
}

func TestANonOwnerIsToldOperatorPathsAreOwnerOnlyAndOtherSystemPathsReserved(t *testing.T) {
	_, err := Plan(form.Snapshot{}, form.Snapshot{}, []string{"system.grants.outfits"}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "owner-only") || strings.Contains(err.Error(), "reserved") {
		t.Fatalf("operator path without the prefixes: %v", err)
	}
	_, err = Plan(form.Snapshot{}, form.Snapshot{}, []string{"system.provider"}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("plain system path: %v", err)
	}
}
func TestManagedApplyMaySetARolesDeclaredStudies(t *testing.T) {
	desired := form.FromMap(map[string]json.RawMessage{form.RoleStudiesPath("@queue"): json.RawMessage(`["queue.**"]`)})
	patch, err := Plan(form.Snapshot{}, desired, []string{form.RoleStudiesKey}, nil, OperatorPrefixes)
	if err != nil {
		t.Fatalf("managed apply refuses %s: %v", form.RoleStudiesKey, err)
	}
	if patch.IsIdentity() {
		t.Fatal("managed apply planned nothing for a declared study")
	}
}
