package angelus_test

import (
	"encoding/json"
	"testing"

	"github.com/jack-work/jkauthz"
	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/provider"
)

func pickableRig(t *testing.T) onBehalfRig {
	t.Helper()
	return nonOwnerPickRig(t, gluckIsTheOwner)
}

func nonOwnerPickRig(t *testing.T, boxes string) onBehalfRig {
	t.Helper()
	r := onBehalfEndpointWith(t, plainMockOutfit, boxes)
	listModels(t, r.daemon,
		provider.ModelInfo{ID: "m-2.5", Entry: models.Entry{Context: models.Context{Default: 200_000}}},
		provider.ModelInfo{ID: "kept-out", Entry: models.Entry{Context: models.Context{Default: 200_000}, Hidden: true}},
	)
	return r
}

func ariaInBox(t *testing.T, r onBehalfRig, box string) string {
	t.Helper()
	made, err := r.owner.Create(r.ctx, dress(t, "mock"), nil)
	require.NoError(t, err)
	if box == "" {
		return made.FigaroID
	}
	name, _ := json.Marshal(box)
	_, err = r.daemon.Backend.ApplyFormPrivileged(made.FigaroID, form.Build(form.Snapshot{}, map[string]json.RawMessage{"system.sandbox": name}, nil))
	require.NoError(t, err)
	return made.FigaroID
}

const gluckIsTheOwner = "owner_principals = [\"user:gluck@issuer.test.figaro\"]\n"

var gluckWeb = jkauthz.Principal{Kind: jkauthz.KindUser, ID: "gluck@issuer.test.figaro"}

const pickBoxes = "\n[sandbox.boxes.allows-mock]\nexec = \"/nonexistent/a.sock\"\nproviders = [\"mock\"]\n" +
	"[sandbox.boxes.allows-other]\nexec = \"/nonexistent/b.sock\"\nproviders = [\"other\"]\n" +
	"[sandbox.boxes.allows-any]\nexec = \"/nonexistent/c.sock\"\nproviders = [\"*\"]\n" +
	"[sandbox.boxes.unlisted]\nexec = \"/nonexistent/d.sock\"\n"

const (
	notTheOwnersPick = "who is not the owner, so it may pick only a provider the aria's box lists"
	notAnAria        = "is not an aria, and a model is picked only for an aria"
	notDelegable     = "pick a listed model for an aria"
)

var delegatedPickFixture = []struct {
	name    string
	owner   bool
	target  string
	box     string
	refused string
}{
	{name: "owner, aria in no box", owner: true},
	{name: "owner, aria in a box listing another provider", owner: true, box: "allows-other"},
	{name: "non-owner, aria in a box listing the provider", box: "allows-mock"},
	{name: "non-owner, aria in a box listing every provider", box: "allows-any"},
	{name: "non-owner, aria in no box", refused: notTheOwnersPick},
	{name: "non-owner, aria in a box listing another provider", box: "allows-other", refused: notTheOwnersPick},
	{name: "non-owner, aria in a box listing no providers", box: "unlisted", refused: notTheOwnersPick},
	{name: "non-owner, aria in a box the config does not declare", box: "undeclared", refused: notTheOwnersPick},
	{name: "owner, role form", owner: true, target: "role", refused: notAnAria},
	{name: "owner, plain form", owner: true, target: "plain", refused: notAnAria},
	{name: "owner, @arias", owner: true, target: rpc.AriasFormID, refused: notDelegable},
	{name: "owner, @topology", owner: true, target: rpc.TopologyFormID, refused: notDelegable},
	{name: "owner, @troupe", owner: true, target: rpc.TroupeFormID, refused: notDelegable},
}

func pickTarget(t *testing.T, r onBehalfRig, target, box string) string {
	t.Helper()
	switch target {
	case "":
		return ariaInBox(t, r, box)
	case "role", "plain":
		patch := map[string]json.RawMessage{"note": json.RawMessage(`"x"`)}
		if target == "role" {
			patch = map[string]json.RawMessage{"target-aria": json.RawMessage(`"` + r.aria + `"`)}
		}
		p := form.FromMap(patch).AsPatch()
		made, err := r.owner.FormCreate(r.ctx, "", nil, &p)
		require.NoError(t, err)
		return made.FormID
	}
	return target
}

