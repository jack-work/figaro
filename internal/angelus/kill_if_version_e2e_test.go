package angelus_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/angelus"
	"github.com/jack-work/figaro/internal/peer/peertest"
	"github.com/jack-work/jkrpc"
)

// runsBeforeConditionalKills makes the node answer as a figaro from before
// kill.if_version does: its hello does not report it, and its kill drops the
// field it does not know.
func (n *fedNode) runsBeforeConditionalKills() {
	hello, kill := n.hs.Map[rpc.MethodHello], n.hs.Map[rpc.MethodKill]
	n.hs.Map[rpc.MethodHello] = func(ctx context.Context, params json.RawMessage) (any, error) {
		out, err := hello(ctx, params)
		if resp, ok := out.(rpc.HelloResponse); ok {
			resp.Capabilities = slices.DeleteFunc(slices.Clone(resp.Capabilities), func(c rpc.Capability) bool { return c == rpc.CapKillIfVer })
			out = resp
		}
		return out, err
	}
	n.hs.Map[rpc.MethodKill] = jkrpc.HandlerFunc(func(ctx context.Context, params json.RawMessage) (any, error) {
		n.kills.Add(1)
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(params, &fields); err != nil {
			return nil, err
		}
		delete(fields, "if_version")
		params, err := json.Marshal(fields)
		if err != nil {
			return nil, err
		}
		return kill(ctx, params)
	})
}

func TestAKillAtAVersionIsNotHandedToANodeThatWouldIgnoreTheVersion(t *testing.T) {
	const stale = 1 << 40
	for _, tc := range []struct {
		name       string
		older      bool
		movedFirst bool
		ifVersion  uint64
		wantErr    string
	}{
		{name: "the owner runs an older figaro", older: true, ifVersion: stale, wantErr: "runs an older figaro"},
		{name: "the owner runs an older figaro and is found after a Moved", older: true, movedFirst: true, ifVersion: stale, wantErr: "runs an older figaro"},
		{name: "the owner knows the field and judges it", ifVersion: stale, wantErr: "at version"},
		{name: "a kill without a version goes to an older owner", older: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pki, is := peertest.NewPKI(t, "fed"), peertest.NewIssuer(t)
			entry, owner, old := openFedNode(t, is), openFedNode(t, is), openFedNode(t, is)
			owner.older = tc.older
			entry.serve(pki, owner, old)
			owner.serve(pki, entry, old)
			old.serve(pki, entry, owner)
			for _, n := range []*fedNode{entry, owner, old} {
				n.start()
			}
			ctx := callCtx(t)
			var id string
			if tc.movedFirst {
				id = old.mint()
				_, err := old.as("probe").Move(ctx, id, owner.id)
				require.NoError(t, err)
				require.Eventually(t, func() bool {
					node, known := entry.hs.OwnerForTest(id)
					return known && node == owner.id
				}, 10*time.Second, 10*time.Millisecond, "the move was never announced")
				entry.hs.LearnForTest(id, old.id)
			} else {
				id = owner.mint()
			}
			_, err := entry.as("probe").Kill(ctx, rpc.KillRequest{FigaroID: id, Now: true, IfVersion: tc.ifVersion})
			_, stands := owner.a.Backend.Node(id)
			if tc.wantErr == "" {
				require.NoError(t, err)
				require.False(t, stands)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
			require.True(t, stands, "the kill at a stale version removed %s", id)
			require.Zero(t, owner.kills.Load(), "the older node saw the kill")
		})
	}
}

// A version this node cannot read is still a version somebody asked for. An
// older node would drop the field and remove at any.
func TestAKillWhoseVersionCannotBeReadCountsAsOneAtAVersion(t *testing.T) {
	for params, want := range map[string]bool{
		`{"figaro_id":"a","now":true}`:                    false,
		`{"figaro_id":"a","now":true,"if_version":0}`:     false,
		`{"figaro_id":"a","now":true,"if_version":7}`:     true,
		`{"figaro_id":"a","now":true,"if_version":"7"}`:   true,
		`{"figaro_id":"a","now":true,"if_version":-1}`:    true,
		`{"figaro_id":"a","now":true,"if_version":[7,8]}`: true,
	} {
		if got := angelus.KillsAtAVersionForTest(rpc.MethodKill, params); got != want {
			t.Errorf("%s counts as a kill at a version: %v, want %v", params, got, want)
		}
	}
	if angelus.KillsAtAVersionForTest(rpc.MethodSet, `{"if_version":7}`) {
		t.Error("a set at a version counts as a kill")
	}
}
