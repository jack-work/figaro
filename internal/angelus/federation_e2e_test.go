package angelus_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"text/template"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/api/transport"
	"github.com/jack-work/figaro/internal/angelus"
	"github.com/jack-work/figaro/internal/apikey"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/peer"
	"github.com/jack-work/figaro/internal/peer/peertest"
	"github.com/jack-work/figaro/internal/provider"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/sdk"
)

// fedNode is one daemon of a two-node federation on loopback: its own
// store, a peercred unix endpoint for its owner, a TLS node endpoint, and endpoints
// that admit a caller by bearer the way the web endpoint does.
type fedNode struct {
	t      *testing.T
	a      *angelus.Angelus
	id     string
	dir    string
	owner  *sdk.Angelus
	bearer *authz.Issuers

	delegations *authz.Delegations
	keys        *authz.APIKeys
	keysAt      atomic.Int32
	admits      sync.Map
	issuer      *peertest.Issuer
	ctx         context.Context
	stop        context.CancelFunc
	endpointLn  net.Listener
	tlsCfg      *tls.Config
	members     *peer.Static
	hs          *angelus.Handlers

	pendingPeers []func() config.Peer
	alsoOwners   []string
	prov         provider.Provider
	older        bool
	kills        atomic.Int32
}

const fedPolicy = `
[roles.owner]
permissions = ["*:*"]

[[bind]]
role = "owner"
principals = [%q, "user:probe@issuer.test.figaro"%s]

[roles.reader]
permissions = ["read:*"]

[[bind]]
role = "reader"
principals = ["user:reader@issuer.test.figaro"]

[roles.self]
permissions = ["*:owner:self"]

[[bind]]
role = "self"
principals = ["user:stranger@issuer.test.figaro"]

[roles.gateway]
permissions = ["read:*", "listen:*", "send:*", "fork:*", "use:sandbox:local"]

[[bind]]
role = "gateway"
principals = ["service:gateway@issuer.test.figaro"]

[roles.decider]
permissions = ["decide:outfit:mock"]

[[bind]]
role = "decider"
principals = ["user:decider@issuer.test.figaro"]
`

func extraPrincipals(ps []string) string {
	out := ""
	for _, p := range ps {
		out += fmt.Sprintf(", %q", p)
	}
	return out
}

func newFedPair(t *testing.T) (*fedNode, *fedNode) {
	t.Helper()
	pki := peertest.NewPKI(t, "fed")
	is := peertest.NewIssuer(t)
	a, b := openFedNode(t, is, "user:intruder@issuer.test.figaro"), openFedNode(t, is)
	a.serve(pki, b)
	b.serve(pki, a)
	a.start()
	b.start()
	return a, b
}

func openFedNode(t *testing.T, is *peertest.Issuer, alsoOwners ...string) *fedNode {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "fed")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	require.NoError(t, os.MkdirAll(dir+"/outfits", 0o700))
	require.NoError(t, os.WriteFile(dir+"/outfits/mock.toml", []byte("[system]\nprovider = \"mock\"\nmodel = \"mock-model\"\n"), 0o600))
	require.NoError(t, os.WriteFile(dir+"/config.toml", []byte("default_outfit = \"mock\"\n[authz]\npolicy = \"policy.toml\"\n"), 0o600))
	backend, err := store.NewXwalBackend(dir+"/arias", 0)
	require.NoError(t, err)
	return &fedNode{t: t, dir: dir, id: backend.NodeID(), issuer: is, alsoOwners: alsoOwners,
		a: angelus.New(angelus.Config{RuntimeDir: testRuntimeDir(t, dir), Backend: backend})}
}

func (n *fedNode) serve(pki *peertest.PKI, others ...*fedNode) {
	t := n.t
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	n.endpointLn = ln
	n.tlsCfg, err = peer.ServerTLS(pki.Endpoint(n.id, ""), nil)
	require.NoError(t, err)
	for _, other := range others {
		n.pendingPeers = append(n.pendingPeers, func() config.Peer { return pki.Peer(n.id, other.id, other.endpointLn.Addr().String()) })
	}
}

