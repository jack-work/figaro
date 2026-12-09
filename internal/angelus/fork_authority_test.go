package angelus_test

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/figaro/wire"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
)

type syncGate struct {
	mu     sync.Mutex
	aria   string
	closed chan struct{}
}

func (g *syncGate) hold(aria string) {
	g.mu.Lock()
	held, wait := g.aria == aria, g.closed
	g.mu.Unlock()
	if held {
		<-wait
	}
}

func (g *syncGate) close(aria string) func() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.aria, g.closed = aria, make(chan struct{})
	open := g.closed
	return func() { close(open) }
}

func ownerSetsHeld(t *testing.T, r grantRig, id string, kv map[string]any) {
	t.Helper()
	_, err := r.h[rpc.MethodSet](asOwner(), withAria(t, id, rpc.SetRequest{Patch: *heldPatch(t, kv)}))
	require.NoError(t, err)
}

func narrowedRig(t *testing.T, boxed bool) (r grantRig, parent string) {
	t.Helper()
	gate := &syncGate{}
	r = newRigStoring(t, lifetimeLentPolicy, "", func(string, provider.Knobs) (provider.Provider, error) {
		return &mockProviderForIntegration{}, nil
	}, []store.BackendOption{store.DelayingSyncs(gate.hold)})
	require.NoError(t, wire.Install(r.backend.Store(), t.TempDir(), wire.Capabilities{Trunks: true}))
	root, err := r.create(asOwner(), "mock")
	require.NoError(t, err)
	parent = root.FigaroID
	ownerSetsHeld(t, r, parent, map[string]any{store.SystemTTLKey: "1h", "system.scopes": []string{"*:*"}, "system.grants.outfits": []string{"*"}})
	r.backend.Store().FlushSyncs()
	t.Cleanup(gate.close(parent))
	narrowing := map[string]any{store.SystemTTLKey: "10m", "system.scopes": []string{"read:*", "fork:*", "send:*"}, "system.grants.outfits": []string{}}
	if boxed {
		narrowing["system.sandbox"] = "judge"
	}
	ownerSetsHeld(t, r, parent, narrowing)
	return r, parent
}

func TestAGuestCannotForkAHostCopyOfAFigaroItsOwnerJustBoxed(t *testing.T) {
	r, parent := narrowedRig(t, true)
	_, err := r.call(as("user", "guest"), rpc.MethodFork, rpc.ForkRequest{FigaroID: parent})
	require.Error(t, err, "the guest holds no use on the box its owner just moved the figaro into")
}

func TestAGuestsForkRightAfterTheOwnerNarrowsIsBornNarrow(t *testing.T) {
	r, parent := narrowedRig(t, false)
	out, err := r.call(as("user", "guest"), rpc.MethodFork, rpc.ForkRequest{FigaroID: parent})
	require.NoError(t, err)
	child := out.(rpc.ForkResponse).Alternative

	ttl, _ := keyOn(t, r, child, store.SystemTTLKey)
	require.JSONEq(t, `"10m"`, string(ttl), "the child keeps the parent's acked ttl")
	outfits, _ := keyOn(t, r, child, "system.grants.outfits")
	require.JSONEq(t, `[]`, string(outfits), "the child keeps the parent's acked outfit grants")
	scopes, _ := keyOn(t, r, child, "system.scopes")
	require.JSONEq(t, `["read:*","fork:*","send:*"]`, string(scopes), "the child's own scopes are the parent's acked narrowing")
	eff, _, _ := r.a.Policies.Effective(child)
	effParent, _, _ := r.a.Policies.Effective(parent)
	require.Equal(t, effParent.String(), eff.String(), "the child's effective scopes are the parent's")
}

func TestTheOwnersForkAskedAtExactlyTheTailAfterANarrowingIsBornNarrow(t *testing.T) {
	gate := &syncGate{}
	r := newRigStoring(t, lifetimeLentPolicy, "", func(string, provider.Knobs) (provider.Provider, error) {
		return &mockProviderForIntegration{}, nil
	}, []store.BackendOption{store.DelayingSyncs(gate.hold)})
	require.NoError(t, wire.Install(r.backend.Store(), t.TempDir(), wire.Capabilities{Trunks: true}))
	root, err := r.create(asOwner(), "mock")
	require.NoError(t, err)
	parent := root.FigaroID
	ownerSetsHeld(t, r, parent, map[string]any{store.SystemTTLKey: "1h", "system.scopes": []string{"*:*"}, "system.grants.outfits": []string{"*"}})
	tail := talk(t, r, parent, 3)
	r.backend.Store().FlushSyncs()
	t.Cleanup(gate.close(parent))
	ownerSetsHeld(t, r, parent, map[string]any{"system.sandbox": "judge", store.SystemTTLKey: "10m", "system.grants.outfits": []string{}})

	out, err := r.call(asOwner(), rpc.MethodFork, rpc.ForkRequest{FigaroID: parent, AtLT: tail})
	require.NoError(t, err)
	child := out.(rpc.ForkResponse).Alternative
	require.Equal(t, "judge", r.sandboxOf(t, child), "a fork asked at the tail is a head fork and takes the parent's acked box")
	ttl, _ := keyOn(t, r, child, store.SystemTTLKey)
	require.JSONEq(t, `"10m"`, string(ttl))
}
