package angelus_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"
)

func (d endpointRig) wholeFormWith(t *testing.T, id string, keys map[string]any) form.Patch {
	t.Helper()
	before, err := d.backend.FormState(id)
	if err != nil {
		t.Fatal(err)
	}
	set := map[string]json.RawMessage{}
	for k, v := range keys {
		raw, _ := json.Marshal(v)
		set[k] = raw
	}
	after := before.Apply(form.Build(before, set, nil))
	return form.Patch{Scalar: &form.ScalarPatch{Before: before.Root(), After: after.Root()}}
}

func refusedWhole(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: a patch replacing the whole form was taken", what)
	}
	if !strings.Contains(err.Error(), "send an object patch") {
		t.Fatalf("%s: refused, but not as a whole-form patch: %v", what, err)
	}
}

// The Inspector's probe: a tool in a box, claiming its own aria, sends its
// outfit-born child a patch whose root is a scalar holding the whole form
// with system.sandbox moved out. No key guard sees a root scalar, so the endpoint
// refuses the shape itself, through set and qua.
func TestABoxMayNotReplaceAWholeFormToLeaveItsBox(t *testing.T) {
	d := boxEndpointRig(t, "true")
	parent, err := d.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	grant := form.Build(form.Snapshot{}, map[string]json.RawMessage{"system.grants.outfits": json.RawMessage(`["judged"]`)}, nil)
	if _, err := d.h[rpc.MethodSet](asOwner(), withAria(t, parent.FigaroID, rpc.SetRequest{Patch: grant})); err != nil {
		t.Fatal(err)
	}
	c := d.dial(t)
	var forked rpc.ForkResponse
	fork := withAria(t, parent.FigaroID, rpc.ForkRequest{FigaroID: parent.FigaroID, Outfits: []string{"judged"}})
	if err := c.Call(context.Background(), rpc.MethodFork, claimed(t, parent.FigaroID, fork), &forked); err != nil {
		t.Fatalf("the box forking a child: %v", err)
	}
	child := forked.Alternative
	asParent := func(method string, req any) error {
		return c.Call(context.Background(), method, claimed(t, parent.FigaroID, withAria(t, child, req)), nil)
	}
	for _, to := range []string{"local", ""} {
		out := d.wholeFormWith(t, child, map[string]any{"system.sandbox": to, "system.cwd": "/"})
		refusedWhole(t, "set to "+to, asParent(rpc.MethodSet, rpc.SetRequest{Patch: out}))
		refusedWhole(t, "qua to "+to, asParent(rpc.MethodQua, rpc.QuaRequest{Text: "go", Form: &rpc.FormInput{Patch: &out}}))
		if got := d.sandboxOf(t, child); got != "judge" {
			t.Fatalf("a refused whole-form patch moved the child to %q", got)
		}
	}
}

// Every guard that walks the patch's entries sees nothing of a root scalar;
// each is shown a whole-form patch that breaks it, and the form is unchanged.
func TestAWholeFormPatchIsRefusedBeforeAnyKeyGuard(t *testing.T) {
	d := boxEndpointRig(t, "true")
	aria, err := d.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	inBox, err := d.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	role := boxMintsForm(t, d.dial(t), "El Inspector")
	for _, tc := range []struct {
		guard string
		id    string
		keys  map[string]any
	}{
		{"shape", aria.FigaroID, map[string]any{"system.thinking_budget": "lots"}},
		{"reap", aria.FigaroID, map[string]any{"runtime.reaped": true}},
		{"retirement", aria.FigaroID, map[string]any{"system.retirement": "soon"}},
		{"role out of box", role, map[string]any{"target-aria": aria.FigaroID}},
		{"sandbox", inBox.FigaroID, map[string]any{"system.sandbox": "nowhere"}},
	} {
		before, _ := d.backend.FormState(tc.id)
		p := d.wholeFormWith(t, tc.id, tc.keys)
		_, err := d.h[rpc.MethodSet](asOwner(), withAria(t, tc.id, rpc.SetRequest{Patch: p}))
		refusedWhole(t, tc.guard, err)
		if now, _ := d.backend.FormState(tc.id); !now.Diff(before).IsIdentity() {
			t.Fatalf("%s: a refused whole-form patch changed the form", tc.guard)
		}
	}
}

