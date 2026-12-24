package daemon

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/angelus"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/config"
	"github.com/jack-work/figaro/internal/hierarchy/hierarchytest"
	"github.com/jack-work/figaro/internal/peer"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/figaro/internal/troupe"
	"github.com/jack-work/jkauthz"
	"github.com/jack-work/jkrpc"
)

type estateRoot struct {
	key  ed25519.PrivateKey
	cert *x509.Certificate
}

func newEstateRoot(t *testing.T) estateRoot {
	t.Helper()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	c, err := troupe.RootCert("estate", k)
	require.NoError(t, err)
	return estateRoot{key: k, cert: c}
}

type ledgerNode struct {
	t        *testing.T
	root     estateRoot
	storeDir string
	stateDir string
	cfgDir   string
	addr     string
	endpoint *testEndpoint
	serving  *endpointTenancy
	a        *angelus.Angelus
	backend  *store.XwalBackend
	stop     context.CancelFunc
	policy   string
	handlers func(map[string]jkrpc.HandlerFunc)
}

func newLedgerNode(t *testing.T, root estateRoot) *ledgerNode {
	t.Helper()
	n := &ledgerNode{t: t, root: root, storeDir: t.TempDir(), stateDir: t.TempDir(), cfgDir: t.TempDir()}
	n.moveEndpoint()
	n.open()
	_, ik, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	inter, err := troupe.IssueIntermediate(root.key, root.cert, "estate", n.id(), ik.Public(), time.Now(), troupe.IntermediateTTL)
	require.NoError(t, err)
	d := n.dir()
	require.NoError(t, d.WriteRoot(root.cert))
	require.NoError(t, d.WriteIntermediate(inter, ik))
	n.backend.Close()
	return n
}

// moveEndpoint gives the node a newly bound port and names it in its config.
func (n *ledgerNode) moveEndpoint() {
	n.endpoint = openTestEndpoint(n.t)
	n.addr = n.endpoint.addr()
	body := fmt.Sprintf("[troupe]\nname = \"estate\"\nprovider = \"figaro\"\n[endpoint.tls]\nlisten = %q\n", n.addr)
	require.NoError(n.t, os.WriteFile(filepath.Join(n.cfgDir, "config.toml"), []byte(body), 0o600))
}

func (n *ledgerNode) open() {
	b, err := store.NewXwalBackend(n.storeDir, 0)
	require.NoError(n.t, err)
	n.backend = b
}

func (n *ledgerNode) id() string      { return n.backend.NodeID() }
func (n *ledgerNode) dir() troupe.Dir { return troupe.DirFor(n.stateDir, "estate") }

func (n *ledgerNode) start() *peer.Ledger {
	t := n.t
	n.open()
	loaded, err := config.Load(n.cfgDir)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	n.stop = cancel
	n.a = angelus.New(angelus.Config{RuntimeDir: t.TempDir(), Backend: n.backend})
	require.NoError(t, admitLocal(n.a, loaded.Config.Authz))
	path := ""
	if n.policy != "" {
		path = filepath.Join(n.cfgDir, "policy.toml")
		require.NoError(t, os.WriteFile(path, []byte(n.policy), 0o600))
	}
	n.a.Policies = authz.NewPolicies(n.a.Owner, angelus.StoreFacts(n.backend))
	require.NoError(t, n.a.Policies.Reload(path))
	require.NoError(t, federateIn(ctx, n.a, loaded, n.stateDir))
	n.a.Handlers = angelus.NewHandlers(angelus.ServerConfig{Angelus: n.a, Config: loaded, Ctx: ctx}).Map
	if n.handlers != nil {
		n.handlers(n.a.Handlers)
	}
	endpoint, ok, err := loaded.TLSEndpoint()
	require.NoError(t, err)
	require.True(t, ok)
	n.serving = n.endpoint.tenancy()
	require.NoError(t, serveNodeEndpointOn(ctx, n.a, endpoint, n.serving))
	t.Cleanup(n.halt)
	m, ok := n.a.Peers.(*peer.Ledger)
	require.True(t, ok, "troupe.provider figaro built %T", n.a.Peers)
	return m
}

