package angelus_test

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/rpc"
)

const publicTreePolicy = `
[roles.owner]
permissions = ["*:*"]

[roles.tree-public]
permissions = ["read:aria:TREE", "listen:aria:TREE"]

[[bind]]
role = "owner"
principals = ["user:SELF"]

[[bind]]
role = "tree-public"
principals = ["user:public@kelliher.info"]
`

const neverForm = "@0123456789abcdef0123456789abcdef"

var (
	computedForms    = []string{rpc.TroupeFormID, rpc.TopologyFormID, rpc.AriasFormID, rpc.GlobalAriasFormID, rpc.RecentFormID, rpc.ReapedFormID, rpc.SuccessionsFormID, "@models", "@skills", "@self"}
	unreadableForms  = []string{rpc.TroupeFormID, rpc.ReapedFormID, rpc.SuccessionsFormID, "@models", "@skills", "@self"}
	rowFilteredForms = []string{rpc.TopologyFormID, rpc.AriasFormID, rpc.GlobalAriasFormID, rpc.RecentFormID}
)

type publicIDs struct{ tree, other, figaro string }

func (ids publicIDs) others() []string { return []string{ids.other, ids.figaro} }

func publicRig(t *testing.T) (grantRig, publicIDs) {
	t.Helper()
	r := newRigWith(t, strings.ReplaceAll(publicTreePolicy, "TREE", neverForm))
	owner := asOwner()
	var ids publicIDs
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

type publicOutcome int

const (
	answered publicOutcome = iota
	filtered
	refused
	refusedByHandler
	hidden
)

func patchSetting(id, key string) map[string]any {
	return map[string]any{rpc.AriaKey: id, "patch": namePatch("defaced")}
}

func patchUnsetting(id, key string) map[string]any {
	return map[string]any{rpc.AriaKey: id, "patch": unsetPatch(key)}
}

// The edge stamps a public visitor user:public, and the policy grants it read
// and listen on one form. Every other verb on that form is refused, naming
// only the request and no role; every node, catalog and name it may not read
// answers as a node that never existed; the row-filtered computed forms answer
// with no other node in them; the handler-checked methods refuse it before
// they name a troupe or a key.
func TestAPublicUserReadsItsFormAndNothingElse(t *testing.T) {
	r, ids := publicRig(t)
	public := as("user", "public@kelliher.info")
	rows := []struct {
		name   string
		method string
		params func(id string) any
		on     []string
		want   publicOutcome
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
		{"asks the troupe's identity", rpc.MethodTroupeIdentity, func(string) any { return rpc.TroupeIdentityRequest{Troupe: "x"} }, []string{""}, refusedByHandler},
		{"asks the troupe's entries", rpc.MethodTroupeEntries, func(string) any { return map[string]any{"troupe": "x"} }, []string{""}, refusedByHandler},
		{"leaves the troupe", rpc.MethodTroupeLeave, func(string) any { return map[string]any{"troupe": "x"} }, []string{""}, refusedByHandler},
		{"mints an api key", rpc.MethodTroupeAPIKeyMint, func(string) any { return map[string]any{"troupe": "x", "id": "k"} }, []string{""}, refusedByHandler},
		{"lists its own api keys", rpc.MethodTroupeAPIKeyList, func(string) any { return map[string]any{} }, []string{""}, filtered},
		{"plans a gc", rpc.MethodGCPlan, func(string) any { return map[string]any{} }, []string{""}, refused},
		{"reads a catalog or a form it may not read", rpc.MethodForm, func(id string) any { return map[string]any{rpc.AriaKey: id} }, unreadableForms, hidden},
		{"follows a catalog or a form it may not read", rpc.MethodFollow, func(id string) any { return map[string]any{rpc.AriaKey: id} }, unreadableForms, hidden},
		{"reads a row-filtered form", rpc.MethodForm, func(id string) any { return map[string]any{rpc.AriaKey: id} }, rowFilteredForms, filtered},
		{"follows a row-filtered form", rpc.MethodFollow, func(id string) any { return map[string]any{rpc.AriaKey: id} }, rowFilteredForms, filtered},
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
			out, err := r.call(public, row.method, row.params(id))
			switch row.want {
			case answered:
				if err != nil {
					t.Errorf("%s: %v", row.name, err)
				}
			case filtered:
				if err != nil {
					t.Errorf("%s %s: %v", row.name, id, err)
					continue
				}
				raw, _ := json.Marshal(out)
				for _, leak := range append(ids.others(), ids.other[1:9], ids.figaro[:8], "tree-public") {
					if strings.Contains(string(raw), leak) {
						t.Errorf("%s %s: the answer names %q: %s", row.name, id, leak, raw)
					}
				}
			case refusedByHandler:
				if err == nil || !strings.Contains(err.Error(), "user:public@kelliher.info may not") {
					t.Errorf("%s: %v, want an authz refusal from the handler", row.name, err)
					continue
				}
				for _, leak := range append(ids.others(), "static", "tree-public", "holds owner", r.policy) {
					if strings.Contains(err.Error(), leak) {
						t.Errorf("%s: the refusal names %q: %v", row.name, leak, err)
					}
				}
			case refused:
				if err == nil {
					t.Errorf("%s: answered", row.name)
					continue
				}
				if !strings.Contains(err.Error(), "user:public@kelliher.info may not") {
					t.Errorf("%s: %v, want an authz refusal", row.name, err)
				}
				for _, leak := range append(ids.others(), "tree-public", "holds owner", "user:"+strconv.Itoa(os.Getuid()), r.policy) {
					if strings.Contains(err.Error(), leak) {
						t.Errorf("%s: the refusal names %q: %v", row.name, leak, err)
					}
				}
			case hidden:
				missing := neverForm
				if !strings.HasPrefix(id, "@") {
					missing = neverForm[1:]
				}
				_, never := r.call(public, row.method, row.params(missing))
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
			t.Errorf("%s: name is %q after the public calls", id, v)
		}
	}
}

func TestAPublicUserListsAndResolvesOnlyItsForm(t *testing.T) {
	r, ids := publicRig(t)
	public := as("user", "public@kelliher.info")
	out, err := r.call(public, rpc.MethodList, rpc.ListRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range out.(rpc.ListResponse).Figaros {
		if row.ID != ids.tree {
			t.Errorf("listed %s", row.ID)
		}
	}
	refs := []string{ids.tree, ids.other, ids.figaro, ids.other[:9], ids.figaro[:8], "@", ""}
	out, err = r.call(public, rpc.MethodNodeResolve, rpc.NodeResolveRequest{Refs: refs})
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