func (n *fedNode) start() {
	t := n.t
	var peers []config.Peer
	for _, p := range n.pendingPeers {
		peers = append(peers, p())
	}
	members, err := peer.NewStatic(0, peers, nil)
	require.NoError(t, err)
	n.members = members
	n.a.Peers = members

	loaded, err := config.Load(n.dir)
	require.NoError(t, err)
	pc, err := authz.NewPeercred(uint32(os.Getuid()), loaded.Config.Authz.Peercred)
	require.NoError(t, err)
	n.a.Peercred = pc
	require.NoError(t, os.WriteFile(n.dir+"/policy.toml", []byte(fmt.Sprintf(fedPolicy, pc.Self().String(), extraPrincipals(n.alsoOwners))), 0o600))
	n.a.Policies = authz.NewPolicies(pc.Self(), angelus.StoreFacts(n.a.Backend))
	require.NoError(t, n.a.Policies.Reload(loaded.PolicyPath()))
	issuerCfg := n.issuer.Config("probe", "intruder", "reader", "stranger", "decider")
	issuerCfg[0].Clients["gateway"] = "service"
	issuerCfg[0].Clients["other-gateway"] = "service"
	n.bearer, err = authz.NewIssuers(issuerCfg, nil, nil)
	require.NoError(t, err)
	n.delegations, err = authz.NewDelegations([]config.DelegationConfig{{
		Principal: "service:gateway@issuer.test.figaro",
		Users:     []string{"user:probe@issuer.test.figaro", "user:reader@issuer.test.figaro"},
	}})
	require.NoError(t, err)
	n.keys, err = authz.NewAPIKeys("fed", n.id, nil, nil)
	require.NoError(t, err)

	n.ctx, n.stop = context.WithCancel(context.Background())
	t.Cleanup(n.stop)
	n.hs = angelus.NewHandlers(angelus.ServerConfig{
		Angelus: n.a,
		Config:  loaded,
		ProviderFactory: func(name string, _ provider.Knobs) (provider.Provider, error) {
			if n.prov != nil {
				return n.prov, nil
			}
			return &mockProviderForIntegration{}, nil
		},
		Ctx:           n.ctx,
		FormTemplates: template.New("t"),
	})
	if n.older {
		n.runsBeforeConditionalKills()
	}
	n.a.Handlers = n.hs.Map
	go n.a.Run(n.ctx)
	t.Cleanup(func() { n.a.Shutdown(0) })
	waitForAngelus(t, n.a.SocketPath)

	bearers := authz.Bearers{Issuers: n.bearer, Keys: n.keys}
	endpoint := &peer.Endpoint{Members: members, Delegate: n.delegations.Apply, Verify: func(ctx context.Context, token string) (context.Context, error) {
		if apikey.Is(token) {
			n.keysAt.Add(1)
		}
		seen, _ := n.admits.LoadOrStore(token, new(atomic.Int32))
		seen.(*atomic.Int32).Add(1)
		return bearers.Verify(ctx, token)
	}}
	go n.a.Serve(n.ctx, tls.NewListener(n.endpointLn, n.tlsCfg), authz.EndpointNode, endpoint.Admit)

	n.owner, err = sdk.DialAngelus(transport.UnixEndpoint(n.a.SocketPath))
	require.NoError(t, err)
	t.Cleanup(func() { n.owner.Close() })
}

// callerEndpoint is a unix endpoint admitting every connection as the holder of token.
func (n *fedNode) callerEndpoint(token string) transport.Endpoint {
	t := n.t
	path := filepath.Join(n.dir, fmt.Sprintf("caller-%d.sock", time.Now().UnixNano()))
	ln, err := net.Listen("unix", path)
	require.NoError(t, err)
	go n.a.Serve(n.ctx, ln, authz.EndpointLocal, func(ctx context.Context, _ net.Conn) (context.Context, error) {
		s, err := n.bearer.Open(ctx, token)
		if err != nil {
			return nil, err
		}
		return authz.WithSession(ctx, s), nil
	})
	return transport.UnixEndpoint(path)
}