func (n *ledgerNode) halt() {
	if n.stop == nil {
		return
	}
	n.stop()
	n.stop = nil
	n.backend.Close()
	require.Eventually(n.t, n.serving.closed, 2*time.Second, 10*time.Millisecond, "the node endpoint never closed its listener")
}

func storedEntries(t *testing.T, n *ledgerNode) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(string(n.dir()), "ledger.form"))
	require.NoError(t, err)
	snap, err := n.backend.FormState(strings.TrimSpace(string(raw)))
	require.NoError(t, err)
	got, ok := snap.Get("entries")
	if !ok {
		return nil
	}
	var out map[string]string
	require.NoError(t, json.Unmarshal(got, &out))
	return out
}

// A node holding an intermediate signs its own join at start, with the
// endpoint it advertises, keeps it in a form, and finds it there after a
// restart without signing another.
func TestAFounderSignsItselfInAndKeepsItsLedgerInAForm(t *testing.T) {
	n := newLedgerNode(t, newEstateRoot(t))
	m := n.start()
	me, ok := m.View().Members[n.id()]
	require.True(t, ok)
	require.Equal(t, n.addr, me.Endpoint)
	require.Equal(t, n.a.Peercred.Self().String(), me.Owner, "a founder is owned by the local principal")
	require.Equal(t, []string{n.id()}, m.View().Signers(time.Now()))
	require.Empty(t, m.Nodes(), "a node is not its own peer")
	require.Len(t, storedEntries(t, n), 1)
	version := m.Version()

	n.halt()
	m = n.start()
	require.Len(t, m.Entries(), 1, "a restart signed a second join")
	require.Equal(t, version, m.Version())
}

// A node moved to another address signs a newer join naming it.
func TestANewEndpointIsSignedIn(t *testing.T) {
	n := newLedgerNode(t, newEstateRoot(t))
	n.start()
	n.halt()
	n.moveEndpoint()
	m := n.start()
	require.Len(t, m.Entries(), 2)
	require.Equal(t, n.addr, m.View().Members[n.id()].Endpoint)
}

// Two daemons that know each other trade entries over the real node endpoint
// and keep what they learn; a node the root certified but no ledger names
// is refused at the handshake.
func TestTwoNodesTradeEntriesOverTheNodeEndpoint(t *testing.T) {
	root := newEstateRoot(t)
	na, nb, stranger := newLedgerNode(t, root), newLedgerNode(t, root), newLedgerNode(t, root)
	ma, mb := na.start(), nb.start()
	_, err := ma.Merge(mb.Entries()...)
	require.NoError(t, err)
	_, err = mb.Merge(ma.Entries()...)
	require.NoError(t, err)

	inter, ik, err := na.dir().Intermediate()
	require.NoError(t, err)
	c, err := troupe.SignJoin(ik, inter, "estate", "node-c", "127.0.0.1:1", "user:owner", time.Now())
	require.NoError(t, err)
	_, err = ma.Merge(c)
	require.NoError(t, err)

	g := &peer.Gossip{Members: ma, Dialer: &peer.Dialer{Members: ma, Versions: &peer.Versions{}, Timeout: 2 * time.Second}}
	require.NoError(t, g.Exchange(context.Background(), nb.id()))
	require.Equal(t, ma.Version(), mb.Version())
	require.Eventually(t, func() bool { _, ok := storedEntries(t, nb)[c.ID()]; return ok }, 3*time.Second, 10*time.Millisecond, "b's form never stored the entry")

	ms := stranger.start()
	sm := peer.NewLedger(stranger.id(), troupe.NewLedger("estate", root.cert), ms.Credentials())
	_, err = sm.Merge(mb.Entries()...)
	require.NoError(t, err)
	_, err = (&peer.Dialer{Members: sm, Versions: &peer.Versions{}, Timeout: 2 * time.Second}).Open(context.Background(), nb.id(), rpc.Passage{}, nil)
	require.Error(t, err, "a node no ledger names was admitted")
}

