package routed

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAnOutOfOrderResolveNeverFailsRouting(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	resolver := ownerResolver{resolve: func() (string, error) {
		switch calls.Add(1) {
		case 1:
			return "older", nil
		case 2:
			close(entered)
			<-release
			return "older", nil
		}
		return "newer", nil
	}}
	p := nativeOwnerFixture(t, resolver, func(int32) (int, string) { return 200, `{"models":[{"slug":"future"}]}` })
	_, err := p.owner.Resolve()
	require.NoError(t, err)
	held := make(chan error, 1)
	go func() { _, err := p.route(context.Background(), "future"); held <- err }()
	<-entered
	_, err = p.route(context.Background(), "future")
	require.NoError(t, err)
	close(release)
	require.NoError(t, <-held, "a Resolve that completes after a newer one must not fail the turn")
}

func TestInvalidateWithdrawsRowsEvenWhenTheTokenDoesNotChange(t *testing.T) {
	p := nativeOwnerFixture(t, staticToken("same"), func(int32) (int, string) { return 200, `{"models":[{"slug":"future"}]}` })
	_, err := p.Models(context.Background())
	require.NoError(t, err)
	_, found := p.lookup("future")
	require.True(t, found)
	require.NoError(t, p.resolver.Invalidate("same"))
	_, found = p.lookup("future")
	require.False(t, found, "an invalidated credential's rows survived")
}
