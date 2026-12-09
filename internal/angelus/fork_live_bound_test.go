package angelus_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/store"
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

func TestAGuestsInteriorForkTakesTheChildPolicyAsOneValue(t *testing.T) {
	r, parent, _ := preBoxCut(t)
	ownerSetsHeld(t, r, parent, map[string]any{form.ChildPolicyKey: map[string]any{"system.scopes": []string{"read:*"}}})
	cut := talk(t, r, parent, 3)
	r.backend.Store().FlushSyncs()
	narrowAfterTheCut(t, r, parent, map[string]any{form.ChildPolicyKey: map[string]any{"system.scopes": []string{"send:*"}}})
	child, err := interiorFork(t, r, as("user", "guest"), parent, cut)
	require.NoError(t, err)
	snap, err := r.backend.FormState(child)
	require.NoError(t, err)
	policy, _, err := form.ChildPolicy(snap)
	require.NoError(t, err, "the child's policy names each key once")
	require.JSONEq(t, `["send:*"]`, string(policy["system.scopes"]), "the guest's fork carries the parent's present policy")
}

func TestAGuestsInteriorForkKeepsACutScopeTheLiveScopesCover(t *testing.T) {
	r, parent, _ := preBoxCut(t)
	ownerSetsHeld(t, r, parent, map[string]any{form.ScopesKey: []string{"read:aria:" + parent, "fork:aria:" + parent}})
	cut := talk(t, r, parent, 3)
	r.backend.Store().FlushSyncs()
	narrowAfterTheCut(t, r, parent, map[string]any{form.ScopesKey: []string{"read:*", "fork:*"}})
	child, err := interiorFork(t, r, as("user", "guest"), parent, cut)
	require.NoError(t, err)
	raw, _ := keyOn(t, r, child, form.ScopesKey)
	var got []string
	require.NoError(t, json.Unmarshal(raw, &got))
	require.ElementsMatch(t, []string{"read:aria:" + parent, "fork:aria:" + parent}, got, "a cut scope the parent's present scopes cover survives")
}

func TestAGuestsForkOfARetiredFigaroIsBornUnretired(t *testing.T) {
	r, parent, _ := preBoxCut(t)
	ownerSetsHeld(t, r, parent, map[string]any{store.SystemRetiredKey: store.RetiredManual})
	out, err := r.call(as("user", "guest"), rpc.MethodFork, rpc.ForkRequest{FigaroID: parent})
	require.NoError(t, err)
	snap, err := r.backend.FormState(out.(rpc.ForkResponse).Alternative)
	require.NoError(t, err)
	require.False(t, store.RetiredIn(snap), "retirement is the parent's lifecycle, not authority: a fork carries its work on")
}

func stateAtBirth(t *testing.T, r grantRig, child string) form.Snapshot {
	t.Helper()
	ps, err := r.backend.FormPatchesBetween(child, 0, ^uint64(0))
	require.NoError(t, err)
	for _, vp := range ps {
		if _, ok := vp.Patch.Entry(form.ForkedFromKey); ok {
			snap, err := r.backend.FormStateAt(child, vp.Version)
			require.NoError(t, err)
			return snap
		}
	}
	t.Fatalf("no birth record on %s", child)
	return form.Snapshot{}
}

func TestAGuestsForkIsBoundInItsBirthRecordSoACrashCannotLeaveItWide(t *testing.T) {
	r, parent, cut := preBoxCut(t)
	narrowAfterTheCut(t, r, parent, map[string]any{"system.grants.outfits": []string{"mock"}, store.SystemTTLKey: "10m"})
	child, err := interiorFork(t, r, as("user", "guest"), parent, cut)
	require.NoError(t, err)
	born := stateAtBirth(t, r, child)
	outfits, _ := born.Get("system.grants.outfits")
	require.JSONEq(t, `["mock"]`, string(outfits), "the bound is in the birth record: a crash right after birth leaves no wider fork")
	ttl, _ := born.Get(store.SystemTTLKey)
	require.JSONEq(t, `"10m"`, string(ttl), "the holder's lifetime is in the birth record")
}