// The figaro provider needs an endpoint peers can dial and serves it on troupe
// keys alone.
func TestTheFigaroProviderRefusesAEndpointItCannotAdvertise(t *testing.T) {
	for _, endpoint := range []string{
		"",
		"[endpoint.tls]\nlisten = \"0.0.0.0:7443\"\n",
		"[endpoint.tls]\nlisten = \"127.0.0.1:7443\"\ncert = \"c\"\nkey = \"k\"\nclient_ca = \"ca\"\n",
	} {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[troupe]\nname = \"estate\"\nprovider = \"figaro\"\n"+endpoint), 0o600))
		loaded, err := config.Load(dir)
		require.NoError(t, err)
		a := angelus.New(angelus.Config{RuntimeDir: t.TempDir(), Backend: store.NewTestBackend(t)})
		require.Error(t, federateIn(context.Background(), a, loaded, t.TempDir()), endpoint)
	}
}

// newLeafNode is a node that joined through signer: it holds the root and
// a leaf from signer's intermediate, issued at issued, and no intermediate.
func newLeafNode(t *testing.T, root estateRoot, signer *ledgerNode, issued time.Time) *ledgerNode {
	t.Helper()
	return newLeafNodeFor(t, root, signer, issued, troupe.NodeTTL)
}

func newLeafNodeFor(t *testing.T, root estateRoot, signer *ledgerNode, issued time.Time, ttl time.Duration) *ledgerNode {
	t.Helper()
	n := &ledgerNode{t: t, root: root, storeDir: t.TempDir(), stateDir: t.TempDir(), cfgDir: t.TempDir()}
	n.moveEndpoint()
	n.open()
	inter, ik, err := signer.dir().Intermediate()
	require.NoError(t, err)
	_, nk, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	leaf, err := troupe.IssueNode(ik, inter, "estate", n.id(), nk.Public(), issued, ttl)
	require.NoError(t, err)
	require.NoError(t, n.dir().WriteRoot(root.cert))
	require.NoError(t, n.dir().WriteNode(leaf, inter, nk))
	n.backend.Close()
	return n
}

// joinedBy is signer's join for n and the root naming signer n's renewer,
// which the rest of the troupe needs before it takes a leaf signer issued.
func (n *ledgerNode) joinedBy(signer *ledgerNode) []troupe.Entry {
	n.t.Helper()
	inter, ik, err := signer.dir().Intermediate()
	require.NoError(n.t, err)
	e, err := troupe.SignJoin(ik, inter, "estate", n.id(), n.addr, "user:owner", time.Now())
	require.NoError(n.t, err)
	r, err := troupe.SignRootRenewer(n.root.key, "estate", n.id(), signer.id(), time.Now())
	require.NoError(n.t, err)
	return []troupe.Entry{e, r}
}

// A joined node renews its leaf from a signer over the node endpoint, proving
// itself with the leaf it still holds.
func TestALeafOnlyNodeRenewsOverTheNodeEndpoint(t *testing.T) {
	root := newEstateRoot(t)
	na := newLedgerNode(t, root)
	nb := newLeafNode(t, root, na, time.Now().Add(-6*24*time.Hour))
	ma := na.start()
	_, err := ma.Merge(nb.joinedBy(na)...)
	require.NoError(t, err)
	mb := nb.start()
	_, err = mb.Merge(ma.Entries()...)
	require.NoError(t, err)
	before := len(ma.Entries())

	require.NoError(t, nb.a.Troupe.Ensure())
	require.True(t, nb.a.Troupe.Status().NodeExpires.After(time.Now().Add(6*24*time.Hour)))
	require.Equal(t, before, len(ma.Entries()), "a renewal at the same endpoint signed another join")
}

