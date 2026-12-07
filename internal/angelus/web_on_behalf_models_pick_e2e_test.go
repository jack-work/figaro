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
	r := nonOwnerPickRig(t, "")
	r.daemon.Owner = jkauthz.Principal{Kind: jkauthz.KindUser, ID: "gluck@issuer.test.figaro"}
	return r
}

func nonOwnerPickRig(t *testing.T, boxes string) onBehalfRig {
	t.Helper()
	r := onBehalfDoorWith(t, plainMockOutfit, boxes)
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

const pickBoxes = "\n[sandbox.boxes.allows-mock]\nexec = \"/nonexistent/a.sock\"\nproviders = [\"mock\"]\n" +
	"[sandbox.boxes.allows-other]\nexec = \"/nonexistent/b.sock\"\nproviders = [\"other\"]\n" +
	"[sandbox.boxes.allows-any]\nexec = \"/nonexistent/c.sock\"\nproviders = [\"*\"]\n" +
	"[sandbox.boxes.unlisted]\nexec = \"/nonexistent/d.sock\"\n"

const notTheOwnersPick = "who is not the owner, so it may pick only a provider the aria's box lists"

var delegatedPickFixture = []struct {
	name    string
	owner   bool
	box     string
	refused string
}{
	{name: "owner, no box", owner: true},
	{name: "owner, box lists another provider", owner: true, box: "allows-other"},
	{name: "non-owner, box lists the provider", box: "allows-mock"},
	{name: "non-owner, box lists every provider", box: "allows-any"},
	{name: "non-owner, no box", refused: notTheOwnersPick},
	{name: "non-owner, box lists another provider", box: "allows-other", refused: notTheOwnersPick},
	{name: "non-owner, box lists no providers", box: "unlisted", refused: notTheOwnersPick},
}

func TestADelegatedPickIsTheOwnersOrWithinTheAriasBoxProviders(t *testing.T) {
	r := nonOwnerPickRig(t, pickBoxes)
	c, _, err := r.as(t, "figchat-gateway", "gluck")
	require.NoError(t, err)
	arias := make([]string, len(delegatedPickFixture))
	for i, row := range delegatedPickFixture {
		arias[i] = ariaInBox(t, r, row.box)
	}
	for _, owner := range []bool{false, true} {
		if owner {
			r.daemon.Owner = jkauthz.Principal{Kind: jkauthz.KindUser, ID: "gluck@issuer.test.figaro"}
		}
		for i, row := range delegatedPickFixture {
			if row.owner != owner {
				continue
			}
			reply := c.call(rpc.MethodModelsPick, rpc.ModelsPickRequest{FigaroID: arias[i], Provider: "mock", Model: "m-2.5"})
			got := deref(delegatedFormOf(t, c, arias[i]).Snapshot.Lookup(models.ModelKey))
			if row.refused == "" {
				require.Nil(t, reply.Error, row.name)
				require.Equal(t, "m-2.5", got, row.name)
				continue
			}
			require.NotNil(t, reply.Error, row.name)
			require.Contains(t, reply.Error.Message, row.refused, row.name)
			require.Equal(t, "mock-model", got, row.name)
		}
	}
}

func TestAPickOnARoleOrOtherFormIsRefused(t *testing.T) {
	r := nonOwnerPickRig(t, "")
	c, _, err := r.as(t, "figchat-gateway", "gluck")
	require.NoError(t, err)
	target, _ := json.Marshal(r.aria)
	role := form.FromMap(map[string]json.RawMessage{"target-aria": target}).AsPatch()
	seat, err := r.owner.FormCreate(r.ctx, "", nil, &role)
	require.NoError(t, err)
	plain := form.FromMap(map[string]json.RawMessage{"note": json.RawMessage(`"x"`)}).AsPatch()
	board, err := r.owner.FormCreate(r.ctx, "", nil, &plain)
	require.NoError(t, err)
	r.daemon.Owner = jkauthz.Principal{Kind: jkauthz.KindUser, ID: "gluck@issuer.test.figaro"}

	for _, id := range []string{seat.FormID, board.FormID} {
		reply := c.call(rpc.MethodModelsPick, rpc.ModelsPickRequest{FigaroID: id, Provider: "mock", Model: "m-2.5"})
		require.NotNil(t, reply.Error, id)
		require.Contains(t, reply.Error.Message, "is not an aria, and a model is picked only for an aria", id)
		require.Nil(t, delegatedFormOf(t, c, id).Snapshot.Lookup(models.ModelKey), id)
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

func TestADelegatedPickOnAReservedFormIsRefused(t *testing.T) {
	r := pickableRig(t)
	c, _, err := r.as(t, "figchat-gateway", "gluck")
	require.NoError(t, err)

	for _, id := range []string{rpc.AriasFormID, rpc.TopologyFormID, rpc.TroupeFormID} {
		reply := c.call(rpc.MethodModelsPick, rpc.ModelsPickRequest{FigaroID: id, Provider: "mock", Model: "m-2.5"})
		require.NotNil(t, reply.Error, id)
		require.Contains(t, reply.Error.Message, "acts for user:gluck@issuer.test.figaro", id)
	}
}