func modelOn(r onBehalfRig, id string) string {
	snap, err := r.daemon.Backend.FormState(id)
	if err != nil {
		return "unreadable"
	}
	return deref(snap.Lookup(models.ModelKey))
}

func TestADelegatedPickIsTheOwnersOrWithinItsBoxAndOnlyForAnAria(t *testing.T) {
	r := nonOwnerPickRig(t, pickBoxes)
	ids := make([]string, len(delegatedPickFixture))
	for i, row := range delegatedPickFixture {
		ids[i] = pickTarget(t, r, row.target, row.box)
	}
	for _, owner := range []bool{false, true} {
		if owner {
			r.daemon.Delegations.ActForOwnerAs(rigOwner(r.daemon), []jkauthz.Principal{gluckWeb})
		}
		c, _, err := r.as(t, "figchat-gateway", "gluck")
		require.NoError(t, err)
		for i, row := range delegatedPickFixture {
			if row.owner != owner {
				continue
			}
			was := modelOn(r, ids[i])
			reply := c.call(rpc.MethodModelsPick, rpc.ModelsPickRequest{FigaroID: ids[i], Provider: "mock", Model: "m-2.5"})
			if row.refused == "" {
				require.Nil(t, reply.Error, row.name)
				require.Equal(t, "m-2.5", modelOn(r, ids[i]), row.name)
				continue
			}
			require.NotNil(t, reply.Error, row.name)
			require.Contains(t, reply.Error.Message, row.refused, row.name)
			require.Equal(t, was, modelOn(r, ids[i]), row.name)
		}
	}
}

func TestADelegatedCallerPicksAListedModel(t *testing.T) {
	r := pickableRig(t)
	c, _, err := r.as(t, "figchat-gateway", "gluck")
	require.NoError(t, err)

	reply := c.call(rpc.MethodModelsPick, rpc.ModelsPickRequest{FigaroID: r.aria, Provider: "mock", Model: "m-2.5"})
	require.Nil(t, reply.Error)
	got := delegatedFormOf(t, c, r.aria).Snapshot
	require.Equal(t, "mock", deref(got.Lookup(models.ProviderKey)))
	require.Equal(t, "m-2.5", deref(got.Lookup(models.ModelKey)))
}

func TestADelegatedPickOfAHiddenOrUnlistedModelIsRefused(t *testing.T) {
	r := pickableRig(t)
	c, _, err := r.as(t, "figchat-gateway", "gluck")
	require.NoError(t, err)

	for _, bad := range []rpc.ModelsPickRequest{
		{FigaroID: r.aria, Provider: "mock", Model: "kept-out"},
		{FigaroID: r.aria, Provider: "mock", Model: "not-listed"},
		{FigaroID: r.aria, Provider: "nowhere", Model: "m-2.5"},
	} {
		reply := c.call(rpc.MethodModelsPick, bad)
		require.NotNil(t, reply.Error, "%+v", bad)
	}
	require.Equal(t, "mock-model", deref(delegatedFormOf(t, c, r.aria).Snapshot.Lookup(models.ModelKey)))
}

func TestADelegatedPickOpensNoOtherSystemWrite(t *testing.T) {
	r := pickableRig(t)
	c, _, err := r.as(t, "figchat-gateway", "gluck")
	require.NoError(t, err)

	require.Nil(t, c.call(rpc.MethodModelsPick, rpc.ModelsPickRequest{FigaroID: r.aria, Provider: "mock", Model: "m-2.5"}).Error)
	for _, kv := range []map[string]string{{models.ModelKey: "m-2.5"}, {models.ProviderKey: "mock"}, {"system.ttl": "1s"}} {
		reply := c.call(rpc.MethodSet, onAria(r.aria, map[string]any{"patch": plainPatch(t, kv)}))
		require.NotNil(t, reply.Error, "%v", kv)
		require.Contains(t, reply.Error.Message, "acts for user:gluck@issuer.test.figaro", "%v", kv)
	}
	require.Nil(t, delegatedFormOf(t, c, r.aria).Snapshot.Lookup("system.ttl"))
}