// keyEndpoint is a unix endpoint admitting every connection by an api key, the way
// a bearer web endpoint does.
func (n *fedNode) keyEndpoint(wire string) transport.Endpoint {
	t := n.t
	path := filepath.Join(n.dir, fmt.Sprintf("key-%d.sock", time.Now().UnixNano()))
	ln, err := net.Listen("unix", path)
	require.NoError(t, err)
	go n.a.Serve(n.ctx, ln, authz.EndpointLocal, func(ctx context.Context, _ net.Conn) (context.Context, error) {
		return n.keys.Admit(ctx, wire)
	})
	return transport.UnixEndpoint(path)
}

// delegateEndpoint is a unix endpoint admitting every connection as the service
// holding token acting for user, the way the bearer web endpoint does.
func (n *fedNode) delegateEndpoint(client, user string) transport.Endpoint {
	t := n.t
	path := filepath.Join(n.dir, fmt.Sprintf("delegate-%d.sock", time.Now().UnixNano()))
	ln, err := net.Listen("unix", path)
	require.NoError(t, err)
	token := n.issuer.Mint(client, time.Hour)
	go n.a.Serve(n.ctx, ln, authz.EndpointLocal, func(ctx context.Context, _ net.Conn) (context.Context, error) {
		s, err := n.bearer.Open(ctx, token)
		if err != nil {
			return nil, err
		}
		return n.delegations.Apply(authz.WithSession(ctx, s), user)
	})
	return transport.UnixEndpoint(path)
}

func (n *fedNode) as(client string) *sdk.Angelus {
	c, _ := n.asHolding(client)
	return c
}

func (n *fedNode) asHolding(client string) (*sdk.Angelus, string) {
	t := n.t
	token := n.issuer.Mint(client, time.Hour)
	c, err := sdk.DialAngelus(n.callerEndpoint(token))
	require.NoError(t, err)
	t.Cleanup(func() { c.Close() })
	return c, token
}

func (n *fedNode) admitted(token string) int32 {
	seen, ok := n.admits.Load(token)
	if !ok {
		return 0
	}
	return seen.(*atomic.Int32).Load()
}

func (n *fedNode) ariaAs(client, id string, onNotify sdk.NotifyHandler) *sdk.Aria {
	t := n.t
	c, err := sdk.DialAria(sdk.Addr{Endpoint: n.callerEndpoint(n.issuer.Mint(client, time.Hour)), ID: id}, onNotify)
	require.NoError(t, err)
	t.Cleanup(func() { c.Close() })
	return c
}

func (n *fedNode) mint() string {
	t := n.t
	created, err := n.owner.Create(n.ctx, dress(t, "mock"), nil)
	require.NoError(t, err)
	return created.FigaroID
}

func mantraOf(t *testing.T, n *fedNode, id string) string {
	t.Helper()
	c, err := sdk.DialAria(ariaAddr(n.a, id), nil)
	require.NoError(t, err)
	defer c.Close()
	resp, err := c.Form(n.ctx)
	require.NoError(t, err)
	raw, _ := resp.Snapshot.Get("mantra")
	return string(raw)
}

func callCtx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// A caller on node A reaches an aria born on node B by its id, a prefix of
// it, or its node-qualified name; the change lands in B's store, and B
// records the caller, not A, as its author.
func TestFederationRoutesToTheOwner(t *testing.T) {
	a, b := newFedPair(t)
	id := b.mint()
	ctx := callCtx(t)

	for i, ref := range []string{id, id[:8], b.id + "/" + id, b.id[:8] + "/" + id[:8]} {
		c := a.ariaAs("probe", ref, nil)
		want := fmt.Sprintf(`"via a %d"`, i)
		_, err := c.Set(ctx, *rawPatch(map[string]string{"mantra": want}), 0)
		require.NoError(t, err, ref)
		require.Equal(t, want, mantraOf(t, b, id), ref)
	}
	_, ok := a.a.Backend.Node(id)
	require.False(t, ok, "the aria leaked into the entry node's store")
}