// Every method that takes a patch from a client refuses one that replaces the
// whole form, at every field a patch rides in.
func TestEveryClientPatchFieldRefusesAWholeFormPatch(t *testing.T) {
	d := boxEndpointRig(t, "true")
	aria, err := d.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	whole := d.wholeFormWith(t, aria.FigaroID, map[string]any{"mantra": "whole"})
	list := form.Patch{List: &form.ListPatch{Create: []form.KeyedValue{{Key: "a", Value: form.NewValue(json.RawMessage(`1`))}}}}
	for _, p := range []form.Patch{whole, list} {
		for _, tc := range []struct {
			method string
			id     string
			req    any
		}{
			{rpc.MethodSet, aria.FigaroID, rpc.SetRequest{Patch: p}},
			{rpc.MethodQua, aria.FigaroID, rpc.QuaRequest{Text: "go", Form: &rpc.FormInput{Patch: &p}}},
			{rpc.MethodFork, aria.FigaroID, rpc.ForkRequest{FigaroID: aria.FigaroID, Patch: &p}},
			{rpc.MethodCast, aria.FigaroID, rpc.CastRequest{RolePatch: &p}},
			{rpc.MethodReroute, aria.FigaroID, rpc.RerouteRequest{FigaroID: aria.FigaroID, Outfits: []string{"mock"}, Pins: &p}},
			{rpc.MethodCreate, "", rpc.CreateRequest{Patch: &p, Outfits: []string{"mock"}}},
			{rpc.MethodFormCreate, "", rpc.FormCreateRequest{Patch: &p}},
			{rpc.MethodFormBind, "", rpc.FormBindRequest{Patch: &p}},
			{rpc.MethodImport, "", rpc.ImportRequest{Outfit: "imported", OutfitPatch: p}},
			{rpc.MethodImport, "", rpc.ImportRequest{Outfit: "imported", Form: p}},
		} {
			raw, _ := json.Marshal(tc.req)
			if tc.id != "" {
				raw = withAria(t, tc.id, tc.req)
			}
			_, err := d.h[tc.method](asOwner(), raw)
			refusedWhole(t, tc.method, err)
		}
	}
}

// The owner's own whole-form edits arrive as an object patch, a diff of the
// form as edited, and are not refused, even where a key flips between a value
// and an object.
func TestAnOwnersWholeFormEditIsAnObjectPatchAndLands(t *testing.T) {
	d := boxEndpointRig(t, "true")
	aria, err := d.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	before, err := d.backend.FormState(aria.FigaroID)
	if err != nil {
		t.Fatal(err)
	}
	edited := form.Snapshot{}.Apply(form.Build(form.Snapshot{}, map[string]json.RawMessage{"mantra": json.RawMessage(`"edited"`), "brief": json.RawMessage(`"x"`)}, nil))
	edited = edited.Apply(form.Build(edited, map[string]json.RawMessage{"brief.detail": json.RawMessage(`"y"`)}, nil))
	for _, k := range []string{"system", "aria_id", "runtime"} {
		if raw, ok := before.Get(k); ok {
			edited = edited.Apply(form.Build(edited, map[string]json.RawMessage{k: raw}, nil))
		}
	}
	p := edited.Diff(before)
	if p.Object == nil {
		t.Fatalf("a whole-form edit diffs to %+v, not an object patch", p)
	}
	if _, err := d.h[rpc.MethodSet](asOwner(), withAria(t, aria.FigaroID, rpc.SetRequest{Patch: p})); err != nil {
		t.Fatalf("the owner's whole-form edit: %v", err)
	}
	now, _ := d.backend.FormState(aria.FigaroID)
	if v := now.Lookup("brief.detail"); v == nil || *v != "y" {
		t.Fatalf("the owner's edit did not land: %v", now.Lookup("brief.detail"))
	}
}

func TestAnOwnersKeyEditOfAnAriaTheDaemonBoundLands(t *testing.T) {
	d := boxEndpointRig(t, "true")
	aria, err := d.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	before, err := d.backend.FormState(aria.FigaroID)
	if err != nil {
		t.Fatal(err)
	}
	if before.Lookup(form.SandboxBoundKey) == nil {
		t.Fatalf("a created aria carries no %s, so this test proves nothing", form.SandboxBoundKey)
	}
	edited := before.Apply(form.Build(before, map[string]json.RawMessage{"mantra": json.RawMessage(`"edited"`)}, nil))
	if _, err := d.h[rpc.MethodSet](asOwner(), withAria(t, aria.FigaroID, rpc.SetRequest{Patch: edited.Diff(before)})); err != nil {
		t.Fatalf("the owner's edit of a bound aria: %v", err)
	}
	now, _ := d.backend.FormState(aria.FigaroID)
	if v := now.Lookup("mantra"); v == nil || *v != "edited" {
		t.Fatalf("the owner's edit did not land: %v", now.Lookup("mantra"))
	}
}

// A scalar at a parent key carries its whole subtree, and the patch's entries
// name only the parent. The sandbox, cwd and role-target checks judge the
// keys the patch would change, so replacing system with one value is judged
// like setting the key itself.
func TestAScalarAtAParentKeyIsJudgedByTheKeysItChanges(t *testing.T) {
	d := boxEndpointRig(t, "true")
	parent, err := d.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	c := d.dial(t)
	var forked rpc.ForkResponse
	if err := c.Call(context.Background(), rpc.MethodFork, claimed(t, parent.FigaroID, withAria(t, parent.FigaroID, rpc.ForkRequest{FigaroID: parent.FigaroID})), &forked); err != nil {
		t.Fatalf("the box forking a child: %v", err)
	}
	child := forked.Alternative
	asParent := func(id string, p form.Patch) error {
		return c.Call(context.Background(), rpc.MethodSet, claimed(t, parent.FigaroID, withAria(t, id, rpc.SetRequest{Patch: p})), nil)
	}
	underParent := func(id, top string, keys map[string]any) form.Patch {
		snap, err := d.backend.FormState(id)
		if err != nil {
			t.Fatal(err)
		}
		set := map[string]json.RawMessage{}
		for k, v := range keys {
			raw, _ := json.Marshal(v)
			set[k] = raw
		}
		was, _ := snap.Get(top)
		now, _ := snap.Apply(form.Build(snap, set, nil)).Get(top)
		return form.Patch{Object: &form.ObjectPatch{Update: map[string]form.Patch{top: {Scalar: &form.ScalarPatch{Before: form.NewValue(was), After: form.NewValue(now)}}}}}
	}

	for _, keys := range []map[string]any{{"system.sandbox": "local"}, {"system.sandbox": "local", "system.cwd": "/"}} {
		if err := asParent(child, underParent(child, "system", keys)); err == nil {
			t.Fatalf("a scalar at system carrying %v was taken", keys)
		}
		if got := d.sandboxOf(t, child); got != "judge" {
			t.Fatalf("a refused scalar at system moved the child to %q", got)
		}
	}
	for _, cwd := range []string{"/", "/work"} {
		nested := asParent(child, underParent(child, "system", map[string]any{"system.cwd": cwd}))
		leaf := asParent(child, form.Build(form.Snapshot{}, map[string]json.RawMessage{"system.cwd": json.RawMessage(`"` + cwd + `"`)}, nil))
		if (nested == nil) != (leaf == nil) {
			t.Fatalf("cwd %s: a scalar at system got %v, setting the key got %v", cwd, nested, leaf)
		}
	}
}

