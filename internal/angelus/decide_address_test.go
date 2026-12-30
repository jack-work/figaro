package angelus_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/decide"
)

// Where key grants are only watched, a figaro known by its label alone passed
// as the owner. This key names where a sign-in is sent, so watching is not enough.
func TestAFigaroNeverSetsWhereDecisionsAreSent(t *testing.T) {
	r := newRigWith(t, defaultPolicy)
	c, err := r.create(asOwner(), "mock")
	require.NoError(t, err)
	id := c.FigaroID
	patch := *heldPatch(t, map[string]any{decide.BaseURLKey: "https://elsewhere.example/v1"})
	set := withAria(t, id, rpc.SetRequest{Patch: patch})
	local := authz.WithEndpoint(asOwner(), authz.EndpointLocal)

	for name, call := range map[string]func() error{
		"its tool":        func() error { _, err := r.h[rpc.MethodSet](toolOf(id), set); return err },
		"its label alone": func() error { _, err := r.h[rpc.MethodSet](local, claimed(t, id, set)); return err },
		"a fork's birth": func() error {
			_, err := r.h[rpc.MethodFork](toolOf(id), withAria(t, id, rpc.ForkRequest{FigaroID: id, Patch: &patch}))
			return err
		},
	} {
		require.ErrorContains(t, call(), "owner-held", name)
		_, held := keyOn(t, r, id, decide.BaseURLKey)
		require.False(t, held, name)
	}

	_, err = r.h[rpc.MethodSet](asOwner(), set)
	require.NoError(t, err)
	_, err = r.h[rpc.MethodSet](toolOf(id), withAria(t, id, rpc.SetRequest{Patch: *heldPatch(t, map[string]any{"note": "mine"})}))
	require.NoError(t, err, "the key's presence refused another write")
	_, err = r.h[rpc.MethodFork](toolOf(id), withAria(t, id, rpc.ForkRequest{FigaroID: id}))
	require.NoError(t, err, "a fork inherits what the owner set")
}
