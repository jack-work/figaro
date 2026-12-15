package authz

import (
	"context"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/jkauthz"
	"github.com/stretchr/testify/require"
)

var ownerPrincipalsConfigFixture = []struct {
	name    string
	owner   string
	listed  []string
	refused string
}{
	{name: "none listed", owner: "user:1000"},
	{name: "a user of an issuer", owner: "user:1000", listed: []string{gluckText}},
	{name: "two users", owner: "user:1000", listed: []string{gluckText, "user:ana@auth.example.org"}},
	{name: "empty string", owner: "user:1000", listed: []string{""}, refused: "is empty"},
	{name: "not a principal", owner: "user:1000", listed: []string{"gluck"}, refused: "want [node/]kind:id"},
	{name: "the owner itself", owner: "user:1000", listed: []string{"user:1000"}, refused: "is the owner itself"},
	{name: "the owner itself, when the owner is a web user", owner: gluckText, listed: []string{gluckText}, refused: "is the owner itself"},
	{name: "listed twice", owner: "user:1000", listed: []string{gluckText, gluckText}, refused: "listed twice"},
	{name: "another node's user", owner: "user:1000", listed: []string{"peer/" + gluckText}, refused: "another node"},
	{name: "a glob", owner: "user:1000", listed: []string{"user:*@auth.example.org"}, refused: "not globs"},
	{name: "a user of no issuer", owner: "user:1000", listed: []string{"user:alice"}, refused: "users of an issuer"},
	{name: "a service", owner: "user:1000", listed: []string{gatewayText}, refused: "only a user"},
	{name: "a box", owner: "user:1000", listed: []string{"sandbox:dev"}, refused: "only a user"},
}

func TestOwnerPrincipalsAreExactLocalUsersOtherThanTheOwner(t *testing.T) {
	for _, row := range ownerPrincipalsConfigFixture {
		owner, err := jkauthz.ParsePrincipal(row.owner)
		require.NoError(t, err, row.name)
		got, err := OwnerPrincipalsOf(config.AuthzConfig{OwnerPrincipals: row.listed}, owner)
		if row.refused != "" {
			require.ErrorContains(t, err, row.refused, row.name)
			continue
		}
		require.NoError(t, err, row.name)
		require.Len(t, got, len(row.listed), row.name)
	}
}

const ownerSelfPolicy = `
[roles.guest]
permissions = ["read:owner:self"]

[[bind]]
role = "guest"
principals = ["user:1000", "GLUCK", "sandbox:dev"]

[roles.gateway]
permissions = ["read:*"]

[[bind]]
role = "gateway"
principals = ["GATEWAY"]
`

type ownerCheck struct {
	isOwner, ownerCall, unpoliced, topology, picks, ownerSelf, defaultRole bool
}

var ownerCallerFixture = []struct {
	name   string
	owner  jkauthz.Principal
	listed []jkauthz.Principal
	caller string
	want   ownerCheck
}{
	{name: "local owner", owner: me, caller: "direct owner",
		want: ownerCheck{isOwner: true, ownerCall: true, unpoliced: true, topology: true, picks: true, ownerSelf: true, defaultRole: true}},
	{name: "delegated listed alias", owner: me, listed: []jkauthz.Principal{gluckP}, caller: "delegated",
		want: ownerCheck{picks: true, ownerSelf: true, defaultRole: true}},
	{name: "delegated unlisted user", owner: me, caller: "delegated"},
	{name: "delegated user, another user listed", owner: me, listed: []jkauthz.Principal{{Kind: jkauthz.KindUser, ID: "ana@auth.example.org"}}, caller: "delegated"},
	{name: "listed principal, not delegated", owner: me, listed: []jkauthz.Principal{gluckP}, caller: "direct gluck"},
	{name: "box principal", owner: me, listed: []jkauthz.Principal{gluckP}, caller: "box"},
	{name: "listed alias through a peer node's delegation", owner: me, listed: []jkauthz.Principal{gluckP}, caller: "peer delegated"},
	{name: "delegated user who is the owner principal, unlisted", owner: gluckP, caller: "delegated",
		want: ownerCheck{ownerSelf: true, defaultRole: true}},
}

