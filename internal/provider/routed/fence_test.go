package routed

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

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