// listen is proxied too: a change made at the owner reaches a caller
// following through the entry node.
func TestFederationCarriesTheListenStream(t *testing.T) {
	a, b := newFedPair(t)
	id := b.mint()
	ctx := callCtx(t)

	deltas := make(chan json.RawMessage, 16)
	a.ariaAs("probe", id, func(method string, params json.RawMessage) {
		if method == rpc.MethodFormDelta {
			deltas <- params
		}
	})
	at := sdk.Addr{Endpoint: transport.UnixEndpoint(b.a.SocketPath), ID: id}
	local, err := sdk.DialAria(at, nil)
	require.NoError(t, err)
	defer local.Close()
	_, err = local.Set(ctx, *rawPatch(map[string]string{"mantra": `"said at b"`}), 0)
	require.NoError(t, err)
	for {
		select {
		case d := <-deltas:
			if strings.Contains(string(d), "said at b") {
				require.Contains(t, string(d), id)
				return
			}
		case <-ctx.Done():
			t.Fatal("the owner's change never reached the follower on a")
		}
	}
}

// ls on A shows A's rows and B's, B's marked with their node; with B's
// endpoint down, A's rows still come back with a marker naming B.
func TestFederationListsEveryNode(t *testing.T) {
	a, b := newFedPair(t)
	here, there := a.mint(), b.mint()
	ctx := callCtx(t)

	resp, err := a.as("probe").List(ctx)
	require.NoError(t, err)
	nodes := map[string]string{}
	for _, r := range resp.Figaros {
		nodes[r.ID] = r.Node
	}
	require.Contains(t, nodes, here)
	require.Equal(t, "", nodes[here])
	require.Equal(t, b.id, nodes[there])
	require.Empty(t, resp.Unreachable)

	page, err := a.as("probe").ListWith(ctx, rpc.ListRequest{Limit: 1})
	require.NoError(t, err)
	require.Len(t, page.Figaros, 1)
	require.NotEmpty(t, page.NextBefore)
	rest, err := a.as("probe").ListWith(ctx, rpc.ListRequest{Limit: 10, Before: page.NextBefore})
	require.NoError(t, err)
	require.Len(t, rest.Figaros, 1)
	require.NotEqual(t, page.Figaros[0].ID, rest.Figaros[0].ID)

	b.endpointLn.Close()
	resp, err = a.as("probe").List(ctx)
	require.NoError(t, err)
	require.Len(t, resp.Unreachable, 1)
	require.Equal(t, b.id, resp.Unreachable[0].Node)
	require.Contains(t, resp.Unreachable[0].Error, "unreachable")
	ids := map[string]bool{}
	for _, r := range resp.Figaros {
		ids[r.ID] = true
	}
	require.True(t, ids[here])
}

// A caller listing through A names the nodes whose rows it already has; A
// does not ask them. gluck listing through spain once had spain ask gluck,
// which refused, and ls warned about the caller's own node.
func TestFederationListSkipsTheNodesTheCallerNames(t *testing.T) {
	a, b := newFedPair(t)
	here, there := a.mint(), b.mint()
	ctx := callCtx(t)
	b.endpointLn.Close()

	resp, err := a.as("probe").ListWith(ctx, rpc.ListRequest{})
	require.NoError(t, err)
	require.Len(t, resp.Unreachable, 1, "the fixture must fan out to b and fail")

	resp, err = a.as("probe").ListWith(ctx, rpc.ListRequest{ExceptNodes: []string{b.id}})
	require.NoError(t, err)
	require.Empty(t, resp.Unreachable)
	ids := map[string]bool{}
	for _, r := range resp.Figaros {
		ids[r.ID] = true
	}
	require.True(t, ids[here])
	require.False(t, ids[there])
}

