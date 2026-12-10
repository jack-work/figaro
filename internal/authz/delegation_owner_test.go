package authz

import (
	"testing"

	"github.com/jack-work/jkauthz"

	"github.com/stretchr/testify/require"
)

func TestADelegatedSubjectIsNeverTheOwnerEvenWhenItsPrincipalIsTheOwners(t *testing.T) {
	ctx, err := delegationsFor(t, gluckText).Apply(gatewaySession(t), "gluck")
	require.NoError(t, err)
	sub, err := SubjectOf(ctx)
	require.NoError(t, err)
	_, delegated := DelegatedVia(sub)
	require.True(t, delegated)
	require.False(t, IsOwner(sub.Principal, sub))
	require.False(t, PassesUnpoliced(DoorWeb, sub.Principal, sub))
}

func TestActsForOwnerHoldsOnlyForADelegationOfTheOwnersPrincipal(t *testing.T) {
	ctx, err := delegationsFor(t, gluckText).Apply(gatewaySession(t), "gluck")
	require.NoError(t, err)
	delegated, err := SubjectOf(ctx)
	require.NoError(t, err)
	direct := jkauthz.Subject{Principal: delegated.Principal}
	other := jkauthz.Principal{Kind: jkauthz.KindUser, ID: "someone-else"}
	for _, row := range []struct {
		name  string
		owner jkauthz.Principal
		sub   jkauthz.Subject
		want  bool
	}{
		{"delegated, user is the owner", delegated.Principal, delegated, true},
		{"delegated, user is not the owner", other, delegated, false},
		{"delegated, no owner configured", jkauthz.Principal{}, delegated, false},
		{"direct caller who is the owner", delegated.Principal, direct, false},
	} {
		require.Equal(t, row.want, ActsForOwner(row.owner, row.sub), row.name)
	}
}