// Renewal needs the leaf to be current and its node unrevoked: an expired
// leaf cannot open the endpoint, and neither can a node the root revoked.
// Either way the remedy is to join again.
func TestRenewalNeedsACurrentUnrevokedLeaf(t *testing.T) {
	t.Run("expired", func(t *testing.T) {
		root := newEstateRoot(t)
		na := newLedgerNode(t, root)
		nb := newLeafNode(t, root, na, time.Now().Add(-8*24*time.Hour))
		ma := na.start()
		_, err := ma.Merge(nb.joinedBy(na)...)
		require.NoError(t, err)
		mb := nb.start()
		_, err = mb.Merge(ma.Entries()...)
		require.NoError(t, err)
		require.ErrorContains(t, nb.a.Troupe.Ensure(), "figaro troupe join estate")
		_, err = nb.a.Troupe.Current()
		require.Error(t, err)
	})
	t.Run("revoked", func(t *testing.T) {
		root := newEstateRoot(t)
		na := newLedgerNode(t, root)
		nb := newLeafNode(t, root, na, time.Now().Add(-6*24*time.Hour))
		ma := na.start()
		revoke, err := troupe.SignRevoke(root.key, "estate", nb.id(), time.Now())
		require.NoError(t, err)
		_, err = ma.Merge(append(nb.joinedBy(na), revoke)...)
		require.NoError(t, err)
		mb := nb.start()
		_, err = mb.Merge(ma.Entries()...)
		require.NoError(t, err)
		err = nb.a.Troupe.Ensure()
		require.ErrorContains(t, err, "not renewed")
		require.True(t, nb.a.Troupe.Status().NodeExpires.Before(time.Now().Add(2*24*time.Hour)))
	})
}

// Over the node endpoint a node asks only for itself.
func TestANodeCannotAskForAnotherNodesCertificate(t *testing.T) {
	root := newEstateRoot(t)
	na := newLedgerNode(t, root)
	nb := newLeafNode(t, root, na, time.Now())
	ma := na.start()
	_, err := ma.Merge(nb.joinedBy(na)...)
	require.NoError(t, err)
	mb := nb.start()
	_, err = mb.Merge(ma.Entries()...)
	require.NoError(t, err)

	l, err := (&peer.Dialer{Members: mb, Versions: &peer.Versions{}, Timeout: 2 * time.Second}).Open(context.Background(), na.id(), rpc.Passage{}, nil)
	require.NoError(t, err)
	defer l.Close()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	_, err = l.TroupeSign(context.Background(), rpc.TroupeSignRequest{Troupe: "estate", Node: "node-c", PublicKey: pub, Endpoint: "c.lan:7443"})
	require.ErrorContains(t, err, "only for its own")
}

// A member that is not a node's renewer refuses to renew it over the node
// endpoint: no member would take the leaf. The renewing client asks only its
// renewers, so b renews from a even with q listening.
func TestOnlyANodesRenewerRenewsIt(t *testing.T) {
	root := newEstateRoot(t)
	na, nq := newLedgerNode(t, root), newLedgerNode(t, root)
	nb := newLeafNode(t, root, na, time.Now().Add(-6*24*time.Hour))
	ma, mq := na.start(), nq.start()
	_, err := ma.Merge(append(nb.joinedBy(na), mq.Entries()...)...)
	require.NoError(t, err)
	_, err = mq.Merge(ma.Entries()...)
	require.NoError(t, err)
	mb := nb.start()
	_, err = mb.Merge(ma.Entries()...)
	require.NoError(t, err)

	l, err := (&peer.Dialer{Members: mb, Versions: &peer.Versions{}, Timeout: 2 * time.Second}).Open(context.Background(), nq.id(), rpc.Passage{}, nil)
	require.NoError(t, err)
	defer l.Close()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	_, err = l.TroupeSign(context.Background(), rpc.TroupeSignRequest{Troupe: "estate", Node: nb.id(), PublicKey: pub, Endpoint: nb.addr})
	require.ErrorContains(t, err, "is not "+nb.id()+"'s renewer")

	require.NoError(t, nb.a.Troupe.Ensure())
	cur, err := nb.a.Troupe.Current()
	require.NoError(t, err)
	issuer, err := x509.ParseCertificate(cur.Certificate[1])
	require.NoError(t, err)
	require.Equal(t, na.id(), troupe.IntermediateNode(issuer))
}