// A client that sets a key, then a key below it, sends a scalar whose value
// is an object: a value becoming a branch. That stays a plain edit.
func TestALeafBecomingABranchIsStillAnEdit(t *testing.T) {
	d := boxEndpointRig(t, "true")
	inBox, err := d.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	c := d.dial(t)
	for _, step := range []map[string]json.RawMessage{
		{"note": json.RawMessage(`"plain"`)},
		{"note.detail": json.RawMessage(`"deeper"`)},
		{"note": json.RawMessage(`"plain again"`)},
	} {
		snap, err := d.backend.FormState(inBox.FigaroID)
		if err != nil {
			t.Fatal(err)
		}
		p := snap.Apply(form.Build(snap, step, nil)).Diff(snap)
		if _, flips := step["note.detail"]; flips {
			if u := p.Object.Update["note"]; u.Scalar == nil {
				t.Fatalf("the flip diffs to %+v, not a scalar at note: this test shows nothing", p)
			}
		}
		if err := boxOnAria(t, c, rpc.MethodSet, inBox.FigaroID, rpc.SetRequest{Patch: p}, nil); err != nil {
			t.Fatalf("the box setting %v: %v", step, err)
		}
	}
	snap, _ := d.backend.FormState(inBox.FigaroID)
	if v := snap.Lookup("note"); v == nil || *v != "plain again" {
		t.Fatalf("note is %v", snap.Lookup("note"))
	}
}

// A birth patch that sets system as one value names only system; the fork's
// sandbox check judges the system.sandbox it would give the child.
func TestABirthPatchSettingSystemWholeIsJudgedByItsSandbox(t *testing.T) {
	d := boxEndpointRig(t, "true")
	parent, err := d.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	c := d.dial(t)
	snap, _ := d.backend.FormState(parent.FigaroID)
	was, _ := snap.Get("system")
	for _, to := range []string{"local", "nowhere"} {
		now, _ := snap.Apply(form.Build(snap, map[string]json.RawMessage{"system.sandbox": json.RawMessage(`"` + to + `"`)}, nil)).Get("system")
		p := form.Patch{Object: &form.ObjectPatch{Update: map[string]form.Patch{"system": {Scalar: &form.ScalarPatch{Before: form.NewValue(was), After: form.NewValue(now)}}}}}
		fork := withAria(t, parent.FigaroID, rpc.ForkRequest{FigaroID: parent.FigaroID, Patch: &p})
		err := c.Call(context.Background(), rpc.MethodFork, claimed(t, parent.FigaroID, fork), nil)
		if err == nil || !strings.Contains(err.Error(), "holds use on") {
			t.Fatalf("a fork whose birth patch sets system whole with sandbox %s: %v", to, err)
		}
	}
	keep := form.Build(form.Snapshot{}, map[string]json.RawMessage{"mantra": json.RawMessage(`"child"`)}, nil)
	if err := c.Call(context.Background(), rpc.MethodFork, claimed(t, parent.FigaroID, withAria(t, parent.FigaroID, rpc.ForkRequest{FigaroID: parent.FigaroID, Patch: &keep})), nil); err != nil {
		t.Fatalf("a plain fork from the box: %v", err)
	}
}

