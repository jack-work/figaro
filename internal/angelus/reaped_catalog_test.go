package angelus_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/store"
)

func TestTheReapedCatalogOpensNoFormToNameWhatWasReaped(t *testing.T) {
	a, acli, ctx := daemonFixture(t)
	b := a.Backend.(*store.XwalBackend)
	reapNamed := func(n int) string {
		c, err := acli.Create(ctx, dress(t, "mock"), nil)
		require.NoError(t, err)
		age(t, a, c.FigaroID, 72*time.Hour, 48*time.Hour, map[string]string{"system.keepalive": "0", "mantra": fmt.Sprintf("work %d", n)})
		a.SweepLifetimesNow()
		require.True(t, reaped(t, a, c.FigaroID))
		return c.FigaroID
	}
	roots := map[string]string{}
	for n := range 12 {
		roots[reapNamed(n)] = fmt.Sprintf("work %d", n)
	}
	reapedFormItems(t, a)
	b.EvictIdle(nil, -time.Hour)
	bare := b.FormResidency().Forms
	roots[reapNamed(12)] = "work 12"

	items := reapedFormItems(t, a)
	require.Len(t, items, len(roots))
	for root, mantra := range roots {
		require.Equal(t, mantra, items[root].(map[string]any)["mantra"])
	}
	require.Less(t, b.FormResidency().Forms-bare, 6, "the catalog left the forms of reaped figaros resident")
}

func TestWhoFollowsTheReapedCatalogIsToldAndNobodyElseCostsADraw(t *testing.T) {
	a, acli, ctx := daemonFixture(t)
	told := make(chan string, 16)
	c := dialAria(t, a, rpc.ReapedFormID, func(method string, params json.RawMessage) {
		if method == rpc.MethodFormDelta {
			told <- string(params)
		}
	})
	var ok rpc.FollowResponse
	require.NoError(t, c.Call(ctx, rpc.MethodFollow, map[string]any{}, &ok))

	made, err := acli.Create(ctx, dress(t, "mock"), nil)
	require.NoError(t, err)
	age(t, a, made.FigaroID, 72*time.Hour, 48*time.Hour, map[string]string{"system.keepalive": "0"})
	a.SweepLifetimesNow()
	select {
	case got := <-told:
		require.Contains(t, got, made.FigaroID)
	case <-time.After(10 * time.Second):
		t.Fatal("a follower of @reaped was not told of what was reaped")
	}
}

func TestWhatWasRestoredBetweenThePurgesDecisionAndItsDeleteStays(t *testing.T) {
	a, acli, ctx := daemonFixture(t)
	made, err := acli.Create(ctx, dress(t, "mock"), nil)
	require.NoError(t, err)
	id := made.FigaroID
	age(t, a, id, 72*time.Hour, 48*time.Hour, map[string]string{"system.keepalive": "0"})
	a.SweepLifetimesNow()
	require.True(t, reaped(t, a, id))
	backdateReaped(t, a, id, 60*24*time.Hour)

	purge := a.PurgeAriaIf
	asked := false
	a.PurgeAriaIf = func(id string, expect []string) error {
		asked = true
		_, err := acli.ReapedRestore(ctx, rpc.ReapedRestoreRequest{FigaroID: id})
		require.NoError(t, err)
		return purge(id, expect)
	}
	a.SweepLifetimesNow()
	require.True(t, asked)
	require.True(t, ariaExists(a, id), "a restored figaro was deleted")
}
