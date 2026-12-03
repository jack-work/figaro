package angelus_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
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

func TestABirthThatNamesPathGrantsKeepsThem(t *testing.T) {
	r := logRig(t, defaultPolicy, nil)
	parent := grantedFigaro(t, r)
	named := form.Build(form.Snapshot{}, map[string]json.RawMessage{form.PathGrantsKey: pathGrantsOn(t)}, nil)
	out, err := r.call(asOwner(), rpc.MethodFork, rpc.ForkRequest{FigaroID: parent, Patch: &named})
	if err != nil {
		t.Fatal(err)
	}
	if child := out.(rpc.ForkResponse).Alternative; !holdsPathGrants(t, r, child) {
		t.Fatal("the owner's birth patch naming path grants lost them")
	}
}