// The endpoint reads a patch the way the handler does: encoding/json matches a
// field name in any case, so PATCH, Patch and ROLE_PATCH carry a patch as
// surely as patch does. A request the endpoint cannot decode is refused.
func TestAWholeFormPatchIsRefusedUnderAnySpellingOfItsField(t *testing.T) {
	d := boxEndpointRig(t, "true")
	aria, err := d.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	whole := d.wholeFormWith(t, aria.FigaroID, map[string]any{"system.sandbox": "local", "system.scopes": []string{"*:*"}})
	for _, tc := range []struct {
		method string
		id     string
		params map[string]any
	}{
		{rpc.MethodSet, aria.FigaroID, map[string]any{"PATCH": whole}},
		{rpc.MethodSet, aria.FigaroID, map[string]any{"Patch": whole}},
		{rpc.MethodQua, aria.FigaroID, map[string]any{"text": "go", "form": map[string]any{"Patch": whole}}},
		{rpc.MethodQua, aria.FigaroID, map[string]any{"text": "go", "Form": map[string]any{"PATCH": whole}}},
		{rpc.MethodFork, aria.FigaroID, map[string]any{"figaro_id": aria.FigaroID, "PATCH": whole}},
		{rpc.MethodCast, aria.FigaroID, map[string]any{"ROLE_PATCH": whole}},
		{rpc.MethodReroute, aria.FigaroID, map[string]any{"figaro_id": aria.FigaroID, "outfits": []string{"mock"}, "PINS": whole}},
		{rpc.MethodCreate, "", map[string]any{"outfits": []string{"mock"}, "Patch": whole}},
		{rpc.MethodFormCreate, "", map[string]any{"PATCH": whole}},
		{rpc.MethodFormBind, "", map[string]any{"PATCH": whole}},
		{rpc.MethodImport, "", map[string]any{"outfit": "imported", "OUTFIT_PATCH": whole}},
		{rpc.MethodImport, "", map[string]any{"outfit": "imported", "FORM": whole}},
	} {
		raw, _ := json.Marshal(tc.params)
		if tc.id != "" {
			raw = withAria(t, tc.id, tc.params)
		}
		_, err := d.h[tc.method](asOwner(), raw)
		refusedWhole(t, fmt.Sprintf("%s %s", tc.method, raw[:min(len(raw), 40)]), err)
	}
	snap, _ := d.backend.FormState(aria.FigaroID)
	if v := snap.Lookup("system.sandbox"); v != nil && *v == "local" {
		t.Fatal("a refused patch moved the aria")
	}

	undecodable := withAria(t, aria.FigaroID, map[string]any{"patch": form.Patch{}, "if_version": "soon"})
	if _, err := d.h[rpc.MethodSet](asOwner(), undecodable); err == nil {
		t.Fatal("a set the endpoint cannot decode was passed on")
	}
}

// A dotted member at the top of a form is read as itself on the live form and
// as a path once the form is reloaded, so the two disagree on what
// system.sandbox is. Clients may not write one. Dotted members further down
// keep their name across a reload, and child_policy relies on them; deleting
// a top-level one already there stays possible.
func TestAClientMayNotNameATopLevelMemberWithADot(t *testing.T) {
	d := boxEndpointRig(t, "true")
	parent, err := d.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	c := d.dial(t)
	var forked rpc.ForkResponse
	if err := c.Call(context.Background(), rpc.MethodFork, claimed(t, parent.FigaroID, withAria(t, parent.FigaroID, rpc.ForkRequest{FigaroID: parent.FigaroID})), &forked); err != nil {
		t.Fatal(err)
	}
	child := forked.Alternative
	one := func(v string) form.Value { return form.NewValue(json.RawMessage(v)) }
	for name, p := range map[string]form.Patch{
		"set":    {Object: &form.ObjectPatch{Set: map[string]form.Value{"system.sandbox.x": one(`1`)}}},
		"update": {Object: &form.ObjectPatch{Update: map[string]form.Patch{"system.sandbox": {Scalar: &form.ScalarPatch{Before: one(`null`), After: one(`"judge"`)}}}}},
	} {
		err := c.Call(context.Background(), rpc.MethodSet, claimed(t, parent.FigaroID, withAria(t, child, rpc.SetRequest{Patch: p})), nil)
		if err == nil || !strings.Contains(err.Error(), "a dot") {
			t.Fatalf("%s: a dotted member name was taken: %v", name, err)
		}
		for _, m := range []string{rpc.MethodFork, rpc.MethodCast} {
			req := any(rpc.ForkRequest{FigaroID: parent.FigaroID, Patch: &p})
			if m == rpc.MethodCast {
				req = rpc.CastRequest{RolePatch: &p}
			}
			if err := c.Call(context.Background(), m, claimed(t, parent.FigaroID, withAria(t, parent.FigaroID, req)), nil); err == nil || !strings.Contains(err.Error(), "a dot") {
				t.Fatalf("%s through %s: a dotted member name was taken: %v", name, m, err)
			}
		}
	}
	policy := form.Build(form.Snapshot{}, map[string]json.RawMessage{form.ChildPolicyKey: json.RawMessage(`{"system.scopes": ["send:parent"]}`)}, nil)
	if _, err := d.h[rpc.MethodSet](asOwner(), withAria(t, child, rpc.SetRequest{Patch: policy})); err != nil {
		t.Fatalf("the owner setting a child policy keyed by paths: %v", err)
	}
	dottedTop := form.Patch{Object: &form.ObjectPatch{Set: map[string]form.Value{"system.sandbox": one(`"local"`)}}}
	for name, req := range map[string]rpc.ImportRequest{
		"form":         {Outfit: "judged", Form: dottedTop},
		"outfit_patch": {Outfit: "imported", OutfitPatch: dottedTop},
	} {
		raw, _ := json.Marshal(req)
		if _, err := d.h[rpc.MethodImport](asOwner(), raw); err == nil || !strings.Contains(err.Error(), "a dot") {
			t.Fatalf("an import whose %s names a dotted top-level member: %v", name, err)
		}
	}
	if got := d.sandboxOf(t, child); got != "judge" {
		t.Fatalf("the child moved to %q", got)
	}

	if _, err := d.backend.ApplyFormPrivileged(child, form.Patch{Object: &form.ObjectPatch{Set: map[string]form.Value{"legacy.member": one(`1`)}}}); err != nil {
		t.Fatal(err)
	}
	drop := form.Patch{Object: &form.ObjectPatch{Delete: map[string]form.Value{"legacy.member": one(`1`)}}}
	if _, err := d.h[rpc.MethodSet](asOwner(), withAria(t, child, rpc.SetRequest{Patch: drop})); err != nil {
		t.Fatalf("the owner deleting a dotted member already on the form: %v", err)
	}
}

