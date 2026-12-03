package angelus_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/authz"
)

func pathGrantsOn(t *testing.T) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal([]form.PathGrant{{Path: "/srv/seat", Mode: "rw", Until: time.Now().Add(time.Hour)}})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func holdsPathGrants(t *testing.T, r grantRig, id string) bool {
	t.Helper()
	snap, err := r.backend.FormState(id)
	if err != nil {
		t.Fatal(err)
	}
	_, has := snap.Get(form.PathGrantsKey)
	return has
}

func grantedFigaro(t *testing.T, r grantRig) string {
	t.Helper()
	made, err := r.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.backend.ApplyForm(made.FigaroID, form.Build(form.Snapshot{}, map[string]json.RawMessage{form.PathGrantsKey: pathGrantsOn(t)}, nil)); err != nil {
		t.Fatal(err)
	}
	return made.FigaroID
}

func grantedForm(t *testing.T, r grantRig) string {
	t.Helper()
	id, _, err := r.backend.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{
		"system.provider":  json.RawMessage(`"mock"`),
		"system.model":     json.RawMessage(`"mock"`),
		form.PathGrantsKey: pathGrantsOn(t),
		"name":             json.RawMessage(`"seat"`),
	}, nil))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestAForkIsBornWithoutItsParentsPathGrants(t *testing.T) {
	r := logRig(t, defaultPolicy, nil)
	parent := grantedFigaro(t, r)
	out, err := r.call(asOwner(), rpc.MethodFork, rpc.ForkRequest{FigaroID: parent})
	if err != nil {
		t.Fatal(err)
	}
	if child := out.(rpc.ForkResponse).Alternative; holdsPathGrants(t, r, child) {
		t.Fatal("a fork carries its parent's path grants")
	}
	if !holdsPathGrants(t, r, parent) {
		t.Fatal("forking took the parent's own grants")
	}
}

func TestAFigaroBoundFromAGrantedFormIsBornWithoutItsGrants(t *testing.T) {
	r := logRig(t, defaultPolicy, nil)
	out, err := r.call(asOwner(), rpc.MethodFormBind, rpc.FormBindRequest{Parent: grantedForm(t, r)})
	if err != nil {
		t.Fatal(err)
	}
	if id := out.(rpc.FormBindResponse).FigaroID; holdsPathGrants(t, r, id) {
		t.Fatal("form.bind under a granted form carries its grants")
	}
}

func TestAFormCreatedUnderAGrantedFormIsBornWithoutItsGrants(t *testing.T) {
	r := logRig(t, defaultPolicy, nil)
	named := form.Build(form.Snapshot{}, map[string]json.RawMessage{"name": json.RawMessage(`"copy"`)}, nil)
	out, err := r.call(asOwner(), rpc.MethodFormCreate, rpc.FormCreateRequest{Parent: grantedForm(t, r), Patch: &named})
	if err != nil {
		t.Fatal(err)
	}
	if id := out.(rpc.FormCreateResponse).FormID; holdsPathGrants(t, r, id) {
		t.Fatal("form.create under a granted form carries its grants")
	}
}

const guestPolicy = `
[roles.owner]
permissions = ["*:*"]

[roles.guest]
permissions = ["create:*", "mint:*", "fork:*", "read:*", "use:*"]

[[bind]]
role = "owner"
principals = ["user:SELF"]

[[bind]]
role = "guest"
principals = ["user:guest"]
`

func asGuest() context.Context { return authz.WithDoor(as("user", "guest"), authz.DoorLocal) }

func birthPatches(t *testing.T, inherited json.RawMessage) map[string]*form.Patch {
	t.Helper()
	other, _ := json.Marshal([]form.PathGrant{{Path: "/srv/other", Mode: "rw", Until: time.Now().Add(time.Hour)}})
	same := form.Build(form.Snapshot{}, map[string]json.RawMessage{form.PathGrantsKey: inherited}, nil)
	different := form.Build(form.Snapshot{}, map[string]json.RawMessage{form.PathGrantsKey: other}, nil)
	return map[string]*form.Patch{"no patch": nil, "the same value": &same, "a different value": &different}
}

func pathGrantsRaw(t *testing.T, r grantRig, id string) json.RawMessage {
	t.Helper()
	snap, err := r.backend.FormState(id)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := snap.Get(form.PathGrantsKey)
	return raw
}