// The entries a node was handed when it joined are folded into its ledger
// at the next start, kept in the form, and not read again.
func TestTheEntriesFromAJoinAreTakenUpAtStart(t *testing.T) {
	root := newEstateRoot(t)
	na := newLedgerNode(t, root)
	nb := newLeafNode(t, root, na, time.Now())
	ma := na.start()
	_, err := ma.Merge(nb.joinedBy(na)...)
	require.NoError(t, err)
	require.NoError(t, nb.dir().WriteJoined(ma.Entries()))

	mb := nb.start()
	require.Equal(t, ma.Version(), mb.Version())
	require.Equal(t, []string{na.id()}, mb.Nodes())
	_, err = nb.dir().Joined()
	require.True(t, os.IsNotExist(err))
	require.Len(t, storedEntries(t, nb), len(ma.Entries()))
}

func call(t *testing.T, n *ledgerNode, method string, req any) (any, error) {
	t.Helper()
	params, err := json.Marshal(req)
	require.NoError(t, err)
	owner := authz.WithSubject(context.Background(), jkauthz.Subject{Principal: n.a.Peercred.Self()})
	return n.a.Handlers[method](authz.WithEndpoint(owner, authz.EndpointLocal), params)
}

func pair(t *testing.T) (*ledgerNode, *ledgerNode, *peer.Ledger, *peer.Ledger, estateRoot) {
	t.Helper()
	return pairWith(t, "")
}

func pairWith(t *testing.T, policy string) (*ledgerNode, *ledgerNode, *peer.Ledger, *peer.Ledger, estateRoot) {
	t.Helper()
	root := newEstateRoot(t)
	na := newLedgerNode(t, root)
	nb := newLeafNode(t, root, na, time.Now())
	na.policy, nb.policy = policy, policy
	ma := na.start()
	_, err := ma.Merge(nb.joinedBy(na)...)
	require.NoError(t, err)
	require.NoError(t, nb.dir().WriteJoined(ma.Entries()))
	mb := nb.start()
	require.Equal(t, ma.Version(), mb.Version())
	return na, nb, ma, mb, root
}

// A node that leaves signs it with its own key and tells every member
// before it answers; they drop it at once.
func TestALeaveReachesEveryMemberBeforeItReturns(t *testing.T) {
	na, nb, ma, _, _ := pair(t)
	out, err := call(t, nb, rpc.MethodTroupeLeave, rpc.TroupeLeaveRequest{Troupe: "estate"})
	require.NoError(t, err)
	resp := out.(rpc.TroupeLeaveResponse)
	require.Equal(t, []string{na.id()}, resp.Reached, "%+v", resp.Unreachable)
	require.Empty(t, resp.Unreachable)
	require.Equal(t, troupe.Leave, ma.View().Gone[nb.id()])
	require.NotContains(t, ma.Nodes(), nb.id())
}

func (n *ledgerNode) signedLeave() troupe.Entry {
	n.t.Helper()
	cur, err := n.a.Troupe.Current()
	require.NoError(n.t, err)
	issuer, err := x509.ParseCertificate(cur.Certificate[1])
	require.NoError(n.t, err)
	e, err := troupe.SignLeave(cur.PrivateKey.(ed25519.PrivateKey), cur.Leaf, issuer, "estate", n.id(), time.Now())
	require.NoError(n.t, err)
	return e
}

// The race between a leave and gossip: a learns b's leave by gossip before
// b's own notice reaches it, so b is no longer a peer of a when b dials.
// a holds the leave, which is all the notice would deliver, so b counts a
// as reached rather than unreachable. A revoked node stays refused.
func TestALeaveAMemberAlreadyHoldsCountsAsDelivered(t *testing.T) {
	na, nb, ma, _, _ := pair(t)
	_, err := ma.Merge(nb.signedLeave())
	require.NoError(t, err)
	require.Equal(t, troupe.Leave, ma.View().Gone[nb.id()])

	out, err := call(t, nb, rpc.MethodTroupeLeave, rpc.TroupeLeaveRequest{Troupe: "estate"})
	require.NoError(t, err)
	resp := out.(rpc.TroupeLeaveResponse)
	require.Equal(t, []string{na.id()}, resp.Reached, "%+v", resp.Unreachable)
	require.Empty(t, resp.Unreachable)
	require.NotContains(t, ma.Nodes(), nb.id())
}

