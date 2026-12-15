package authz

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/jkauthz"
	"github.com/jack-work/jkrpc"
)

const namedForm = "@4e0a1d5c8b7f2e3a9c6d0b1f2a3e4d5c"

const grantKeyedPolicy = `
[roles.owner]
permissions = ["*:*"]

[roles.tree-public]
permissions = ["read:aria:` + namedForm + `", "listen:aria:` + namedForm + `"]

[roles.guest]
permissions = ["read:owner:self", "listen:owner:self"]

[roles.reader]
permissions = ["read:*", "listen:*"]

[[bind]]
role = "owner"
principals = ["user:1000"]

[[bind]]
role = "tree-public"
principals = ["user:public@kelliher.info"]

[[bind]]
role = "guest"
principals = ["user:ana@kelliher.info"]

[[bind]]
role = "reader"
principals = ["user:watcher@kelliher.info"]
`

type grantKeyedOutcome string

const (
	served    grantKeyedOutcome = "served"
	refusedBy grantKeyedOutcome = "refused"
	notFound  grantKeyedOutcome = "not found"
)

// What a caller is told is keyed on the resource and its grant on it, never
// on a class of caller. An aria it may not read is not found, computed forms
// and names included. The row-filtered forms reach the handler, which shows
// only rows it may read. @troupe names this node and every peer, so it needs
// read on the daemon or the troupe. The handler-checked methods reach their
// handler, which judges before it looks anything up. A refusal names the
// caller's roles only to a caller that may read the daemon.
func TestWhatACallerIsToldIsKeyedOnItsGrants(t *testing.T) {
	p := loaded(t, grantKeyedPolicy)
	ok := func(context.Context, json.RawMessage) (any, error) { return "ok", nil }
	byHandler := []string{rpc.MethodTroupeIdentity, rpc.MethodTroupeEntries, rpc.MethodTroupeSign, rpc.MethodTroupeLeave, rpc.MethodTroupePolicySet,
		rpc.MethodTroupeAPIKeyList, rpc.MethodTroupeAPIKeyMint, rpc.MethodTroupeAPIKeyRevoke, rpc.MethodImportStatus, rpc.MethodNodeLearn,
		rpc.MethodGCPlan, rpc.MethodGCApply, rpc.MethodGCUndo}
	table := map[string]jkrpc.HandlerFunc{}
	for _, m := range append([]string{rpc.MethodForm, rpc.MethodFollow, rpc.MethodFormLog, rpc.MethodSet, rpc.MethodList, rpc.MethodNodeResolve, rpc.MethodHello}, byHandler...) {
		table[m] = ok
	}
	h := Guard(table, AriaHeader{}, Enforce(p))
	rowFiltered := []string{rpc.TopologyFormID, rpc.AriasFormID, rpc.GlobalAriasFormID, rpc.RecentFormID}
	unreadable := []string{rpc.ReapedFormID, rpc.SuccessionsFormID, "@models", "@skills", "@self", "@a-form", "@ffff0000ffff0000ffff0000ffff0000", "aaaa0001"}
	rows := []struct {
		name    string
		caller  string
		methods []string
		arias   []string
		want    grantKeyedOutcome
		says    string
		never   string
	}{
		{name: "reads and follows its form", caller: "user:public@kelliher.info", methods: []string{rpc.MethodForm, rpc.MethodFollow, rpc.MethodFormLog}, arias: []string{namedForm}, want: served},
		{name: "lists and resolves, rows filtered by the handler", caller: "user:public@kelliher.info", methods: []string{rpc.MethodList, rpc.MethodNodeResolve}, arias: []string{""}, want: served},
		{name: "hello", caller: "user:public@kelliher.info", methods: []string{rpc.MethodHello}, arias: []string{""}, want: served},
		{name: "row-filtered forms reach their handler", caller: "user:public@kelliher.info", methods: []string{rpc.MethodForm, rpc.MethodFollow}, arias: rowFiltered, want: served},
		{name: "what it may not read is not found", caller: "user:public@kelliher.info", methods: []string{rpc.MethodForm, rpc.MethodFollow, rpc.MethodFormLog}, arias: unreadable, want: notFound},
		{name: "@troupe without read on the daemon or troupe", caller: "user:public@kelliher.info", methods: []string{rpc.MethodForm, rpc.MethodFollow}, arias: []string{rpc.TroupeFormID}, want: notFound},
		{name: "handler-checked methods judge in the handler", caller: "user:public@kelliher.info", methods: byHandler, arias: []string{""}, want: served},
		{name: "a refusal names no role to a caller that may not read the daemon", caller: "user:public@kelliher.info", methods: []string{rpc.MethodSet}, arias: []string{namedForm}, want: refusedBy, says: "user:public@kelliher.info may not set on aria:" + namedForm, never: "tree-"},
		{name: "a guest may not read @troupe", caller: "user:ana@kelliher.info", methods: []string{rpc.MethodForm, rpc.MethodFollow}, arias: []string{rpc.TroupeFormID}, want: notFound},
		{name: "a guest reads row-filtered forms", caller: "user:ana@kelliher.info", methods: []string{rpc.MethodForm, rpc.MethodFollow}, arias: rowFiltered, want: served},
		{name: "a reader of everything reads @troupe", caller: "user:watcher@kelliher.info", methods: []string{rpc.MethodForm, rpc.MethodFollow}, arias: []string{rpc.TroupeFormID}, want: served},
		{name: "a reader of the daemon is told its roles", caller: "user:watcher@kelliher.info", methods: []string{rpc.MethodSet}, arias: []string{namedForm}, want: refusedBy, says: "holds reader"},
		{name: "the owner reads @troupe", caller: "user:1000", methods: []string{rpc.MethodForm, rpc.MethodFollow}, arias: []string{rpc.TroupeFormID, "@models"}, want: served},
		{name: "a stranger holds no role", caller: "user:1001", methods: []string{rpc.MethodForm}, arias: []string{rpc.TroupeFormID, rpc.AriasFormID}, want: refusedBy, says: "holds no role"},
	}
	for _, row := range rows {
		pr, err := jkauthz.ParsePrincipal(row.caller)
		if err != nil {
			t.Fatal(err)
		}
		ctx := WithSubject(context.Background(), subject(pr))
		for _, m := range row.methods {
			for _, aria := range row.arias {
				err := call(t, h, ctx, m, aria)
				switch row.want {
				case served:
					if err != nil {
						t.Errorf("%s: %s %s: %v", row.name, m, aria, err)
					}
				case notFound:
					if err == nil || err.Error() != NotFound(m, aria).Error() {
						t.Errorf("%s: %s %s: %v, want not found", row.name, m, aria, err)
					}
				case refusedBy:
					if err == nil || !strings.Contains(err.Error(), row.says) {
						t.Errorf("%s: %s %s: %v, want a refusal saying %q", row.name, m, aria, err, row.says)
					} else if row.never != "" && strings.Contains(err.Error(), row.never) {
						t.Errorf("%s: %s %s: the refusal says %q: %v", row.name, m, aria, row.never, err)
					}
				}
			}
		}
	}
}
