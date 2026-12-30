package angelus_test

import (
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/peer"
	"github.com/jack-work/figaro/internal/peer/peertest"
	"github.com/jack-work/jkrpc"
)

func newNodeWithASilentPeer(t *testing.T) (*fedNode, string) {
	t.Helper()
	pki := peertest.NewPKI(t, "fed")
	a := openFedNode(t, peertest.NewIssuer(t))
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { silent.Close() })
	const away = "cccb44ac-420c-4d2f-b39a-78ab25c426bf"
	a.serve(pki)
	a.pendingPeers = append(a.pendingPeers, func() config.Peer { return pki.Peer(a.id, away, silent.Addr().String()) })
	a.a.PeerVersions = &peer.Versions{}
	a.start()
	return a, away
}

// A listing of this node's own rows never waits for a peer and names the peers
// left to ask. A peer that says nothing costs the first caller the dial
// timeout and the next ones nothing.
func TestAListingOfOnesOwnRowsNeverWaitsForAPeer(t *testing.T) {
	a, away := newNodeWithASilentPeer(t)
	id := a.mint()
	c, ctx := a.as("probe"), callCtx(t)
	quick := func(what string, f func()) {
		t.Helper()
		start := time.Now()
		f()
		require.Less(t, time.Since(start), time.Second, what)
	}

	quick("own rows", func() {
		own, err := c.ListWith(ctx, rpc.ListRequest{Own: true})
		require.NoError(t, err)
		require.Equal(t, []string{away}, own.Peers)
		require.Empty(t, own.Unreachable)
		require.Len(t, own.Figaros, 1)
		require.Equal(t, id, own.Figaros[0].ID)
	})

	theirs := func() {
		resp, err := c.ListWith(ctx, rpc.ListRequest{Node: away})
		require.NoError(t, err)
		require.Empty(t, resp.Figaros)
		require.Len(t, resp.Unreachable, 1)
		require.Equal(t, away, resp.Unreachable[0].Node)
	}
	start := time.Now()
	theirs()
	require.Less(t, time.Since(start), 5*time.Second)
	quick("a peer known to be silent", theirs)
	quick("a whole listing with a peer known to be silent", func() {
		resp, err := c.List(ctx)
		require.NoError(t, err)
		require.Len(t, resp.Figaros, 1)
		require.Len(t, resp.Unreachable, 1)
	})
	quick("an aria on a peer known to be silent", func() {
		_, err := c.Form(ctx, away+"/0123456789abcdef0123456789abcdef")
		var answered *jkrpc.Error
		require.ErrorAs(t, err, &answered)
		require.Equal(t, rpc.ErrCodeUnavailable, answered.Code)
		require.Contains(t, string(answered.Data), `"retry_after_ms":`)
	})

	_, err := c.ListWith(ctx, rpc.ListRequest{Node: "ffffffff"})
	require.ErrorContains(t, err, "no peer ffffffff")
}