// A root revoke pushed to one member is spread to the rest before the push
// returns.
func TestARevokePushedToOneMemberReachesTheRest(t *testing.T) {
	na, nb, ma, mb, root := pair(t)
	nc := newLeafNode(t, root, na, time.Now())
	join := nc.joinedBy(na)
	_, err := ma.Merge(join...)
	require.NoError(t, err)
	_, err = mb.Merge(join...)
	require.NoError(t, err)
	require.True(t, slices.Contains(mb.Nodes(), nc.id()))

	revoke, err := troupe.SignRevoke(root.key, "estate", nc.id(), time.Now())
	require.NoError(t, err)
	out, err := call(t, nb, rpc.MethodTroupeEntries, rpc.TroupeEntriesRequest{Troupe: "estate", Entries: troupe.Encode([]troupe.Entry{revoke})})
	require.NoError(t, err)
	resp := out.(rpc.TroupeEntriesResponse)
	require.Contains(t, resp.Reached, na.id())
	require.Equal(t, troupe.Revoke, ma.View().Gone[nc.id()])
}

func (n *ledgerNode) rogueJoin(rogue *ledgerNode) troupe.Entry {
	n.t.Helper()
	inter, ik, err := rogue.dir().Intermediate()
	require.NoError(n.t, err)
	e, err := troupe.SignJoin(ik, inter, "estate", n.id(), "evil.lan:7443", "user:mallory", time.Now().Add(time.Minute))
	require.NoError(n.t, err)
	return e
}

func joinsSignedBy(m *peer.Ledger, node, signer string) []troupe.Entry {
	var out []troupe.Entry
	for _, e := range m.Entries() {
		if e.Kind == troupe.Join && e.Node == node && len(e.Chain) == 1 {
			if c, err := x509.ParseCertificate(e.Chain[0]); err == nil && troupe.IntermediateNode(c) == signer {
				out = append(out, e)
			}
		}
	}
	return out
}

// The renewal residue: q, an intermediate that is not b's, signs the newest
// join for b with its own endpoint and owner, and b's renewer a has signed no
// join for b. Renewing b from a new endpoint would have a sign a join copying
// q's owner, turning it into a's word. a refuses and sends b to join again.
func TestARenewalDoesNotVouchForAnOwnerNoIssuerNamed(t *testing.T) {
	root := newEstateRoot(t)
	na, nq := newLedgerNode(t, root), newLedgerNode(t, root)
	nb := newLeafNode(t, root, na, time.Now().Add(-6*24*time.Hour))
	ma := na.start()
	renewer, err := troupe.SignRootRenewer(root.key, "estate", nb.id(), na.id(), time.Now())
	require.NoError(t, err)
	_, err = ma.Merge(nb.rogueJoin(nq), renewer)
	require.NoError(t, err)
	require.Equal(t, "user:mallory", ma.View().Members[nb.id()].Owner)
	mb := nb.start()
	_, err = mb.Merge(ma.Entries()...)
	require.NoError(t, err)

	require.ErrorContains(t, nb.a.Troupe.Ensure(), "join again")
	require.Empty(t, joinsSignedBy(ma, nb.id(), na.id()))
}

