package angelus_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
)

// A check writes nothing and names paths alone, so a figaro that may read the
// role may ask it about owner paths too. Applying them stays the owner's.
func TestAFigaroMayCheckWhatOnlyTheOwnerApplies(t *testing.T) {
	r := newRigConfigured(t, endpointPolicy+setterPolicy, "[sandbox.boxes.judge]\nexec = \"/judge.sock\"\n"+judgeListsAnyOutfit)
	id := managedRoleBy(t, r, asOwner())
	fanoutOutfits(t, r)
	managed := []string{form.FanoutMaxChildrenKey}
	born := func(scopes ...string) string {
		c, err := r.create(asOwner(), "mock")
		require.NoError(t, err)
		if scopes != nil {
			_, err = r.h[rpc.MethodSet](asOwner(), withAria(t, c.FigaroID, rpc.SetRequest{Patch: *heldPatch(t, map[string]any{form.ScopesKey: scopes})}))
			require.NoError(t, err)
		}
		return c.FigaroID
	}
	ask := func(ctx context.Context, outfit string, managed ...string) (rpc.FormApplyResponse, error) {
		out, err := r.h[rpc.MethodFormApply](ctx, withAria(t, id, rpc.FormApplyRequest{FigaroID: id, Outfits: []string{outfit}, Managed: managed, Check: true}))
		if err != nil {
			return rpc.FormApplyResponse{}, err
		}
		return out.(rpc.FormApplyResponse), nil
	}
	figaro := toolOf(born())

	drift, err := ask(figaro, "fanout", managed...)
	require.NoError(t, err)
	require.Equal(t, "would-apply", drift.Outcome)
	require.Equal(t, managed, drift.Set)
	raw, _ := json.Marshal(drift)
	require.NotContains(t, string(raw), "wrong", "a value reached the asker")
	_, held := keyOn(t, r, id, form.FanoutMaxChildrenKey)
	require.False(t, held, "a check wrote")

	_, err = r.h[rpc.MethodFormApply](figaro, withAria(t, id, rpc.FormApplyRequest{FigaroID: id, Outfits: []string{"fanout"}, Managed: managed, IfVersion: drift.Version, ExpectedOutfit: drift.Outfit}))
	require.ErrorContains(t, err, "owner-only")

	require.NoError(t, applyFanout(t, r, id, "fanout", managed, ""))
	equal, err := ask(figaro, "fanout", managed...)
	require.NoError(t, err)
	require.Equal(t, rpc.OutcomeUnchanged, equal.Outcome)

	_, err = ask(figaro, "fanout", "system.provider")
	require.ErrorContains(t, err, "reserved")
	_, err = ask(toolOf(born("set:aria:"+id)), "fanout", managed...)
	require.Error(t, err, "a figaro that may not read the form asked about it")
	_, err = ask(authz.WithPrincipal(context.Background(), rpc.Principal{Kind: "sandbox", ID: "judge@" + authz.BoxScope}), "fanout", managed...)
	require.True(t, err != nil && strings.Contains(err.Error(), "owner-only"), "a box asked: %v", err)
}