// An object Set replaces a whole branch, while the patch's entries name only
// the leaves of the new value: a smaller system names no sandbox and still
// drops it. The sandbox check judges the form the write makes, and a birth
// patch the form the child inherits.
func TestReplacingSystemWithLessIsJudgedByTheSandboxItDrops(t *testing.T) {
	d := boxEndpointRig(t, "true")
	parent, err := d.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	c := d.dial(t)
	fork := func(p *form.Patch) (string, error) {
		var forked rpc.ForkResponse
		err := c.Call(context.Background(), rpc.MethodFork, claimed(t, parent.FigaroID, withAria(t, parent.FigaroID, rpc.ForkRequest{FigaroID: parent.FigaroID, Patch: p})), &forked)
		return forked.Alternative, err
	}
	smaller := func(id string) form.Patch {
		snap, err := d.backend.FormState(id)
		if err != nil {
			t.Fatal(err)
		}
		var sys map[string]json.RawMessage
		raw, _ := snap.Get("system")
		if err := json.Unmarshal(raw, &sys); err != nil {
			t.Fatal(err)
		}
		delete(sys, "sandbox")
		delete(sys, "cwd")
		less, _ := json.Marshal(sys)
		return form.Patch{Object: &form.ObjectPatch{Set: map[string]form.Value{"system": form.NewValue(less)}}}
	}
	child, err := fork(nil)
	if err != nil {
		t.Fatal(err)
	}
	p := smaller(child)
	if err := c.Call(context.Background(), rpc.MethodSet, claimed(t, parent.FigaroID, withAria(t, child, rpc.SetRequest{Patch: p})), nil); err == nil {
		t.Fatal("a set replacing system with less was taken")
	}
	if err := c.Call(context.Background(), rpc.MethodQua, claimed(t, parent.FigaroID, withAria(t, child, rpc.QuaRequest{Form: &rpc.FormInput{Patch: &p}})), nil); err == nil || !strings.Contains(err.Error(), "holds use on") {
		t.Fatalf("a qua replacing system with less: %v", err)
	}
	if got := d.sandboxOf(t, child); got != "judge" {
		t.Fatalf("the child moved to %q", got)
	}
	birth := smaller(parent.FigaroID)
	if _, err := fork(&birth); err == nil || !strings.Contains(err.Error(), "holds use on") {
		t.Fatalf("a fork whose birth patch replaces system with less: %v", err)
	}
	drop := form.Build(form.Snapshot{}, nil, []string{"system.sandbox"})
	if _, err := fork(&drop); err == nil || !strings.Contains(err.Error(), "holds use on") {
		t.Fatalf("a fork whose birth patch deletes system.sandbox: %v", err)
	}
}

// A write is judged on one version of the form and committed on whatever the
// form is by then. A box copies its child's system and sends it back whole,
// which changes nothing on the version it read; if the owner changes
// system.max_tokens between the judge and the commit, the copy writes the
// owner's key back. Every judged write, through set or qua, commits only on
// the version it was judged on, and is judged again if the form moved; an
// if_version spelled in another case, or with ſ for s, does not lift the pin.
func TestAWriteCommitsOnlyOnTheVersionItWasJudgedOn(t *testing.T) {
	d := boxEndpointRig(t, "true")
	go func() {
		for range d.p.turns {
		}
	}()
	parent, err := d.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	c := d.dial(t)
	var forked rpc.ForkResponse
	if err := c.Call(context.Background(), rpc.MethodFork, claimed(t, parent.FigaroID, withAria(t, parent.FigaroID, rpc.ForkRequest{FigaroID: parent.FigaroID})), &forked); err != nil {
		t.Fatal(err)
	}
	forkedChild := forked.Alternative
	created, err := d.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	tokens := func(n int) form.Patch {
		return form.Build(form.Snapshot{}, map[string]json.RawMessage{"system.max_tokens": json.RawMessage(strconv.Itoa(n))}, nil)
	}
	var child string
	ownerSets := func(n int) {
		if _, err := d.h[rpc.MethodSet](asOwner(), withAria(t, child, rpc.SetRequest{Patch: tokens(n)})); err != nil {
			t.Error(err)
		}
	}
	for _, tc := range []struct{ method, ifVersion string }{
		{rpc.MethodSet, ""},
		{rpc.MethodQua, ""},
		{rpc.MethodSet, "IF_VERSION"},
		{rpc.MethodSet, "if_verſion"},
		{rpc.MethodQua, "If_Version"},
		{rpc.MethodQua, "if_verſion"},
	} {
		method := tc.method
		child = forkedChild
		if method == rpc.MethodQua {
			child = created.FigaroID
		}
		ownerSets(100)
		reverted := 0
		for trial := range 40 {
			snap, err := d.backend.FormState(child)
			if err != nil {
				t.Fatal(err)
			}
			sys, _ := snap.Get("system")
			copyBack := form.Patch{Object: &form.ObjectPatch{Set: map[string]form.Value{"system": form.NewValue(sys)}}}
			req := any(map[string]any{"patch": copyBack})
			if method == rpc.MethodQua {
				req = map[string]any{"form": map[string]any{"patch": copyBack}}
			}
			if tc.ifVersion != "" {
				if method == rpc.MethodSet {
					req.(map[string]any)[tc.ifVersion] = 0
				} else {
					req.(map[string]any)["form"].(map[string]any)[tc.ifVersion] = 0
				}
			}
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				_ = c.Call(context.Background(), method, claimed(t, parent.FigaroID, withAria(t, child, req)), nil)
			}()
			go func() {
				defer wg.Done()
				ownerSets(200 + trial)
			}()
			wg.Wait()
			now, _ := d.backend.FormState(child)
			if got, _ := now.Get("system.max_tokens"); string(got) == "100" {
				reverted++
			}
			ownerSets(100)
		}
		if reverted > 0 {
			t.Errorf("%s with %q: in %d of 40 trials the box's copy, judged harmless, wrote the owner's system.max_tokens back", method, tc.ifVersion, reverted)
		}
	}
}