// The skip only narrows the fan-out: naming the serving node, a prefix of a
// peer, or a stranger hides nothing.
func TestFederationListSkipNarrowsOnlyTheFanOut(t *testing.T) {
	a, b := newFedPair(t)
	here, there := a.mint(), b.mint()
	ctx := callCtx(t)

	resp, err := a.as("probe").ListWith(ctx, rpc.ListRequest{ExceptNodes: []string{a.id, b.id[:8], "not-a-node"}})
	require.NoError(t, err)
	require.Empty(t, resp.Unreachable)
	ids := map[string]bool{}
	for _, r := range resp.Figaros {
		ids[r.ID] = true
	}
	require.True(t, ids[here])
	require.True(t, ids[there])
}

// A caller with no bearer (the owner on its peercred socket) cannot reach a
// peer, so the listing does not try: it lists this node and counts the peers
// it left out. Every plain ls on gluck once warned that spain refused it.
func TestFederationListWithoutABearerAsksNoPeer(t *testing.T) {
	a, b := newFedPair(t)
	here, there := a.mint(), b.mint()
	ctx := callCtx(t)

	resp, err := a.owner.List(ctx)
	require.NoError(t, err)
	require.Empty(t, resp.Unreachable)
	require.Equal(t, 1, resp.PeersUnasked)
	ids := map[string]bool{}
	for _, r := range resp.Figaros {
		ids[r.ID] = true
	}
	require.True(t, ids[here])
	require.False(t, ids[there])

	resp, err = a.owner.ListWith(ctx, rpc.ListRequest{ExceptNodes: []string{b.id}})
	require.NoError(t, err)
	require.Zero(t, resp.PeersUnasked, "a peer the caller named is not one it is missing")

	resp, err = a.as("probe").List(ctx)
	require.NoError(t, err)
	require.Zero(t, resp.PeersUnasked)
}

// A fork stays on its parent's node.
func TestFederationForksOnTheParentsNode(t *testing.T) {
	a, b := newFedPair(t)
	parent := b.mint()
	ctx := callCtx(t)

	child, err := a.as("probe").Fork(ctx, parent, 0, 0, nil, nil)
	require.NoError(t, err)
	for _, id := range []string{child.Alternative, child.Continuation} {
		require.NotEmpty(t, id)
		_, ok := b.a.Backend.Node(id)
		require.True(t, ok, "%s is not on the parent's node", id)
		_, ok = a.a.Backend.Node(id)
		require.False(t, ok, "%s is on the entry node", id)
	}
	_, err = a.ariaAs("probe", child.Alternative, nil).Set(ctx, *rawPatch(map[string]string{"mantra": `"the child"`}), 0)
	require.NoError(t, err)
	require.Equal(t, `"the child"`, mantraOf(t, b, child.Alternative))
}