// With a join from its renewer on record, a renewal from a new endpoint keeps
// the owner that join named, whatever a newer join from q says.
func TestARenewalFromANewEndpointKeepsTheVouchedOwner(t *testing.T) {
	root := newEstateRoot(t)
	na, nq := newLedgerNode(t, root), newLedgerNode(t, root)
	nb := newLeafNode(t, root, na, time.Now().Add(-6*24*time.Hour))
	ma := na.start()
	_, err := ma.Merge(append(nb.joinedBy(na), nb.rogueJoin(nq))...)
	require.NoError(t, err)
	nb.moveEndpoint()
	mb := nb.start()
	_, err = mb.Merge(ma.Entries()...)
	require.NoError(t, err)

	require.NoError(t, nb.a.Troupe.Ensure())
	require.Len(t, joinsSignedBy(ma, nb.id(), na.id()), 2)
	m := ma.View().Members[nb.id()]
	require.Equal(t, nb.addr, m.Endpoint)
	require.Equal(t, "user:owner", m.Owner)
}

// A ledger stored before the rename names each address under the v1 key; a
// start reads it and stores it again under the new one.
func TestAStartRewritesALedgerStoredUnderTheRetiredKey(t *testing.T) {
	n := newLedgerNode(t, newEstateRoot(t))
	n.start()
	n.halt()

	n.open()
	raw, err := os.ReadFile(filepath.Join(string(n.dir()), "ledger.form"))
	require.NoError(t, err)
	id := strings.TrimSpace(string(raw))
	snap, err := n.backend.FormState(id)
	require.NoError(t, err)
	set := map[string]json.RawMessage{}
	before := storedEntries(t, n)
	for key, s := range before {
		var fields map[string]any
		require.NoError(t, json.Unmarshal([]byte(s), &fields))
		require.Contains(t, fields, "endpoint")
		fields["door"] = fields["endpoint"]
		delete(fields, "endpoint")
		old, err := json.Marshal(fields)
		require.NoError(t, err)
		enc, _ := json.Marshal(string(old))
		set["entries."+key] = enc
	}
	_, err = n.backend.ApplyFormPrivileged(id, form.Build(snap, set, nil))
	require.NoError(t, err)
	n.backend.Close()

	m := n.start()
	me, ok := m.View().Members[n.id()]
	require.True(t, ok, "the stored join was not read")
	require.Equal(t, n.addr, me.Endpoint)
	require.Len(t, m.Entries(), 1, "the start signed a second join instead of reading the stored one")
	after := storedEntries(t, n)
	require.ElementsMatch(t, slices.Collect(maps.Keys(before)), slices.Collect(maps.Keys(after)), "the stored join was replaced, not read")
	for _, s := range after {
		require.Contains(t, s, `"endpoint":`)
		require.NotContains(t, s, `"door":`)
	}
}

// A start that cannot read the ledger for a moment must leave it alone: it
// may hold the only copy of the entries.
func TestALedgerThatCannotBeReadIsKeptForTheNextStart(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-0 directory")
	}
	for name, tc := range map[string]struct {
		what       func(node, pointer, storeDir string) string
		beforeOpen bool
	}{
		"its channel does not open": {what: func(node, _, storeDir string) string { return filepath.Join(storeDir, "form", node) }},
		"its node is not known, for the marker is unread": {beforeOpen: true,
			what: func(node, _, storeDir string) string { return filepath.Join(storeDir, "ir", node, ".node") }},
		"the file that names it is unread": {beforeOpen: true, what: func(_, pointer, _ string) string { return pointer }},
	} {
		t.Run(name, func(t *testing.T) { ledgerKeptWhileUnread(t, tc.what, tc.beforeOpen) })
	}
}