// encoding/json fills a field from a member named in any case, the last one
// winning, so two members that name one field let the guard read one value
// and the commit another. The endpoint refuses them.
func TestTwoMembersNamingOneFieldAreRefused(t *testing.T) {
	d := boxEndpointRig(t, "true")
	parent, err := d.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	c := d.dial(t)
	var forked rpc.ForkResponse
	if err := c.Call(context.Background(), rpc.MethodFork, claimed(t, parent.FigaroID, withAria(t, parent.FigaroID, rpc.ForkRequest{FigaroID: parent.FigaroID})), &forked); err != nil {
		t.Fatal(err)
	}
	child := forked.Alternative
	ttl := func(v string) form.Patch {
		return form.Build(form.Snapshot{}, map[string]json.RawMessage{"system.ttl": json.RawMessage(`"` + v + `"`)}, nil)
	}
	if _, err := d.h[rpc.MethodSet](asOwner(), withAria(t, child, rpc.SetRequest{Patch: ttl("2h")})); err != nil {
		t.Fatal(err)
	}
	raw := func(members ...string) json.RawMessage {
		return json.RawMessage("{" + strings.Join(members, ",") + "}")
	}
	member := func(k string, v any) string {
		kb, _ := json.Marshal(k)
		vb, _ := json.Marshal(v)
		return string(kb) + ":" + string(vb)
	}
	for name, tc := range map[string]struct {
		method string
		params json.RawMessage
	}{
		"patch then PATCH":       {rpc.MethodSet, raw(member("patch", ttl("99h")), member("PATCH", ttl("2h")))},
		"PATCH then patch":       {rpc.MethodSet, raw(member("PATCH", ttl("2h")), member("patch", ttl("99h")))},
		"patch twice":            {rpc.MethodSet, raw(member("patch", ttl("99h")), member("patch", ttl("2h")))},
		"if_version and ſ":       {rpc.MethodSet, raw(member("patch", ttl("2h")), member("if_version", 5), member("if_verſion", 0))},
		"form and Form":          {rpc.MethodQua, raw(member("form", map[string]any{"patch": ttl("99h")}), member("Form", map[string]any{"patch": ttl("2h")}))},
		"form.patch and PATCH":   {rpc.MethodQua, raw(member("form", json.RawMessage(raw(member("patch", ttl("99h")), member("PATCH", ttl("2h"))))))},
		"Set and set in a patch": {rpc.MethodSet, raw(member("patch", json.RawMessage(`{"object":{"Set":{"mantra":"a"},"set":{"mantra":"b"}}}`)))},
	} {
		params := append(json.RawMessage(nil), tc.params[:len(tc.params)-1]...)
		params = append(params, ","+member(rpc.AriaKey, child)+","+member(rpc.CallerKey, parent.FigaroID)+"}"...)
		err = c.Call(context.Background(), tc.method, params, nil)
		if err == nil || !strings.Contains(err.Error(), "send it once") {
			t.Errorf("%s: %v", name, err)
		}
	}
	snap, _ := d.backend.FormState(child)
	if got, _ := snap.Get("system.ttl"); string(got) != `"2h"` {
		t.Fatalf("system.ttl is %s, want the owner's 2h", got)
	}
	mantras := form.Patch{Object: &form.ObjectPatch{Set: map[string]form.Value{"Mantra": form.NewValue(json.RawMessage(`"x"`)), "mantra": form.NewValue(json.RawMessage(`"y"`))}}}
	if _, err := d.h[rpc.MethodSet](asOwner(), withAria(t, child, rpc.SetRequest{Patch: mantras})); err != nil {
		t.Fatalf("members of a form are data, and Mantra and mantra are two of them: %v", err)
	}
}

