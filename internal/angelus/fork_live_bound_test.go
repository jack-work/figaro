package angelus_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/arialog"
)

func talk(t *testing.T, r grantRig, id string, n int) uint64 {
	t.Helper()
	log, err := r.backend.OpenFigIR(id)
	require.NoError(t, err)
	var last uint64
	for i := 0; i < n; i++ {
		e, err := log.Append(arialog.Entry[message.Message]{Payload: message.Message{Role: message.RoleInput, Content: []message.Content{message.TextContent("hello")}}})
		require.NoError(t, err)
		last = e.LT
	}
	return last
}

func preBoxCut(t *testing.T) (r grantRig, parent string, cut uint64) {
	t.Helper()
	r = newRigWith(t, lifetimeLentPolicy)
	root, err := r.create(asOwner(), "mock")
	require.NoError(t, err)
	parent = root.FigaroID
	ownerSetsHeld(t, r, parent, map[string]any{"system.grants.outfits": []string{"mock", "lasting"}})
	cut = talk(t, r, parent, 3)
	r.backend.Store().FlushSyncs()
	return r, parent, cut
}

func narrowAfterTheCut(t *testing.T, r grantRig, parent string, set map[string]any) {
	t.Helper()
	ownerSetsHeld(t, r, parent, set)
	talk(t, r, parent, 3)
}

var boxedSince = map[string]any{"system.sandbox": "judge", "system.grants.outfits": []string{"mock"}}

func interiorFork(t *testing.T, r grantRig, ctx context.Context, parent string, cut uint64) (string, error) {
	t.Helper()
	out, err := r.call(ctx, rpc.MethodFork, rpc.ForkRequest{FigaroID: parent, AtLT: cut})
	if err != nil {
		return "", err
	}
	return out.(rpc.ForkResponse).Alternative, nil
}

func TestAGuestsInteriorForkAtACutBeforeTheOwnerBoxedItIsBoxed(t *testing.T) {
	r, parent, cut := preBoxCut(t)
	narrowAfterTheCut(t, r, parent, boxedSince)
	child, err := interiorFork(t, r, as("user", "guest"), parent, cut)
	if err != nil {
		require.Contains(t, err.Error(), "judge", "a refusal must be the box's")
		return
	}
	require.Equal(t, "judge", r.sandboxOf(t, child), "a box applied since the cut binds a guest's new fork")
}

func TestAGuestsInteriorForkAtACutBeforeTheOwnerRemovedAnOutfitGrantLacksIt(t *testing.T) {
	r, parent, cut := preBoxCut(t)
	narrowAfterTheCut(t, r, parent, map[string]any{"system.grants.outfits": []string{"mock"}})
	child, err := interiorFork(t, r, as("user", "guest"), parent, cut)
	require.NoError(t, err)
	outfits, _ := keyOn(t, r, child, "system.grants.outfits")
	require.JSONEq(t, `["mock"]`, string(outfits), "the guest's fork holds no outfit grant the owner removed since the cut")
}

func TestTheOwnersInteriorForkAtTheSameCutKeepsItAsItStood(t *testing.T) {
	r, parent, cut := preBoxCut(t)
	narrowAfterTheCut(t, r, parent, boxedSince)
	child, err := interiorFork(t, r, asOwner(), parent, cut)
	require.NoError(t, err)
	require.NotEqual(t, "judge", r.sandboxOf(t, child), "the owner forks as it likes: the cut's sandbox")
	outfits, _ := keyOn(t, r, child, "system.grants.outfits")
	require.JSONEq(t, `["mock","lasting"]`, string(outfits), "the owner's fork keeps the cut's outfit grants")
}
