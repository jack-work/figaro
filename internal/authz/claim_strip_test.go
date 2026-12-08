package authz

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/rpc"
)

const claimedAria = "a1b2c3d4e5f60718293a4b5c6d7e8f90"

// The strips delete by key, and rpc.CallerOf decodes with encoding/json's
// fold, so every spelling that folds to a caller key must go, not only the
// lowercase one.
func TestADelegatedCallersFoldedFigaroClaimIsStripped(t *testing.T) {
	ctx, err := delegationsFor(t, gluckText).Apply(gatewaySession(t), "gluck")
	require.NoError(t, err)
	for _, key := range []string{"x-internal-figaro-id", "X-Internal-Figaro-Id", "X-INTERNAL-FIGARO-ID"} {
		out := pinnedToDelegate(ctx, json.RawMessage(`{"`+key+`":"`+claimedAria+`"}`))
		require.Empty(t, rpc.CallerOf(out), "%s survived the delegate strip: %s", key, out)
		require.Equal(t, "gluck", rpc.SenderFrom(out, nil))
	}
}

func TestADelegatedCallersTwinCallerRefIsStripped(t *testing.T) {
	ctx, err := delegationsFor(t, gluckText).Apply(gatewaySession(t), "gluck")
	require.NoError(t, err)
	out := pinnedToDelegate(ctx, json.RawMessage(`{"X-Caller":{"duke":true}}`))
	ref := rpc.CallerRefOf(out)
	require.NotNil(t, ref)
	require.False(t, ref.Duke, "a twin X-Caller carried the duke flag through: %s", out)
	require.Equal(t, "gluck", ref.Label)
}

func TestABearerServicesFoldedLabelIsStripped(t *testing.T) {
	plain := gatewaySession(t)
	for _, key := range []string{"X-Caller", "X-CALLER"} {
		out := pinnedToDelegate(plain, json.RawMessage(`{"`+key+`":{"label":"gluck"}}`))
		require.Empty(t, rpc.SenderFrom(out, nil), "%s kept its label: %s", key, out)
	}
}

func TestAToolsFoldedClaimNeverOutranksThePinnedFigaro(t *testing.T) {
	const tool = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	ctx := WithToolOf(gatewaySession(t), tool)
	for _, raw := range []string{
		`{"X-Internal-Figaro-Id":"` + claimedAria + `"}`,
		`{"x-internal-figaro-id":"` + claimedAria + `","X-INTERNAL-FIGARO-ID":"` + claimedAria + `"}`,
		`{"X-Caller":{"label":"gluck"}}`,
	} {
		out := pinnedToTool(ctx, json.RawMessage(raw))
		require.Equal(t, tool, rpc.CallerOf(out), raw)
		require.Empty(t, rpc.LabelOf(out), raw)
		var fields map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(out, &fields))
		require.Len(t, fields, 1, "only the pinned key remains: %s", out)
	}
}