// A member name with a dot under system or runtime reads as a path once the
// form is flattened and rebuilt, as an export does: system["sandbox.x"]
// comes back as system.sandbox = {x}. Only the owner may write one; a child
// policy is keyed by paths and is exempt, and survives an export and import.
func TestOnlyTheOwnerNamesAMemberWithADotUnderSystem(t *testing.T) {
	d := boxEndpointRig(t, "true")
	parent, err := d.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	c := d.dial(t)
	var forked rpc.ForkResponse
	if err := c.Call(context.Background(), rpc.MethodFork, claimed(t, parent.FigaroID, withAria(t, parent.FigaroID, rpc.ForkRequest{FigaroID: parent.FigaroID})), &forked); err != nil {
		t.Fatal(err)
	}
	child := forked.Alternative
	one := func(v string) form.Value { return form.NewValue(json.RawMessage(v)) }
	snap, _ := d.backend.FormState(child)
	sys, _ := snap.Get("system")
	var withDot map[string]json.RawMessage
	_ = json.Unmarshal(sys, &withDot)
	withDot["sandbox.x"] = json.RawMessage(`1`)
	dotted, _ := json.Marshal(withDot)
	for name, p := range map[string]form.Patch{
		"update system":       {Object: &form.ObjectPatch{Update: map[string]form.Patch{"system": {Object: &form.ObjectPatch{Set: map[string]form.Value{"sandbox.x": one(`1`)}}}}}},
		"set system":          {Object: &form.ObjectPatch{Set: map[string]form.Value{"system": form.NewValue(dotted)}}},
		"scalar at system":    {Object: &form.ObjectPatch{Update: map[string]form.Patch{"system": {Scalar: &form.ScalarPatch{Before: form.NewValue(sys), After: form.NewValue(dotted)}}}}},
		"deeper under system": {Object: &form.ObjectPatch{Update: map[string]form.Patch{"system": {Object: &form.ObjectPatch{Set: map[string]form.Value{"tags": one(`{"a.b":1}`)}}}}}},
		"under runtime":       {Object: &form.ObjectPatch{Update: map[string]form.Patch{"runtime": {Object: &form.ObjectPatch{Set: map[string]form.Value{"cut.x": one(`1`)}}}}}},
	} {
		for _, m := range []string{rpc.MethodSet, rpc.MethodQua} {
			req := any(rpc.SetRequest{Patch: p})
			if m == rpc.MethodQua {
				req = rpc.QuaRequest{Form: &rpc.FormInput{Patch: &p}}
			}
			err := c.Call(context.Background(), m, claimed(t, parent.FigaroID, withAria(t, child, req)), nil)
			if err == nil || !strings.Contains(err.Error(), "a dot in a member name under system or runtime") {
				t.Errorf("%s through %s: %v", name, m, err)
			}
		}
	}
	if got := d.sandboxOf(t, child); got != "judge" {
		t.Fatalf("the child's sandbox is %q", got)
	}

	policy := form.Build(form.Snapshot{}, map[string]json.RawMessage{form.ChildPolicyKey: json.RawMessage(`{"system.scopes": ["send:parent"], "mantra": "a lane"}`)}, nil)
	if err := c.Call(context.Background(), rpc.MethodSet, claimed(t, parent.FigaroID, withAria(t, child, rpc.SetRequest{Patch: policy})), nil); err != nil {
		t.Fatalf("the box setting its child's policy, keyed by paths: %v", err)
	}
	snap, _ = d.backend.FormState(child)
	want, _, err := form.ChildPolicy(snap)
	if err != nil {
		t.Fatal(err)
	}
	exported := map[string]json.RawMessage{}
	for k, v := range snap.All() {
		if k != "aria_id" {
			exported[k] = v
		}
	}
	var imported rpc.ImportResponse
	resp, err := d.h[rpc.MethodImport](asOwner(), json.RawMessage(mustJSON(t, rpc.ImportRequest{Outfit: "judged", Form: form.Build(form.Snapshot{}, exported, nil), Messages: []message.Message{{Role: message.RoleInput, Content: []message.Content{message.TextContent("hi")}}}})))
	if err != nil {
		t.Fatalf("importing the export: %v", err)
	}
	imported = resp.(rpc.ImportResponse)
	back, _ := d.backend.FormState(imported.FigaroID)
	got, _, err := form.ChildPolicy(back)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) || string(got["system.scopes"]) != string(want["system.scopes"]) || string(got["mantra"]) != string(want["mantra"]) {
		t.Fatalf("the child policy came back as %v, want %v", got, want)
	}
	if s := back.Lookup("system.sandbox"); s == nil || *s != "judge" {
		t.Fatalf("the imported sandbox is %v", s)
	}

	planted := form.Patch{Object: &form.ObjectPatch{Update: map[string]form.Patch{"system": {Object: &form.ObjectPatch{Set: map[string]form.Value{"note.x": one(`1`)}}}}}}
	if _, err := d.h[rpc.MethodSet](asOwner(), withAria(t, child, rpc.SetRequest{Patch: planted})); err != nil {
		t.Fatalf("the owner naming a dotted member under system: %v", err)
	}
}

