package angelus_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/jkauthz"
	"github.com/stretchr/testify/require"
)

const (
	pickAction  = "models pick, aria in no box"
	toolsAction = "set system.tools (owner-held)"
	ttlAction   = "set system.ttl (lengthen)"

	delegationCeiling = "acts for user:gluck@issuer.test.figaro"
	ownerHeld         = "only the owner sets it"
)

var webOwnerFixture = []struct {
	caller  string
	listed  bool
	action  string
	refused string
}{
	{caller: "gateway for gluck", listed: true, action: pickAction},
	{caller: "gateway for gluck", listed: true, action: toolsAction, refused: delegationCeiling},
	{caller: "gateway for gluck", listed: true, action: ttlAction, refused: delegationCeiling},
	{caller: "gateway for gluck", action: pickAction, refused: notTheOwnersPick},
	{caller: "gateway for gluck", action: toolsAction, refused: delegationCeiling},
	{caller: "gateway for gluck", action: ttlAction, refused: delegationCeiling},
	{caller: "gateway for gluck, who is authz.owner", action: pickAction, refused: notTheOwnersPick},
	{caller: "gluck itself", listed: true, action: toolsAction, refused: ownerHeld},
	{caller: "gluck itself", listed: true, action: ttlAction, refused: ownerHeld},
}

func TestAListedWebUserIsTheOwnerThroughTheGatewayWithinItsCeiling(t *testing.T) {
	r := nonOwnerPickRig(t, "")
	local := rigOwner(r.daemon)
	for _, row := range webOwnerFixture {
		name := row.caller + ", listed=" + map[bool]string{true: "yes", false: "no"}[row.listed] + ", " + row.action
		var listed []jkauthz.Principal
		if row.listed {
			listed = []jkauthz.Principal{gluckWeb}
		}
		owner := local
		if row.caller == "gateway for gluck, who is authz.owner" {
			owner = gluckWeb
		}
		r.daemon.Owner = owner
		r.daemon.Delegations.ActForOwnerAs(owner, listed)
		client, user := "figchat-gateway", "gluck"
		if row.caller == "gluck itself" {
			client, user = "gluck", ""
		}
		c, _, err := r.as(t, client, user)
		require.NoError(t, err, name)
		id := ariaInBox(t, r, "")

		var reply rpcReply
		switch row.action {
		case pickAction:
			reply = c.call(rpc.MethodModelsPick, rpc.ModelsPickRequest{FigaroID: id, Provider: "mock", Model: "m-2.5"})
		case toolsAction:
			reply = c.call(rpc.MethodSet, onAria(id, map[string]any{"patch": form.FromMap(map[string]json.RawMessage{"system.tools": json.RawMessage(`["bash"]`)}).AsPatch()}))
		case ttlAction:
			reply = c.call(rpc.MethodSet, onAria(id, map[string]any{"patch": plainPatch(t, map[string]string{"system.ttl": "8h"})}))
		}
		if row.refused == "" {
			require.Nil(t, reply.Error, name)
			continue
		}
		require.NotNil(t, reply.Error, name)
		require.Contains(t, reply.Error.Message, row.refused, name)
	}
}

func listedName(listed bool) string {
	if listed {
		return "gluck listed in authz.owner_principals"
	}
	return "gluck unlisted"
}

func (r onBehalfRig) asGluck(t *testing.T, listed bool) *edgeClient {
	t.Helper()
	var aliases []jkauthz.Principal
	if listed {
		aliases = []jkauthz.Principal{gluckWeb}
	}
	r.daemon.Delegations.ActForOwnerAs(rigOwner(r.daemon), aliases)
	c, _, err := r.as(t, "figchat-gateway", "gluck")
	require.NoError(t, err)
	return c
}

var interiorForkThroughTheGatewayFixture = []struct {
	listed bool
	scopes string
	ttl    string
}{
	{listed: false, scopes: `[]`, ttl: `"1h"`},
	{listed: true, scopes: `[]`, ttl: `"1h"`},
}

func TestAnInteriorForkThroughTheGatewayIsBoundByTheLiveParent(t *testing.T) {
	for _, row := range interiorForkThroughTheGatewayFixture {
		t.Run(listedName(row.listed), func(t *testing.T) {
			r := onBehalfEndpointWith(t, plainMockOutfit, "", "scoped")
			xb, ok := r.daemon.Backend.(*store.XwalBackend)
			require.True(t, ok)
			talkOn := func(n int) uint64 {
				log, err := xb.OpenFigIR(r.aria)
				require.NoError(t, err)
				var last uint64
				for i := 0; i < n; i++ {
					e, err := log.Append(arialog.Entry[message.Message]{Payload: message.Message{Role: message.RoleInput, Content: []message.Content{message.TextContent("hello")}}})
					require.NoError(t, err)
					last = e.LT
				}
				return last
			}
			cut := talkOn(3)
			xb.Store().FlushSyncs()
			_, err := r.daemon.Backend.ApplyFormPrivileged(r.aria, form.Build(form.Snapshot{}, map[string]json.RawMessage{
				"system.scopes": json.RawMessage(row.scopes), "system.ttl": json.RawMessage(row.ttl),
			}, nil))
			require.NoError(t, err)
			talkOn(3)

			c := r.asGluck(t, row.listed)
			reply := c.call(rpc.MethodFork, onAria(r.aria, map[string]any{"at_lt": cut}))
			require.Nil(t, reply.Error, "the interior fork lands, bound by the live parent")
			var fork rpc.ForkResponse
			require.NoError(t, json.Unmarshal(reply.Result, &fork))
			snap, err := r.daemon.Backend.FormState(fork.Alternative)
			require.NoError(t, err)
			scopes, _ := snap.Get("system.scopes")
			require.JSONEq(t, row.scopes, string(scopes), "the fork holds the live parent's scopes")
			ttl, _ := snap.Get("system.ttl")
			require.JSONEq(t, row.ttl, string(ttl), "the fork holds the live parent's ttl")
		})
	}
}

func requireNamesTheWebUser(t *testing.T, r onBehalfRig, msg, name string) {
	t.Helper()
	require.NotContains(t, msg, rigOwner(r.daemon).String(), "%s: a refusal shows the web client the owner's principal", name)
	if strings.Contains(msg, "acts for") {
		require.Contains(t, msg, "acts for "+gluckWeb.String(), name)
	}
}