// The owner decides: A's policy makes intruder an owner, B's does not
// name it, so intruder rules A's arias and is refused by B on B's. B will
// not say an aria exists to a caller that may not read it, so intruder
// hears not found whether or not A already knew where the aria lives; a
// reader lacking set hears the policy. A caller without a bearer never
// leaves A.
func TestFederationTheOwnerDecides(t *testing.T) {
	a, b := newFedPair(t)
	id, mine := b.mint(), a.mint()
	ctx := callCtx(t)

	_, err := a.ariaAs("intruder", mine, nil).Set(ctx, *rawPatch(map[string]string{"mantra": `"yes"`}), 0)
	require.NoError(t, err)
	_, cold := a.ariaAs("intruder", id, nil).Set(ctx, *rawPatch(map[string]string{"mantra": `"no"`}), 0)
	require.ErrorContains(t, cold, "not found")

	listed, err := a.as("intruder").List(ctx)
	require.NoError(t, err)
	require.Empty(t, listed.Unreachable, "B's refusal of a caller it binds to no role reads as B unreachable")
	for _, row := range listed.Figaros {
		require.NotEqual(t, id, row.ID, "B listed its aria to a caller it binds to no role")
	}

	_, err = a.as("probe").List(ctx)
	require.NoError(t, err)
	_, warm := a.ariaAs("intruder", id, nil).Set(ctx, *rawPatch(map[string]string{"mantra": `"no"`}), 0)
	require.Error(t, warm)
	require.Equal(t, cold.Error(), warm.Error(), "knowing the owner changed what intruder hears")
	require.NotContains(t, mantraOf(t, b, id), "no")

	_, err = a.ariaAs("reader", id, nil).Set(ctx, *rawPatch(map[string]string{"mantra": `"read only"`}), 0)
	require.ErrorContains(t, err, "user:reader@issuer.test.figaro", "a reader lacking set hears the owner's policy")
	require.NotContains(t, mantraOf(t, b, id), "read only")

	local, err := sdk.DialAria(ariaAddr(a.a, id), nil)
	require.NoError(t, err)
	defer local.Close()
	_, err = local.Set(ctx, *rawPatch(map[string]string{"mantra": `"from a's own uid"`}), 0)
	require.ErrorContains(t, err, "nodes never vouch")
}

// El Inspector XV: a figaro on A calling through A to B's aria carries A's
// figaro id, which B does not hold. B drops the claim and decides on the
// troupe caller's own grants, exactly as for the same caller with no claim.
func TestFederationDropsTheSendersClaim(t *testing.T) {
	a, b := newFedPair(t)
	id, sender := b.mint(), a.mint()
	ctx := callCtx(t)
	_, held := b.a.Backend.Node(sender)
	require.False(t, held, "control: B holds A's figaro")

	type answer struct{ read, byPrefix, set string }
	ask := func(claim string) answer {
		t.Setenv("FIGARO_ARIA", claim)
		c := a.ariaAs("reader", id, nil)
		var out answer
		if _, err := c.Form(ctx); err != nil {
			out.read = err.Error()
		}
		if _, err := a.ariaAs("reader", b.id[:8]+"/"+id[:8], nil).Form(ctx); err != nil {
			out.byPrefix = err.Error()
		}
		if _, err := c.Set(ctx, *rawPatch(map[string]string{"mantra": `"by a reader"`}), 0); err != nil {
			out.set = err.Error()
		}
		return out
	}
	claimed, bare := ask(sender), ask("")
	require.Empty(t, claimed.read, "B refused a read its reader may make")
	require.Empty(t, claimed.byPrefix, "B resolved the prefix under the claim it drops")
	require.Contains(t, claimed.set, "user:reader@issuer.test.figaro", "B did not decide the set on the reader's own grants")
	require.NotContains(t, claimed.set, "not held here")
	require.Equal(t, bare, claimed, "A's figaro id changed what B decided")
	require.NotContains(t, mantraOf(t, b, id), "by a reader")
}

// A forwarded request is served at the node it reached or refused there:
// B never sends A's caller on to a third hop, even back to A.
func TestFederationForwardsOnce(t *testing.T) {
	a, b := newFedPair(t)
	onA := a.mint()
	ctx := callCtx(t)

	d := &peer.Dialer{Members: a.members}
	l, err := d.Open(ctx, b.id, rpc.Passage{Forwarded: true, Bearer: a.issuer.Mint("probe", time.Hour)}, nil)
	require.NoError(t, err)
	defer l.Close()
	set := func(ref string) error {
		params, _ := json.Marshal(map[string]any{"figaro_id": ref, "patch": rawPatch(map[string]string{"mantra": `"third hop"`})})
		_, err := l.Call(ctx, rpc.MethodSet, params)
		return err
	}
	require.ErrorContains(t, set(a.id+"/"+onA), "served here or refused")
	require.Error(t, set(onA))
	require.NotContains(t, mantraOf(t, a, onA), "third hop")
}