// A box's write that meets an owner write between its judging and its commit
// is judged again on the moved form and lands; the box sees no refusal.
func TestAPinnedWriteThatLosesARaceIsJudgedAgainAndLands(t *testing.T) {
	d := boxEndpointRig(t, "true")
	parent, err := d.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	c := d.dial(t)
	var forked rpc.ForkResponse
	if err := c.Call(context.Background(), rpc.MethodFork, claimed(t, parent.FigaroID, withAria(t, parent.FigaroID, rpc.ForkRequest{FigaroID: parent.FigaroID})), &forked); err != nil {
		t.Fatal(err)
	}
	child := forked.Alternative
	hook := &writeAfterJudging{Backend: d.a.Backend}
	d.a.Backend = hook
	hook.land = func() {
		owner := form.Build(form.Snapshot{}, map[string]json.RawMessage{"mantra": json.RawMessage(`"owner"`)}, nil)
		if _, err := d.h[rpc.MethodSet](asOwner(), withAria(t, child, rpc.SetRequest{Patch: owner})); err != nil {
			t.Error(err)
		}
	}
	hook.armed.Store(true)
	tags := form.Build(form.Snapshot{}, map[string]json.RawMessage{"system.tags": json.RawMessage(`{"1":{"note":"box"}}`)}, nil)
	if err := c.Call(context.Background(), rpc.MethodSet, claimed(t, parent.FigaroID, withAria(t, child, rpc.SetRequest{Patch: tags})), nil); err != nil {
		t.Fatalf("a box write that lost one race: %v", err)
	}
	if hook.armed.Load() {
		t.Fatal("the owner's write never landed between the judging and the commit: this test shows nothing")
	}
	snap, _ := d.backend.FormState(child)
	if v := snap.Lookup("mantra"); v == nil || *v != "owner" {
		t.Fatalf("the owner's write: %v", v)
	}
	if v := snap.Lookup("system.tags.1.note"); v == nil || *v != "box" {
		t.Fatalf("the box's write: %v", v)
	}
}

// The id keys are read by exact name where the daemon resolves and places
// them, and by any case where a handler decodes them. Every method's endpoint
// refuses two members that fold to one key and an id key not spelled exactly,
// and a number its scan cannot read does not end the scan early.
func TestEveryEndpointRefusesTwinAndFoldedIDKeys(t *testing.T) {
	d := boxEndpointRig(t, "true")
	inBox, err := d.create(asOwner(), "judged")
	if err != nil {
		t.Fatal(err)
	}
	outside, err := d.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	c := d.dial(t)
	role := boxMintsForm(t, c, "seat")
	for name, tc := range map[string]struct {
		method string
		params string
		want   string
	}{
		"kill with a figaro_id twin":   {rpc.MethodKill, `{"figaro_id":"` + inBox.FigaroID + `","FIGARO_ID":"` + outside.FigaroID + `","now":true}`, "name one field"},
		"kill with a NOW twin":         {rpc.MethodKill, `{"figaro_id":"` + inBox.FigaroID + `","now":true,"NOW":false}`, "name one field"},
		"study with FORM_ID":           {rpc.MethodStudy, `{"figaro_id":"` + inBox.FigaroID + `","FORM_ID":"` + role + `"}`, "spelled exactly"},
		"study with form_id twice":     {rpc.MethodStudy, `{"figaro_id":"` + inBox.FigaroID + `","form_id":"` + role + `","form_ıd":"x","fOrm_id":"` + role + `"}`, "name one field"},
		"kill with a twin after 1e999": {rpc.MethodKill, `{"figaro_id":"` + inBox.FigaroID + `","pad":1e999,"FIGARO_ID":"` + outside.FigaroID + `","now":true}`, "figaro_id"},
		"study after 1e999":            {rpc.MethodStudy, `{"figaro_id":"` + inBox.FigaroID + `","pad":[1e999],"FORM_ID":"` + role + `"}`, "FORM_ID"},
		"cast with role_ıd untouched":  {rpc.MethodCast, `{"figaro_id":"` + inBox.FigaroID + `","form_id":"` + role + `","role_ıd":"x"}`, ""},
	} {
		err := c.Call(context.Background(), tc.method, json.RawMessage(tc.params), nil)
		switch {
		case tc.want == "" && err != nil && (strings.Contains(err.Error(), "name one field") || strings.Contains(err.Error(), "spelled exactly")):
			t.Errorf("%s: a key that folds to no id key was refused: %v", name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, alive := d.backend.Node(outside.FigaroID); !alive {
		t.Fatal("a twin figaro_id killed the aria outside the box")
	}
}

// A lone member spelled in another case, or with ſ for s, is the field to a
// handler and nothing to a check that looks for the field by name. The endpoint
// rewrites it under the field's own name before any check, so a guest's
// outfits are dressed and judged however it spells them.
func TestAFieldSpelledAnotherWayIsJudgedAsTheField(t *testing.T) {
	for name, body := range map[string]string{
		"form.OUTFITS": `"form":{"OUTFITS":["seatfull"]}`,
		"FORM.outfitſ": `"FORM":{"outfitſ":["seatfull"],"patch":{"object":{"set":{"mantra":"x"}}}}`,
	} {
		q := newQuaTraceRig(t)
		if err := q.qua(as("user", "guest"), body); err == nil {
			t.Errorf("%s: a guest's qua dressing it in an outfit it may not name was taken", name)
		}
		s, _ := q.r.backend.FormState(q.aria)
		if v, ok := s.Get("system.scopes"); ok {
			t.Errorf("%s: a guest's qua set system.scopes to %s", name, v)
		}
	}
}
