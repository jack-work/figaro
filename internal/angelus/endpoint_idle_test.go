package angelus_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/rpc"
)

func TestAnEndpointNobodyFollowsIsClosedAndOpensAgainWhenItIsAsked(t *testing.T) {
	a, acli, ctx := daemonFixture(t)
	var read []string
	for range 5 {
		c, err := acli.Create(ctx, dress(t, "mock"), nil)
		require.NoError(t, err)
		_ = a.Registry.Hibernate(c.FigaroID)
		read = append(read, c.FigaroID)
	}
	ask := func(id string) {
		t.Helper()
		var resp rpc.FormResponse
		require.NoError(t, dialAria(t, a, id, nil).Call(ctx, rpc.MethodForm, map[string]any{"quiet": true}, &resp))
	}
	for _, id := range read {
		ask(id)
	}
	followed := read[0]
	var ok rpc.FollowResponse
	require.NoError(t, dialAria(t, a, followed, nil).Call(ctx, rpc.MethodFollow, map[string]any{}, &ok))

	a.CloseEndpointsUnusedSince(time.Now().Add(-time.Minute))
	require.Subset(t, a.EndpointsForTest(), read, "an endpoint in use a moment ago was closed")

	a.CloseEndpointsUnusedSince(time.Now().Add(time.Minute))
	open := a.EndpointsForTest()
	require.Contains(t, open, followed, "a followed endpoint was closed")
	for _, id := range read[1:] {
		require.NotContains(t, open, id)
		ask(id)
		require.Contains(t, a.EndpointsForTest(), id)
	}
}