func TestNoBirthGivesAGuestTheGrantsOfTheFormItIsBornFrom(t *testing.T) {
	r := newRigWith(t, guestPolicy)
	source := grantedForm(t, r)
	inherited := pathGrantsRaw(t, r, source)
	forked, err := r.create(asGuest(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.backend.ApplyForm(forked.FigaroID, form.Build(form.Snapshot{}, map[string]json.RawMessage{form.PathGrantsKey: inherited}, nil)); err != nil {
		t.Fatal(err)
	}
	births := map[string]func(*form.Patch) (string, error){
		"form.bind": func(p *form.Patch) (string, error) {
			out, err := r.call(asGuest(), rpc.MethodFormBind, rpc.FormBindRequest{Parent: source, Patch: p})
			if err != nil {
				return "", err
			}
			return out.(rpc.FormBindResponse).FigaroID, nil
		},
		"form.create under a parent": func(p *form.Patch) (string, error) {
			if p == nil {
				named := form.Build(form.Snapshot{}, map[string]json.RawMessage{"name": json.RawMessage(`"copy"`)}, nil)
				p = &named
			}
			out, err := r.call(asGuest(), rpc.MethodFormCreate, rpc.FormCreateRequest{Parent: source, Patch: p})
			if err != nil {
				return "", err
			}
			return out.(rpc.FormCreateResponse).FormID, nil
		},
		"fork -S": func(p *form.Patch) (string, error) {
			out, err := r.call(asGuest(), rpc.MethodFork, rpc.ForkRequest{FigaroID: forked.FigaroID, Patch: p})
			if err != nil {
				return "", err
			}
			return out.(rpc.ForkResponse).Alternative, nil
		},
	}
	for path, birth := range births {
		for name, patch := range birthPatches(t, inherited) {
			id, err := birth(patch)
			if err != nil {
				if name != "a different value" {
					t.Errorf("%s with %s was refused: %v", path, name, err)
				}
				continue
			}
			if got := pathGrantsRaw(t, r, id); got != nil {
				t.Errorf("%s with %s: the guest's newborn holds %s", path, name, got)
			}
		}
	}
}

func TestTheOwnerGrantsANewbornByWritingItsFormAfterBirth(t *testing.T) {
	r := newRigWith(t, guestPolicy)
	source := grantedForm(t, r)
	inherited := pathGrantsRaw(t, r, source)
	same := form.Build(form.Snapshot{}, map[string]json.RawMessage{form.PathGrantsKey: inherited}, nil)
	out, err := r.call(asOwner(), rpc.MethodFormBind, rpc.FormBindRequest{Parent: source, Patch: &same})
	if err != nil {
		t.Fatal(err)
	}
	id := out.(rpc.FormBindResponse).FigaroID
	if got := pathGrantsRaw(t, r, id); got != nil {
		t.Fatalf("a birth kept path grants: %s", got)
	}
	if _, err := r.h[rpc.MethodSet](asOwner(), withAria(t, id, rpc.SetRequest{Patch: same})); err != nil {
		t.Fatalf("the owner's write after birth: %v", err)
	}
	if pathGrantsRaw(t, r, id) == nil {
		t.Fatal("the owner's write after birth did not land")
	}
	if _, err := r.h[rpc.MethodSet](asGuest(), withAria(t, id, rpc.SetRequest{Patch: same})); err == nil {
		t.Fatal("a guest wrote path grants after birth")
	}
}

func TestAnInteriorForkGetsNoGrantItsParentHeldThen(t *testing.T) {
	r := newRigWith(t, guestPolicy)
	made, err := r.create(asOwner(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	p := made.FigaroID
	if _, err := r.backend.ApplyForm(p, form.Build(form.Snapshot{}, map[string]json.RawMessage{form.PathGrantsKey: pathGrantsOn(t)}, nil)); err != nil {
		t.Fatal(err)
	}
	ir, err := r.backend.OpenFigIR(p)
	if err != nil {
		t.Fatal(err)
	}
	var whileGranted uint64
	for turn := range 2 {
		for _, role := range []message.Role{message.RoleInput, message.RoleOutput} {
			e, err := ir.Append(arialog.Entry[message.Message]{Payload: message.Message{Role: role, Content: []message.Content{message.TextContent("turn")}, Timestamp: time.Now().UnixMilli()}})
			if err != nil {
				t.Fatal(err)
			}
			if turn == 0 {
				whileGranted = e.LT
			}
		}
	}
	if _, err := r.backend.ApplyForm(p, form.Build(form.Snapshot{}, nil, []string{form.PathGrantsKey})); err != nil {
		t.Fatal(err)
	}
	if pathGrantsRaw(t, r, p) != nil {
		t.Fatal("the revoke did not land")
	}
	for who, ctx := range map[string]context.Context{"owner": asOwner(), "guest": asGuest()} {
		for at, req := range map[string]rpc.ForkRequest{
			"by LT":   {FigaroID: p, AtLT: whileGranted},
			"by turn": {FigaroID: p, AtTurn: 2},
		} {
			out, err := r.call(ctx, rpc.MethodFork, req)
			if err != nil {
				t.Fatalf("%s forking %s: %v", who, at, err)
			}
			if got := pathGrantsRaw(t, r, out.(rpc.ForkResponse).Alternative); got != nil {
				t.Errorf("%s forking %s: the child holds the revoked grant %s", who, at, got)
			}
		}
	}
}

func TestAGuestCannotWritePathGrantsAsADottedMember(t *testing.T) {
	r := newRigWith(t, guestPolicy)
	source := grantedForm(t, r)
	made, err := r.create(asGuest(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	inner, _ := json.Marshal(map[string]json.RawMessage{"grants.paths": pathGrantsOn(t)})
	dotted := form.Build(form.Snapshot{}, map[string]json.RawMessage{"system": inner}, nil)
	if _, err := r.h[rpc.MethodSet](asGuest(), withAria(t, made.FigaroID, rpc.SetRequest{Patch: dotted})); err == nil {
		t.Error("set: a guest wrote system.grants.paths as a dotted member")
	}
	if out, err := r.call(asGuest(), rpc.MethodFork, rpc.ForkRequest{FigaroID: made.FigaroID, Patch: &dotted}); err == nil {
		t.Errorf("fork -S: a guest's birth patch with a dotted member was accepted (child %v)", out)
	}
	if out, err := r.call(asGuest(), rpc.MethodFormBind, rpc.FormBindRequest{Parent: source, Patch: &dotted}); err == nil {
		t.Errorf("form.bind: a guest's birth patch with a dotted member was accepted (child %v)", out)
	}
	if got := pathGrantsRaw(t, r, made.FigaroID); got != nil {
		t.Fatalf("the guest's figaro holds %s", got)
	}
}