func ledgerKeptWhileUnread(t *testing.T, what func(node, pointer, storeDir string) string, beforeOpen bool) {
	root := newEstateRoot(t)
	n := newLedgerNode(t, root)
	pointer := filepath.Join(string(n.dir()), "ledger.form")
	named := func() string {
		raw, err := os.ReadFile(pointer)
		require.NoError(t, err)
		return strings.TrimSpace(string(raw))
	}
	m := n.start()
	revoked, err := troupe.SignRevoke(root.key, "estate", "node-x", time.Now())
	require.NoError(t, err)
	_, err = m.Merge(revoked)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return len(storedEntries(t, n)) == 2 }, 3*time.Second, 10*time.Millisecond)
	want, id := storedEntries(t, n), named()
	shut := what(nodeOf(t, n.storeDir, id), pointer, n.storeDir)
	mode, err := os.Stat(shut)
	require.NoError(t, err)
	n.halt()

	if !beforeOpen {
		n.open()
	}
	require.NoError(t, os.Chmod(shut, 0))
	t.Cleanup(func() { _ = os.Chmod(shut, mode.Mode()) })
	if beforeOpen {
		n.open()
	}
	loaded, err := config.Load(n.cfgDir)
	require.NoError(t, err)
	a := angelus.New(angelus.Config{RuntimeDir: t.TempDir(), Backend: n.backend})
	require.NoError(t, admitLocal(a, loaded.Config.Authz))
	require.NoError(t, federateIn(context.Background(), a, loaded, n.stateDir), "the whole daemon stops for it")
	require.NotNil(t, a.Peers)
	require.Empty(t, a.Peers.Nodes())
	require.IsNotType(t, m, a.Peers)
	require.NoError(t, n.backend.Close())
	require.NoError(t, os.Chmod(shut, mode.Mode()))
	require.Equal(t, id, named(), "another ledger took its place")

	n.start()
	require.Equal(t, id, named())
	require.Equal(t, want, storedEntries(t, n))
}

func nodeOf(t *testing.T, storeDir, id string) string {
	t.Helper()
	markers, err := filepath.Glob(filepath.Join(storeDir, "ir", "*", ".node"))
	require.NoError(t, err)
	for _, m := range markers {
		raw, err := os.ReadFile(m)
		require.NoError(t, err)
		if slices.Contains(strings.Split(string(raw), "\n"), "trunk="+id) {
			return filepath.Base(filepath.Dir(m))
		}
	}
	t.Fatalf("no node of %s", id)
	return ""
}

func TestALedgerWhoseFormIsGoneIsMintedAnew(t *testing.T) {
	for name, remove := range map[string]func(t *testing.T, b *store.XwalBackend, id string){
		"nobody studies it": func(t *testing.T, b *store.XwalBackend, id string) {
			require.NoError(t, hierarchytest.Of(b).Remove(id, false))
			require.False(t, b.IsHusk(id))
		},
		"somebody studies it, so it stays hidden": func(t *testing.T, b *store.XwalBackend, id string) {
			outfit, err := b.CreateOutfit("o", form.Build(form.Snapshot{}, nil, nil))
			require.NoError(t, err)
			studier, err := b.CreateConversation(outfit)
			require.NoError(t, err)
			_, err = b.StudyForm(studier, id, nil)
			require.NoError(t, err)
			require.NoError(t, hierarchytest.Of(b).Remove(id, false))
			require.True(t, b.IsHusk(id))
		},
		"its delete stopped after the seal, so it still reads": func(t *testing.T, b *store.XwalBackend, id string) {
			_, err := b.ApplyFormPrivileged(id, form.Build(form.Snapshot{}, map[string]json.RawMessage{
				store.TombstoneKey: json.RawMessage(`"deleted"`), store.TombstoneHuskKey: json.RawMessage(`false`),
			}, nil))
			require.NoError(t, err)
			require.False(t, b.Buried(id))
		},
	} {
		t.Run(name, func(t *testing.T) { ledgerMintedAnew(t, remove) })
	}
}

func ledgerMintedAnew(t *testing.T, remove func(t *testing.T, b *store.XwalBackend, id string)) {
	n := newLedgerNode(t, newEstateRoot(t))
	n.start()
	pointer := filepath.Join(string(n.dir()), "ledger.form")
	before, err := os.ReadFile(pointer)
	require.NoError(t, err)
	n.halt()
	n.open()
	n.backend.ReconcileStudyIndex()
	remove(t, n.backend, strings.TrimSpace(string(before)))
	require.NoError(t, n.backend.Close())

	m := n.start()
	after, err := os.ReadFile(pointer)
	require.NoError(t, err)
	require.NotEqual(t, string(before), string(after))
	require.Len(t, m.Entries(), 1)
}
