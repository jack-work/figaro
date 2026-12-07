package angelus_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
)

func requireAppliedReplaces(t *testing.T, set rpc.SetResponse, key, old, now string) {
	t.Helper()
	require.Equal(t, rpc.OutcomeApplied, set.Outcome)
	ent, ok := set.Applied.Entry(key)
	require.True(t, ok, "applied patch lacks %s", key)
	require.Equal(t, old, string(ent.Old))
	require.Equal(t, now, string(ent.New))
}

func TestAHubSetAnswersWithThePatchThatLanded(t *testing.T) {
	a, acli, ctx := daemonFixture(t)
	created, err := acli.FormCreate(ctx, "", nil, rawPatch(map[string]string{"status.phase": `"canary"`}))
	require.NoError(t, err)
	client := dialAria(t, a, created.FormID, nil)
	callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	var set rpc.SetResponse
	require.NoError(t, client.Call(callCtx, rpc.MethodSet, rpc.SetRequest{
		Patch: *rawPatch(map[string]string{"status.phase": `"live"`}),
	}, &set))
	requireAppliedReplaces(t, set, "status.phase", `"canary"`, `"live"`)
}

func TestAnAriaSetAnswersWithThePatchThatLanded(t *testing.T) {
	a, acli, ctx := daemonFixture(t)
	created, err := acli.Create(ctx, dress(t, "mock"), nil)
	require.NoError(t, err)
	client := dialAria(t, a, created.FigaroID, nil)
	callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	var set rpc.SetResponse
	require.NoError(t, client.Call(callCtx, rpc.MethodSet, rpc.SetRequest{Patch: *rawPatch(map[string]string{"status.phase": `"canary"`})}, &set))
	require.NoError(t, client.Call(callCtx, rpc.MethodSet, rpc.SetRequest{Patch: *rawPatch(map[string]string{"status.phase": `"live"`})}, &set))
	requireAppliedReplaces(t, set, "status.phase", `"canary"`, `"live"`)
}

func TestAWriteOnlyGranteeIsNotAnsweredWithTheValuesItsSetDisplaced(t *testing.T) {
	r := newLineageRig(t, "")
	c := r.dial(t)
	r.ownerSets(t, r.child, map[string]any{"notes": map[string]any{"secret": "s3cr3t-note", "other": "x"}})
	r.ownerSets(t, r.child, map[string]any{form.ScopesKey: []string{"write:aria:self#notes.**", "delete:aria:self#notes.**"}})

	var probe rpc.FormResponse
	require.Error(t, c.Call(context.Background(), rpc.MethodForm, claimed(t, r.child, withAria(t, r.child, rpc.FormRequest{})), &probe),
		"the grantee must not read the form, or this test proves nothing")

	var set rpc.SetResponse
	require.NoError(t, c.Call(context.Background(), rpc.MethodSet, claimed(t, r.child, withAria(t, r.child, rpc.SetRequest{Patch: *heldPatch(t, map[string]any{"notes": map[string]any{}})})), &set))
	require.Equal(t, rpc.OutcomeApplied, set.Outcome)
	raw, err := json.Marshal(set)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "s3cr3t", "a set answered a caller that may not read the form with the values it displaced")
	require.True(t, set.Applied.IsIdentity(), "applied: %s", raw)
	require.NotEmpty(t, append(set.Set, set.Remove...), "the key lists still say what landed")
}
