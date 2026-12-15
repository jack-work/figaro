package angelus_test

import (
	"os"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/rpc"
)

const anonymousTreePolicy = `
[roles.owner]
permissions = ["*:*"]

[roles.tree-public]
permissions = ["read:aria:TREE", "listen:aria:TREE"]

[[bind]]
role = "owner"
principals = ["user:SELF"]

[[bind]]
role = "tree-public"
principals = ["anonymous:public"]
`

const neverForm = "@0123456789abcdef0123456789abcdef"

var computedForms = []string{rpc.TroupeFormID, rpc.TopologyFormID, rpc.AriasFormID, rpc.GlobalAriasFormID, rpc.RecentFormID, rpc.ReapedFormID, rpc.SuccessionsFormID, "@models", "@skills", "@self"}

type anonymousIDs struct{ tree, other, figaro string }

func (ids anonymousIDs) others() []string { return []string{ids.other, ids.figaro} }

func anonymousRig(t *testing.T) (grantRig, anonymousIDs) {
	t.Helper()
	r := newRigWith(t, strings.ReplaceAll(anonymousTreePolicy, "TREE", neverForm))
	owner := asOwner()
	var ids anonymousIDs
	for _, id := range []*string{&ids.tree, &ids.other} {
		out, err := r.call(owner, rpc.MethodFormCreate, rpc.FormCreateRequest{Patch: namePatch("a form")})
		if err != nil {
			t.Fatal(err)
		}
		*id = out.(rpc.FormCreateResponse).FormID
	}
	made, err := r.create(owner, "mock")
	if err != nil {
		t.Fatal(err)
	}
	ids.figaro = made.FigaroID
	text, err := os.ReadFile(r.policy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.policy, []byte(strings.ReplaceAll(string(text), neverForm, ids.tree)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.a.Policies.Reload(r.policy); err != nil {
		t.Fatal(err)
	}
	return r, ids
}

type anonymousOutcome int

const (
	answered anonymousOutcome = iota
	refused
	hidden
)

func patchSetting(id, key string) map[string]any {
	return map[string]any{rpc.AriaKey: id, "patch": namePatch("defaced")}
}

func patchUnsetting(id, key string) map[string]any {
	return map[string]any{rpc.AriaKey: id, "patch": unsetPatch(key)}
}

// The anonymous caller holds read and listen on one form. Every other verb on
// that form is refused, naming only the request; every other node answers as
// a node that never existed.
func TestAnonymousReadsItsFormAndNothingElse(t *testing.T) {
	r, ids := anonymousRig(t)
	anon := as("anonymous", "public")
	rows := []struct {
		name   string
		method string
		params func(id string) any
		on     []string
		want   anonymousOutcome
	}{
		{"reads the form", rpc.MethodForm, func(id string) any { return map[string]any{rpc.AriaKey: id} }, []string{ids.tree}, answered},
		{"reads the form's history", rpc.MethodFormLog, func(id string) any { return rpc.FormLogRequest{FigaroID: id} }, []string{ids.tree}, answered},
		{"sets a key", rpc.MethodSet, func(id string) any { return patchSetting(id, "name") }, []string{ids.tree}, refused},
		{"deletes a key", rpc.MethodSet, func(id string) any { return patchUnsetting(id, "name") }, []string{ids.tree}, refused},
		{"sends", rpc.MethodQua, func(id string) any { return map[string]any{rpc.AriaKey: id, "text": "hi"} }, []string{ids.tree}, refused},
		{"forks", rpc.MethodFork, func(id string) any { return rpc.ForkRequest{FigaroID: id} }, []string{ids.tree}, refused},
		{"kills", rpc.MethodKill, func(id string) any { return rpc.KillRequest{FigaroID: id, Now: true} }, []string{ids.tree}, refused},
		{"binds a figaro to it", rpc.MethodFormBind, func(id string) any { return rpc.FormBindRequest{Parent: id} }, []string{ids.tree}, refused},
		{"creates a figaro", rpc.MethodCreate, func(string) any { return rpc.CreateRequest{Outfits: []string{"mock"}} }, []string{""}, refused},
		{"mints a form", rpc.MethodFormCreate, func(string) any { return rpc.FormCreateRequest{Patch: namePatch("mine")} }, []string{""}, refused},
		{"asks the troupe's identity", rpc.MethodTroupeIdentity, func(string) any { return rpc.TroupeIdentityRequest{Troupe: "x"} }, []string{""}, refused},
		{"asks the troupe's entries", rpc.MethodTroupeEntries, func(string) any { return map[string]any{"troupe": "x"} }, []string{""}, refused},
		{"reads a computed form", rpc.MethodForm, func(id string) any { return map[string]any{rpc.AriaKey: id} }, computedForms, hidden},
		{"follows a computed form", rpc.MethodFollow, func(id string) any { return map[string]any{rpc.AriaKey: id} }, computedForms, hidden},
		{"reads a computed form's history", rpc.MethodFormLog, func(id string) any { return rpc.FormLogRequest{FigaroID: id} }, computedForms, hidden},
		{"reads a form by name", rpc.MethodForm, func(id string) any { return map[string]any{rpc.AriaKey: id} }, []string{"@a-form"}, hidden},
		{"reads another node", rpc.MethodForm, func(id string) any { return map[string]any{rpc.AriaKey: id} }, ids.others(), hidden},
		{"reads another node by prefix", rpc.MethodForm, func(id string) any { return map[string]any{rpc.AriaKey: id[:9]} }, ids.others(), hidden},
		{"reads a figaro's context", rpc.MethodContext, func(id string) any { return map[string]any{rpc.AriaKey: id} }, []string{ids.figaro}, hidden},
		{"reads another node's history", rpc.MethodFormLog, func(id string) any { return rpc.FormLogRequest{FigaroID: id} }, ids.others(), hidden},
		{"sets another node", rpc.MethodSet, func(id string) any { return patchSetting(id, "name") }, ids.others(), hidden},
		{"kills another node", rpc.MethodKill, func(id string) any { return rpc.KillRequest{FigaroID: id, Now: true} }, ids.others(), hidden},
	}
	for _, row := range rows {
		for _, id := range row.on {
			_, err := r.call(anon, row.method, row.params(id))
			switch row.want {
			case answered:
				if err != nil {
					t.Errorf("%s: %v", row.name, err)
				}
			case refused:
				if err == nil {
					t.Errorf("%s: answered", row.name)
					continue
				}
				if !strings.Contains(err.Error(), "anonymous:public may not") {
					t.Errorf("%s: %v, want an authz refusal", row.name, err)
				}
				for _, leak := range append(ids.others(), "tree-public", "owner", "user:", r.policy) {
					if strings.Contains(err.Error(), leak) {
						t.Errorf("%s: the refusal names %q: %v", row.name, leak, err)
					}
				}
			case hidden:
				missing := neverForm
				if !strings.HasPrefix(id, "@") {
					missing = neverForm[1:]
				}
				_, never := r.call(anon, row.method, row.params(missing))
				if err == nil || never == nil {
					t.Errorf("%s %s: answered %v, never-existing answered %v", row.name, id, err, never)
					continue
				}
				if got, want := err.Error(), strings.ReplaceAll(never.Error(), missing, id); !strings.HasPrefix(row.name, "reads another node by prefix") && got != want {
					t.Errorf("%s: tells a hidden node from a missing one:\n  hidden:  %s\n  missing: %s", row.name, got, want)
				}
				if !strings.Contains(err.Error(), "not found") {
					t.Errorf("%s: %v, want not found", row.name, err)
				}
			}
		}
	}
	for _, id := range []string{ids.tree, ids.other} {
		if v := r.keyOfForm(t, id, "name"); v != "a form" {
			t.Errorf("%s: name is %q after the anonymous calls", id, v)
		}
	}
}

func TestAnonymousListsAndResolvesOnlyItsForm(t *testing.T) {
	r, ids := anonymousRig(t)
	anon := as("anonymous", "public")
	out, err := r.call(anon, rpc.MethodList, rpc.ListRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range out.(rpc.ListResponse).Figaros {
		if row.ID != ids.tree {
			t.Errorf("listed %s", row.ID)
		}
	}
	refs := []string{ids.tree, ids.other, ids.figaro, ids.other[:9], ids.figaro[:8], "@", ""}
	out, err = r.call(anon, rpc.MethodNodeResolve, rpc.NodeResolveRequest{Refs: refs})
	if err != nil {
		t.Fatal(err)
	}
	for ref, id := range out.(rpc.NodeResolveResponse).IDs {
		if id != ids.tree {
			t.Errorf("resolved %q to %s", ref, id)
		}
	}
}

func (r grantRig) keyOfForm(t *testing.T, id, key string) string {
	t.Helper()
	snap, err := r.backend.FormState(id)
	if err != nil {
		t.Fatal(err)
	}
	if v := snap.Lookup(key); v != nil {
		return *v
	}
	return ""
}
