package angelus_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/provider"
)

func pickableRig(t *testing.T) onBehalfRig {
	t.Helper()
	r := onBehalfDoor(t)
	listModels(t, r.daemon,
		provider.ModelInfo{ID: "m-2.5", Entry: models.Entry{Context: models.Context{Default: 200_000}}},
		provider.ModelInfo{ID: "kept-out", Entry: models.Entry{Context: models.Context{Default: 200_000}, Hidden: true}},
	)
	return r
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