// An owner that cannot be reached is an error naming it, whether the
// directory already knew it or had to ask.
func TestFederationNamesAnUnreachableOwner(t *testing.T) {
	a, b := newFedPair(t)
	id := b.mint()
	ctx := callCtx(t)

	b.endpointLn.Close()
	_, err := a.ariaAs("probe", id, nil).Set(ctx, *rawPatch(map[string]string{"mantra": `"lost"`}), 0)
	require.ErrorContains(t, err, "node "+b.id+" is unreachable", "a cold miss hid the dead owner")
}

func TestFederationNamesAKnownOwnerThatDied(t *testing.T) {
	a, b := newFedPair(t)
	id := b.mint()
	ctx := callCtx(t)

	_, err := a.as("probe").List(ctx)
	require.NoError(t, err)
	b.endpointLn.Close()
	_, err = a.ariaAs("probe", id, nil).Set(ctx, *rawPatch(map[string]string{"mantra": `"lost"`}), 0)
	require.ErrorContains(t, err, "node "+b.id+" is unreachable")
}

// A dead owner is named to a caller who may read its aria, and to nobody else:
// a stranger whose entry node already knew where the aria lived hears what it
// hears for an id no node ever had, not which node went down.
func TestADeadOwnerIsNamedOnlyToACallerWhoMayReadItsAria(t *testing.T) {
	a, b := newFedPair(t)
	id := b.mint()
	ctx := callCtx(t)

	_, err := a.as("probe").List(ctx)
	require.NoError(t, err)
	b.endpointLn.Close()

	never := "0123456789abcdef0123456789abcdef"
	set := func(client, ref string) error {
		_, err := a.ariaAs(client, ref, nil).Set(ctx, *rawPatch(map[string]string{"mantra": `"lost"`}), 0)
		return err
	}
	warm, cold := set("stranger", id), set("stranger", never)
	require.Error(t, warm)
	require.Error(t, cold)
	require.Equal(t, strings.ReplaceAll(cold.Error(), never, id), warm.Error(), "the stranger told a dead owner from no owner")
	require.NotContains(t, warm.Error(), b.id)

	require.ErrorContains(t, set("probe", id), "node "+b.id+" is unreachable", "the owner must still hear which node is down")
}

// A caller following an aria through its entry node presents a fresh token
// before the old one expires: the entry node's link to the owner carries the
// old bearer, so it must be renewed too, or the owner ends it and the caller is
// told its own connection lapsed.
func TestPresentingAFreshTokenRenewsTheLinkToTheOwnerNode(t *testing.T) {
	a, b := newFedPair(t)
	id := b.mint()
	bearer := &shortThenLongBearer{is: a.issuer}
	first, _ := bearer.Resolve()
	ep := a.callerEndpoint(first)
	ep.Bearer = bearer

	notices := make(chan string, 8)
	aria, err := sdk.DialAria(sdk.Addr{Endpoint: ep, ID: id}, func(method string, _ json.RawMessage) {
		if method == rpc.MethodEndpointLapsed {
			notices <- method
		}
	})
	require.NoError(t, err)
	t.Cleanup(func() { aria.Close() })

	time.Sleep(2800 * time.Millisecond)
	require.True(t, bearer.renewed.Load(), "the client never presented")
	select {
	case <-notices:
		t.Fatal("the link to the owner lapsed at the old token's expiry though the caller presented a fresh one")
	default:
	}
	require.False(t, aria.Lapsed())
	_, err = aria.Set(callCtx(t), *rawPatch(map[string]string{"mantra": `"after renewal"`}), 0)
	require.NoError(t, err)
}

type shortThenLongBearer struct {
	is      *peertest.Issuer
	renewed atomic.Bool
}

func (b *shortThenLongBearer) Resolve() (string, error) {
	if b.renewed.Load() {
		return b.is.Mint("probe", time.Hour), nil
	}
	return b.is.Mint("probe", 2*time.Second), nil
}

func (b *shortThenLongBearer) Invalidate(string) error {
	b.renewed.Store(true)
	return nil
}
