package angelus_test

import (
	"encoding/json"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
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