func ownerFixtureCaller(t *testing.T, d *Delegations, caller string) jkauthz.Subject {
	t.Helper()
	var (
		ctx context.Context
		err error
	)
	switch caller {
	case "direct owner":
		return jkauthz.Subject{Principal: me}
	case "direct gluck":
		return jkauthz.Subject{Principal: gluckP}
	case "box":
		return jkauthz.Subject{Principal: BoxPrincipal("dev")}
	case "delegated":
		ctx, err = d.Apply(gatewaySession(t), "gluck")
	case "peer delegated":
		ctx, err = d.ApplyForPeer(gatewaySession(t), "gluck")
	default:
		t.Fatalf("unknown caller %q", caller)
	}
	require.NoError(t, err)
	s, err := SubjectOf(ctx)
	require.NoError(t, err)
	return s
}

func TestAListedUserPicksAndHoldsOwnerGrantsOnlyThroughThisDaemonsDelegation(t *testing.T) {
	for _, row := range ownerCallerFixture {
		d := delegationsFor(t, gluckText)
		d.ActForOwnerAs(row.owner, row.listed)
		s := ownerFixtureCaller(t, d, row.caller)

		facts := fakeFacts{owners: map[string]jkauthz.Principal{"aaaa0001": row.owner}}
		guestPolicies := NewPolicies(row.owner, facts)
		require.NoError(t, guestPolicies.Reload(writePolicy(t, strings.NewReplacer("GLUCK", gluckText, "GATEWAY", gatewayText).Replace(ownerSelfPolicy))))
		defaults := NewPolicies(row.owner, facts)
		require.NoError(t, defaults.Reload(""))
		guard := TopologyGuard{Owner: func() jkauthz.Principal { return row.owner }}

		got := ownerCheck{
			isOwner:     IsOwner(row.owner, s),
			ownerCall:   OwnerCall(context.Background(), row.owner, s),
			picks:       PicksAsOwner(row.owner, s),
			unpoliced:   PassesUnpoliced(EndpointWeb, row.owner, s),
			topology:    guard.isOwner(TopologyCaller{Endpoint: EndpointWeb, Subject: s}),
			ownerSelf:   guestPolicies.Allow(s, rpc.VerbRead, Aria("aaaa0001")).Allowed,
			defaultRole: defaults.HoldsRole(s),
		}
		require.Equal(t, row.want, got, row.name)
	}
}

func TestAnOwnerAliasKeepsTheWebUserBesideTheOwnerIdentity(t *testing.T) {
	d := delegationsFor(t, gluckText)
	d.ActForOwnerAs(me, []jkauthz.Principal{gluckP})
	ctx, err := d.Apply(gatewaySession(t), "gluck")
	require.NoError(t, err)
	s, err := SubjectOf(ctx)
	require.NoError(t, err)
	require.Equal(t, me, s.Principal)
	alias, ok := OwnerAliasOf(s)
	require.True(t, ok)
	require.Equal(t, gluckP, alias)
	via, ok := DelegatedVia(s)
	require.True(t, ok)
	require.Equal(t, gatewayP, via)
	require.Equal(t, rpc.Principal{Kind: rpc.PrincipalUser, ID: gluckP.ID}, PrincipalOf(ctx))
}

var delegationsForFixture = []struct {
	name    string
	listed  []string
	refused string
	alias   bool
}{
	{name: "the web user listed", listed: []string{gluckText}, alias: true},
	{name: "none listed"},
	{name: "a bad entry fails the start", listed: []string{"user:alice"}, refused: "users of an issuer"},
}

func TestTheDaemonsDelegationsCarryItsOwnerPrincipals(t *testing.T) {
	for _, row := range delegationsForFixture {
		d, err := DelegationsFor(config.AuthzConfig{
			OwnerPrincipals: row.listed,
			Delegation:      []config.DelegationConfig{{Principal: gatewayText, Users: []string{gluckText}}},
		}, me)
		if row.refused != "" {
			require.ErrorContains(t, err, row.refused, row.name)
			require.Nil(t, d, row.name)
			continue
		}
		require.NoError(t, err, row.name)
		ctx, err := d.Apply(gatewaySession(t), "gluck")
		require.NoError(t, err, row.name)
		s, err := SubjectOf(ctx)
		require.NoError(t, err, row.name)
		_, aliased := OwnerAliasOf(s)
		require.Equal(t, row.alias, aliased, row.name)
		require.Equal(t, row.alias, PicksAsOwner(me, s), row.name)
	}
}
