package angelus_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/angelus"
	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/formdelta"
	"github.com/jack-work/figaro/internal/peer"
	"github.com/jack-work/figaro/internal/peer/peertest"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/jkrpc"
)

func newFedTrio(t *testing.T) (*fedNode, *fedNode, *fedNode) {
	t.Helper()
	pki := peertest.NewPKI(t, "fed")
	is := peertest.NewIssuer(t)
	a, b, c := openFedNode(t, is), openFedNode(t, is), openFedNode(t, is)
	a.serve(pki, b, c)
	b.serve(pki, a, c)
	c.serve(pki, a, b)
	a.start()
	b.start()
	c.start()
	return a, b, c
}

func mover(t *testing.T, n *fedNode) *store.XwalBackend {
	t.Helper()
	b, ok := n.a.Backend.(*store.XwalBackend)
	require.True(t, ok)
	return b
}

func forkOf(t *testing.T, n *fedNode, parent string) string {
	t.Helper()
	child, err := n.owner.Fork(callCtx(t), parent, 0, 0, nil, nil)
	require.NoError(t, err)
	return child.Alternative
}

func setMantra(t *testing.T, n *fedNode, client, id, mantra string) error {
	t.Helper()
	_, err := n.ariaAs(client, id, nil).Set(callCtx(t), *rawPatch(map[string]string{"mantra": mantra}), 0)
	return err
}

// A move takes the whole fork tree to the new home under the same ids. The
// old home keeps a forwarding address: a caller there still reaches the
// aria, and its listing shows the tree on the new node.
func TestMoveCarriesTheForkTreeAndTheOldHomeForwards(t *testing.T) {
	a, b := newFedPair(t)
	parent := a.mint()
	require.NoError(t, setMantra(t, a, "probe", parent, `"before the move"`))
	child := forkOf(t, a, parent)
	ctx := callCtx(t)

	resp, err := a.as("probe").Move(ctx, child, b.id)
	require.NoError(t, err)
	require.Equal(t, b.id, resp.Node)
	require.ElementsMatch(t, []string{parent, child}, resp.Moved)
	require.Positive(t, resp.Bytes)

	for _, id := range []string{parent, child} {
		_, ok := b.a.Backend.Node(id)
		require.True(t, ok, "%s did not land on the new home", id)
		_, ok = a.a.Backend.Node(id)
		require.False(t, ok, "%s stayed on the old home", id)
	}
	require.Equal(t, `"before the move"`, mantraOf(t, b, parent))
	n, _ := b.a.Backend.Node(child)
	require.Equal(t, parent, n.Parent, "the fork lost its parent on the new home")

	require.NoError(t, setMantra(t, a, "probe", parent, `"through the old home"`))
	require.Equal(t, `"through the old home"`, mantraOf(t, b, parent))
	require.NoError(t, setMantra(t, a, "probe", child[:8], `"by prefix"`))
	require.Equal(t, `"by prefix"`, mantraOf(t, b, child))

	list, err := a.as("probe").List(ctx)
	require.NoError(t, err)
	nodes := map[string]string{}
	for _, r := range list.Figaros {
		nodes[r.ID] = r.Node
	}
	require.Equal(t, b.id, nodes[parent])
	require.Equal(t, b.id, nodes[child])
}

// A move is refused while any aria of the tree has a turn in flight, not
// only the one named, and nothing leaves.
func TestMoveRefusesALiveTurnAnywhereInTheTree(t *testing.T) {
	a, b := newFedPair(t)
	started := make(chan struct{})
	a.prov = &parkedProvider{started: started}
	parent := a.mint()
	child := forkOf(t, a, parent)
	ctx := callCtx(t)

	_, _, err := a.ariaAs("probe", parent, nil).Qua(ctx, "hold the floor", nil)
	require.NoError(t, err)
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("the turn never started")
	}

	_, err = a.as("probe").Move(ctx, child, b.id)
	require.ErrorContains(t, err, parent+" has a turn in flight")
	for _, id := range []string{parent, child} {
		_, ok := a.a.Backend.Node(id)
		require.True(t, ok)
		_, ok = b.a.Backend.Node(id)
		require.False(t, ok)
	}
	require.NoError(t, setMantra(t, a, "probe", child, `"still here"`))
	require.Equal(t, `"still here"`, mantraOf(t, a, child))
}

// The old home's forwarding address tells nobody more than the aria would:
// a forwarded caller who could not read it hears exactly what it hears for
// an aria that never existed, not where it went.
func TestAMovedAriaIsNotFoundToACallerWhoCouldNotReadIt(t *testing.T) {
	a, b := newFedPair(t)
	id := a.mint()
	ctx := callCtx(t)
	_, err := a.as("probe").Move(ctx, id, b.id)
	require.NoError(t, err)

	d := &peer.Dialer{Members: b.members}
	l, err := d.Open(ctx, a.id, rpc.Passage{Forwarded: true, Bearer: a.issuer.Mint("stranger", time.Hour)}, nil)
	require.NoError(t, err)
	defer l.Close()
	set := func(ref string) error {
		params, _ := json.Marshal(map[string]any{"figaro_id": ref, "patch": rawPatch(map[string]string{"mantra": `"peek"`})})
		_, err := l.Call(ctx, rpc.MethodSet, params)
		return err
	}
	moved, never := set(id), set("0123456789abcdef0123456789abcdef")
	require.Error(t, moved)
	require.Error(t, never)
	require.Equal(t, strings.ReplaceAll(never.Error(), "0123456789abcdef0123456789abcdef", id), moved.Error())
	require.NotContains(t, mantraOf(t, b, id), "peek")
}

// A forwarded request reaching the old home is answered with where the aria
// went, never sent on; an entry node with a stale directory follows that
// answer once.
func TestAStaleDirectoryIsRedirectedOnce(t *testing.T) {
	a, b, c := newFedTrio(t)
	id := a.mint()
	ctx := callCtx(t)

	_, err := c.as("probe").List(ctx)
	require.NoError(t, err)
	_, err = a.as("probe").Move(ctx, id, b.id)
	require.NoError(t, err)

	d := &peer.Dialer{Members: b.members}
	l, err := d.Open(ctx, a.id, rpc.Passage{Forwarded: true, Bearer: a.issuer.Mint("probe", time.Hour)}, nil)
	require.NoError(t, err)
	defer l.Close()
	params, _ := json.Marshal(map[string]any{"figaro_id": id, "patch": rawPatch(map[string]string{"mantra": `"third hop"`})})
	_, err = l.Call(ctx, rpc.MethodSet, params)
	var answered *jkrpc.Error
	require.True(t, errors.As(err, &answered), "%v", err)
	require.Equal(t, rpc.ErrCodeMoved, answered.Code)
	var m rpc.Moved
	require.NoError(t, json.Unmarshal(answered.Data, &m))
	require.Equal(t, rpc.Moved{ID: id, Node: b.id}, m)

	require.NoError(t, setMantra(t, c, "probe", id, `"via c"`))
	require.Equal(t, `"via c"`, mantraOf(t, b, id))
}

// The new home being unreachable is an error naming it, never not found.
func TestAMovedAriaWhoseNewHomeIsDownNamesIt(t *testing.T) {
	a, b := newFedPair(t)
	id := a.mint()
	ctx := callCtx(t)
	_, err := a.as("probe").Move(ctx, id, b.id)
	require.NoError(t, err)

	b.endpointLn.Close()
	err = setMantra(t, a, "probe", id, `"lost"`)
	require.ErrorContains(t, err, "node "+b.id+" is unreachable")
}

// A refused import leaves the aria where it was, served as before.
func TestARefusedMoveLeavesTheAriaHome(t *testing.T) {
	a, b := newFedPair(t)
	id := a.mint()
	ctx := callCtx(t)
	_, err := a.as("stranger").Move(ctx, id, b.id)
	require.Error(t, err)

	_, err = a.as("intruder").Move(ctx, id, b.id)
	require.ErrorContains(t, err, "refused")
	require.NotContains(t, err.Error(), "did not say")

	b.hs.KeepStoreGenerationForTest(store.KnownStoreGeneration() - 1)
	_, err = a.as("probe").Move(ctx, id, b.id)
	require.ErrorContains(t, err, "store generation")
	_, ok := b.a.Backend.Node(id)
	require.False(t, ok)
	require.NoError(t, setMantra(t, a, "probe", id, `"home"`))
	require.Equal(t, `"home"`, mantraOf(t, a, id))
	require.Empty(t, mover(t, a).Moves().Departures())
}

// Moving there and back again: the first home drops its forwarding address
// when the arias return, and serves them locally.
func TestMovingBackReclaimsTheForwardingAddress(t *testing.T) {
	a, b := newFedPair(t)
	id := a.mint()
	ctx := callCtx(t)
	_, err := a.as("probe").Move(ctx, id, b.id)
	require.NoError(t, err)
	_, err = b.as("probe").Move(ctx, id, a.id)
	require.NoError(t, err)

	_, ok := a.a.Backend.Node(id)
	require.True(t, ok)
	require.Empty(t, mover(t, a).Moves().Departures())
	_, gone := mover(t, b).Moves().Tombstone(id)
	require.True(t, gone)
	require.NoError(t, setMantra(t, b, "probe", id, `"back home"`))
	require.Equal(t, `"back home"`, mantraOf(t, a, id))
}

func pendingDeparture(t *testing.T, n *fedNode, id, to, token string) {
	t.Helper()
	be := mover(t, n)
	comp, err := be.Component(id)
	require.NoError(t, err)
	require.NoError(t, be.Moves().Depart(store.Departure{Token: token, To: to, AtMS: 1, Component: comp}))
}

// restart stops the daemon and opens its store again, on the same node
// endpoint address, without starting it: the caller may arrange the store first.
func (n *fedNode) restart() *fedNode {
	t := n.t
	addr := n.endpointLn.Addr().String()
	n.owner.Close()
	n.stop()
	n.a.Shutdown(0)
	n.endpointLn.Close()
	require.NoError(t, n.a.Backend.Close())
	backend, err := store.NewXwalBackend(n.dir+"/arias", 0)
	require.NoError(t, err)
	t.Cleanup(func() { backend.Close() })
	ln, err := net.Listen("tcp", addr)
	require.NoError(t, err)
	return &fedNode{t: t, dir: n.dir, id: backend.NodeID(), issuer: n.issuer, alsoOwners: n.alsoOwners,
		endpointLn: ln, tlsCfg: n.tlsCfg, pendingPeers: n.pendingPeers,
		a: angelus.New(angelus.Config{RuntimeDir: testRuntimeDir(t, n.dir), Backend: backend})}
}

// A move left pending by a crash before the new home heard of it settles
// when the old home starts again: the arias answer as moving until then,
// and stay home after.
func TestAPendingMoveTheNewHomeNeverSawIsCancelled(t *testing.T) {
	a, b := newFedPair(t)
	id := a.mint()
	a = a.restart()
	pendingDeparture(t, a, id, b.id, "00000000000000000000000000000001")
	a.start()

	require.Eventually(t, func() bool {
		return setMantra(t, a, "probe", id, `"settled"`) == nil
	}, 10*time.Second, 50*time.Millisecond)
	require.Equal(t, `"settled"`, mantraOf(t, a, id))
	require.Empty(t, mover(t, a).Moves().Departures())
	_, ok := b.a.Backend.Node(id)
	require.False(t, ok)
}

// commitReturnByHand plays a return's import on the old home up to its
// commit, with no landing, so a test can fault the landing that follows.
func commitReturnByHand(t *testing.T, home, away *store.XwalBackend, from, id, token string) *store.Outbound {
	t.Helper()
	out, err := away.ExportComponent(id, token)
	require.NoError(t, err)
	t.Cleanup(func() { out.Close() })
	digest, err := out.Digest()
	require.NoError(t, err)
	require.NoError(t, home.Moves().Arrive(store.Arrival{Token: token, From: from, IDs: out.TrunkIDs()}))
	g, err := home.BeginImport(token, out.Component)
	require.NoError(t, err)
	for _, f := range out.Files {
		r, err := f.Open()
		require.NoError(t, err)
		data, err := io.ReadAll(r)
		r.Close()
		require.NoError(t, err)
		require.NoError(t, g.Write(f.Node, f.Channel, f.Name, 0, data))
	}
	require.NoError(t, home.CommitImport(g, digest, out.Metas))
	return out
}

// shipByHand plays the old home's half of a move up to the commit, so a test
// can stop the old home between the new home's commit and its own.
func shipByHand(t *testing.T, from, to *fedNode, id, token string, commit bool) {
	t.Helper()
	ctx := callCtx(t)
	out, err := mover(t, from).ExportComponent(id, token)
	require.NoError(t, err)
	defer out.Close()
	d := &peer.Dialer{Members: from.members}
	l, err := d.Open(ctx, to.id, rpc.Passage{Forwarded: true, Bearer: from.issuer.Mint("probe", time.Hour)}, nil)
	require.NoError(t, err)
	defer l.Close()
	call := func(method string, v any) {
		params, _ := json.Marshal(v)
		_, err := l.Call(ctx, method, params)
		require.NoError(t, err, method)
	}
	comp, _ := json.Marshal(out.Component)
	call(rpc.MethodImportBegin, rpc.ImportBeginRequest{Token: token, Component: comp, StoreGeneration: store.KnownStoreGeneration()})
	for _, f := range out.Files {
		r, err := f.Open()
		require.NoError(t, err)
		data, err := io.ReadAll(r)
		r.Close()
		require.NoError(t, err)
		call(rpc.MethodImportChunk, rpc.ImportChunkRequest{Token: token, Node: f.Node, Channel: f.Channel, Name: f.Name, Data: data})
	}
	if !commit {
		return
	}
	digest, err := out.Digest()
	require.NoError(t, err)
	call(rpc.MethodImportCommit, rpc.ImportCommitRequest{Token: token, Digest: digest, Metas: out.Metas})
}

// A crash after the new home committed and before the old home let go: on
// start the old home learns the move landed, drops its copy and forwards.
func TestAPendingMoveTheNewHomeCommittedSettlesForward(t *testing.T) {
	a, b := newFedPair(t)
	id := a.mint()
	require.NoError(t, setMantra(t, a, "probe", id, `"in flight"`))
	const token = "00000000000000000000000000000002"
	pendingDeparture(t, a, id, b.id, token)
	shipByHand(t, a, b, id, token, true)
	a = a.restart()
	a.start()

	require.Eventually(t, func() bool {
		_, ok := a.a.Backend.Node(id)
		return !ok && !a.hs.MovingForTest(id)
	}, 10*time.Second, 50*time.Millisecond, "the old home kept its copy or its hold on the move")
	require.Equal(t, `"in flight"`, mantraOf(t, b, id))
	require.NoError(t, setMantra(t, a, "probe", id, `"forwarded"`))
	require.Equal(t, `"forwarded"`, mantraOf(t, b, id))
}

// The new home died between its commit and the note that the move has landed,
// and the marker of what arrived cannot be read. The old home gets no answer
// it could wake its own copy by.
func TestTheNewHomeDoesNotDisownWhatItCannotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-0 file")
	}
	a, b := newFedPair(t)
	id := a.mint()
	const token = "00000000000000000000000000000004"
	pendingDeparture(t, a, id, b.id, token)
	shipByHand(t, a, b, id, token, true)
	arrival, ok := mover(t, b).Moves().Arrival(token)
	require.True(t, ok)
	arrival.Landed = false
	body, err := json.Marshal(arrival)
	require.NoError(t, err)
	markers, err := filepath.Glob(b.dir + "/arias/ir/*/.node")
	require.NoError(t, err)
	marker := ""
	for _, m := range markers {
		if text, err := os.ReadFile(m); err == nil && strings.Contains(string(text), "trunk="+id+"\n") {
			marker = m
		}
	}
	require.NotEmpty(t, marker)
	require.NoError(t, os.WriteFile(b.dir+"/arias/_moves/in/"+token+".json", body, 0o600))
	require.NoError(t, os.Chmod(marker, 0))
	t.Cleanup(func() { _ = os.Chmod(marker, 0o644) })
	b = b.restart()
	b.start()

	state, err := a.hs.ImportStateForTest(callCtx(t), b.id, token)
	require.ErrorContains(t, err, "cannot be read", "the new home says %q", state)
	_, arriving := mover(t, b).Moves().Arrival(token)
	require.True(t, arriving, "it forgot what arrived")
	require.NoError(t, os.Chmod(marker, 0o644))
	state, err = a.hs.ImportStateForTest(callCtx(t), b.id, token)
	require.NoError(t, err)
	require.Equal(t, rpc.ImportCommitted, state)
}

// An abort the new home never heard (it was down) is asked again later:
// the staged copy there is dropped, and the old home forgets the move.
func TestAnAbortTheNewHomeMissedIsDeliveredLater(t *testing.T) {
	a, b := newFedPair(t)
	id := a.mint()
	const token = "00000000000000000000000000000003"
	pendingDeparture(t, a, id, b.id, token)
	shipByHand(t, a, b, id, token, false)
	require.NoError(t, mover(t, a).Moves().Abort(token))
	require.Contains(t, mover(t, b).PendingImports(), token)
	a = a.restart()
	a.start()

	require.Eventually(t, func() bool {
		return len(mover(t, b).PendingImports()) == 0 && len(mover(t, a).Moves().Departures()) == 0
	}, 10*time.Second, 50*time.Millisecond, "the staged copy outlived the abort")
	_, arriving := mover(t, b).Moves().Arrival(token)
	require.False(t, arriving)
	require.NoError(t, setMantra(t, a, "probe", id, `"home"`))
	require.Equal(t, `"home"`, mantraOf(t, a, id))
}

// A caller at the old home who may not read a moved aria may still be routed
// to its new home, which then refuses it. What the caller sees must be what it
// sees for an id no node ever had, whether or not the old home already knew
// where the aria went.
func TestAMovedAriaHidesItsHome(t *testing.T) {
	a, b := newFedPair(t)
	id := a.mint()
	ctx := callCtx(t)
	_, err := a.as("probe").Move(ctx, id, b.id)
	require.NoError(t, err)

	never := "0123456789abcdef0123456789abcdef"
	set := func(ref string) error {
		_, err := a.ariaAs("stranger", ref, nil).Set(ctx, *rawPatch(map[string]string{"mantra": `"peek"`}), 0)
		return err
	}
	cold, missing := set(id), set(never)
	require.Error(t, cold)
	require.Error(t, missing)
	require.Equal(t, strings.ReplaceAll(missing.Error(), never, id), cold.Error(), "the stranger told a moved aria from a missing one")

	require.NoError(t, setMantra(t, a, "probe", id, `"warm"`), "the owner's call teaches the old home the new one")
	warm := set(id)
	require.Error(t, warm)
	require.Equal(t, strings.ReplaceAll(missing.Error(), never, id), warm.Error(), "forwarding to the new home changed what the stranger hears")
	require.NotContains(t, warm.Error(), b.id)
	require.Contains(t, mantraOf(t, b, id), "warm")
}

// A caller that may kill the root but not a fork it cannot read is refused
// without the fork's id or the policy's reason for it, so the refusal does
// not tell it the fork exists.
func TestMoveNamesNoForkTheCallerCannotRead(t *testing.T) {
	a, b := newFedPair(t)
	parent := a.mint()
	child := forkOf(t, a, parent)
	policy := a.dir + "/policy.toml"
	text, err := os.ReadFile(policy)
	require.NoError(t, err)
	mover := fmt.Sprintf("\n[roles.mover]\npermissions = [\"kill:aria:%s\", \"read:aria:%s\"]\n\n[[bind]]\nrole = \"mover\"\nprincipals = [\"user:stranger@issuer.test.figaro\"]\n", parent, parent)
	require.NoError(t, os.WriteFile(policy, append(text, mover...), 0o600))
	require.NoError(t, a.a.Policies.Reload(policy))

	_, err = a.as("stranger").Move(callCtx(t), parent, b.id)
	require.Error(t, err)
	require.Contains(t, err.Error(), "may not kill")
	require.NotContains(t, err.Error(), child)
	require.NotContains(t, err.Error(), child[:8])
	_, ok := a.a.Backend.Node(child)
	require.True(t, ok, "the fork left")
}

// A crash after the old home's store took its arias back and before it
// recorded the arrival as landed: on start the stale departure for those ids
// neither holds them as moving nor tells their studiers they left.
func TestAReturnBeforeACrashIsNotHeldByItsOldDeparture(t *testing.T) {
	a, b := newFedPair(t)
	id := a.mint()
	_, err := a.as("probe").Move(callCtx(t), id, b.id)
	require.NoError(t, err)
	require.NotEmpty(t, mover(t, a).Moves().Departures())
	a = a.restart()
	const token = "00000000000000000000000000000003"
	home, away := mover(t, a), mover(t, b)
	commitReturnByHand(t, home, away, b.id, id, token)
	a.start()

	require.Eventually(t, func() bool {
		return setMantra(t, a, "probe", id, `"back"`) == nil
	}, 10*time.Second, 50*time.Millisecond, "the returned aria answers as moving")
	require.False(t, a.hs.MovingForTest(id))
	require.Empty(t, mover(t, a).Moves().Departures())
	_, ok := a.a.Backend.Node(id)
	require.True(t, ok, "the old departure let go of the aria that came back")
}

func TestAMoveToANodeKeepingAnOlderStoreIsRefused(t *testing.T) {
	a, b := newFedPair(t)
	id := a.mint()
	b.hs.KeepStoreGenerationForTest(store.KnownStoreGeneration() - 1)
	_, err := a.as("probe").Move(callCtx(t), id, b.id)
	require.Error(t, err)
	require.Contains(t, err.Error(), "store generation")
	_, ok := a.a.Backend.Node(id)
	require.True(t, ok, "the refused move did not leave the aria home")
	require.Empty(t, mover(t, a).Moves().Departures())
	_, ok = b.a.Backend.Node(id)
	require.False(t, ok)
}

// A studier that cannot be told where its form went does not hold the move:
// the old home lets go all the same.
func TestATellThatFailsDoesNotHoldTheMove(t *testing.T) {
	a, b := newFedPair(t)
	id := a.mint()
	a.hs.FailTellingMovedForTest()
	_, err := a.as("probe").Move(callCtx(t), id, b.id)
	require.NoError(t, err)
	_, ok := a.a.Backend.Node(id)
	require.False(t, ok, "a failing tell held the move on the old home")
	require.False(t, a.hs.MovingForTest(id))
	_, ok = b.a.Backend.Node(id)
	require.True(t, ok)
}

func studyDeaths(t *testing.T, be *store.XwalBackend, studier, formID string) (deaths []string, rows []string) {
	t.Helper()
	log, err := be.OpenStudyDeltas(studier)
	require.NoError(t, err)
	for _, e := range log.Read() {
		for _, p := range e.Payload {
			rows = append(rows, string(p))
			var ds map[string]livedoc.FormDelta
			if json.Unmarshal(p, &ds) != nil {
				continue
			}
			if d, ok := ds[formID]; ok && d.Event == livedoc.FormDeleted {
				deaths = append(deaths, string(d.Value))
			}
		}
	}
	return deaths, rows
}

// A studier with no agent running (here: after a restart) is told by a record
// written for it. That record must still carry the death, with the
// destination, and every change since the studier's last record.
func TestADormantStudierIsToldTheMoveWithItsTail(t *testing.T) {
	a, b := newFedPair(t)
	x, w := a.mint(), a.mint()
	be := mover(t, a)
	decl, err := be.StudyForm(w, x, nil)
	require.NoError(t, err)
	be.SetObservedForms(w, decl.Studies)
	log, err := be.OpenFigIR(w)
	require.NoError(t, err)
	e, err := log.Append(arialog.Entry[message.Message]{Payload: message.Message{Role: message.RoleOutput}})
	require.NoError(t, err)
	require.NoError(t, formdelta.RecordDelivered(be, w, log, e))
	a = a.restart()
	a.start()
	be = mover(t, a)
	require.Nil(t, a.a.Registry.Get(w), "the studier must be dormant for this test")
	require.NoError(t, setMantra(t, a, "probe", x, `"the tail"`))

	_, err = a.as("probe").Move(callCtx(t), x, b.id)
	require.NoError(t, err)

	deaths, rows := studyDeaths(t, be, w, x)
	require.Len(t, deaths, 1, "the dormant studier was not told the move exactly once")
	require.Contains(t, deaths[0], b.id)
	require.Contains(t, strings.Join(rows, "\n"), "the tail", "the change made before the move was lost")
}

// A studier whose agent is running is told through its own inbox, once: the
// agent ends the study it holds, and no second record is written for it.
func TestAResidentStudierIsToldTheMoveOnceThroughItsAgent(t *testing.T) {
	a, b := newFedPair(t)
	x, w := a.mint(), a.mint()
	be := mover(t, a)
	_, _, err := a.ariaAs("probe", w, nil).Qua(callCtx(t), "wake", nil)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		f := a.a.Registry.Get(w)
		return f != nil && f.Info().State == "idle"
	}, 10*time.Second, 20*time.Millisecond)
	agent, ok := a.a.Registry.Get(w).(interface {
		Study(formID string, keys []string) ([]string, error)
		StudyList() []string
	})
	require.True(t, ok)
	_, err = agent.Study(x, nil)
	require.NoError(t, err)
	require.Contains(t, agent.StudyList(), x)
	require.NoError(t, setMantra(t, a, "probe", x, `"the tail"`))

	_, err = a.as("probe").Move(callCtx(t), x, b.id)
	require.NoError(t, err)

	deaths, rows := studyDeaths(t, be, w, x)
	require.Len(t, deaths, 1, "the resident studier was not told the move exactly once")
	require.Contains(t, deaths[0], b.id)
	require.Contains(t, strings.Join(rows, "\n"), "the tail")
	require.Same(t, agent, a.a.Registry.Get(w), "the studier stopped being resident")
	require.NotContains(t, agent.StudyList(), x, "the running agent still holds the study of a form that left")
}

// An arrival that never recorded itself as landed (its write failed) is landed
// again at every settle. When the aria has since left once more, landing the
// old arrival must not reclaim the new departure.
func TestAStaleArrivalDoesNotSwallowALaterDeparture(t *testing.T) {
	a, b := newFedPair(t)
	x, w := a.mint(), a.mint()
	ctx := callCtx(t)
	_, err := a.as("probe").Move(ctx, x, b.id)
	require.NoError(t, err)
	_, err = b.as("probe").Move(ctx, x, a.id)
	require.NoError(t, err)
	be := mover(t, a)
	comp, err := be.Component(x)
	require.NoError(t, err)
	require.NoError(t, be.Moves().Arrive(store.Arrival{Token: "00000000000000000000000000000071", From: b.id, Caller: "probe", IDs: comp.TrunkIDs()}))
	decl, err := be.StudyForm(w, x, nil)
	require.NoError(t, err)
	be.SetObservedForms(w, decl.Studies)

	_, err = a.as("probe").Move(ctx, x, b.id)
	require.NoError(t, err)

	_, onA := be.Node(x)
	_, onB := b.a.Backend.Node(x)
	require.False(t, onA, "the old home was never let go: the aria lives on both nodes")
	require.True(t, onB)
	tomb, ok := be.Moves().Tombstone(x)
	require.True(t, ok, "the old home forgot where the aria went")
	require.Equal(t, b.id, tomb.To)
	deaths, _ := studyDeaths(t, be, w, x)
	require.Len(t, deaths, 1, "the studier was not told the move exactly once")
}

// The generation is asked before anything is stopped: a refused move leaves
// the tree as it was, its running agents included.
func TestAMoveRefusedForItsStoreGenerationStopsNothing(t *testing.T) {
	a, b := newFedPair(t)
	id := a.mint()
	_, _, err := a.ariaAs("probe", id, nil).Qua(callCtx(t), "wake", nil)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		f := a.a.Registry.Get(id)
		return f != nil && f.Info().State == "idle"
	}, 10*time.Second, 20*time.Millisecond)
	b.hs.KeepStoreGenerationForTest(store.KnownStoreGeneration() - 1)
	_, err = a.as("probe").Move(callCtx(t), id, b.id)
	require.ErrorContains(t, err, "store generation")
	require.NotNil(t, a.a.Registry.Get(id), "a move refused for the peer's store generation stopped the aria first")
}

// A source that says it keeps a newer store than this node is refused at the
// first import call, before anything is staged.
func TestAnImportFromANewerStoreIsRefusedBeforeAnyWrite(t *testing.T) {
	a, b := newFedPair(t)
	id := a.mint()
	ctx := callCtx(t)
	out, err := mover(t, a).ExportComponent(id, "00000000000000000000000000000072")
	require.NoError(t, err)
	defer out.Close()
	d := &peer.Dialer{Members: a.members}
	l, err := d.Open(ctx, b.id, rpc.Passage{Forwarded: true, Bearer: a.issuer.Mint("probe", time.Hour)}, nil)
	require.NoError(t, err)
	defer l.Close()
	comp, _ := json.Marshal(out.Component)
	params, _ := json.Marshal(rpc.ImportBeginRequest{Token: "00000000000000000000000000000072", Component: comp, StoreGeneration: store.KnownStoreGeneration() + 1})
	_, err = l.Call(ctx, rpc.MethodImportBegin, params)
	require.ErrorContains(t, err, "store generation")
	_, staged := mover(t, b).Moves().Arrival("00000000000000000000000000000072")
	require.False(t, staged, "the refused import recorded an arrival")
}

// A peer that answers the hello without naming its store generation is older
// than the field: the move is refused before anything leaves.
func TestASilentPeerIsRefusedAMove(t *testing.T) {
	a, b := newFedPair(t)
	id := a.mint()
	b.hs.SayNoStoreGenerationForTest()
	_, err := a.as("probe").Move(callCtx(t), id, b.id)
	require.ErrorContains(t, err, "did not say")
	_, ok := a.a.Backend.Node(id)
	require.True(t, ok)
	require.Empty(t, mover(t, a).Moves().Departures())
}

// The old home's store has taken its aria back and the arrival is not yet
// recorded as landed (the window inside the import's commit) when a settle
// runs. The arrival lands before any departure is let go, so the returned aria
// is not taken for one still leaving.
func TestASettleLandsAReturnBeforeLettingGo(t *testing.T) {
	a, b := newFedPair(t)
	id := a.mint()
	_, err := a.as("probe").Move(callCtx(t), id, b.id)
	require.NoError(t, err)
	const token = "00000000000000000000000000000073"
	home, away := mover(t, a), mover(t, b)
	commitReturnByHand(t, home, away, b.id, id, token)

	a.hs.SettleDeparturesForTest(callCtx(t))

	_, here := home.Node(id)
	require.True(t, here, "the settle let go of the aria that had come back")
	require.Empty(t, home.Moves().Departures())
}

// A settle tick reads its departures, then a return commits, then the tick
// lets go of the old departure before the import has recorded its landing.
// The let-go lands the return itself, so the aria that came back is neither
// taken nor told it moved.
func TestALetGoLandsAReturnThatCommittedAfterTheTickBegan(t *testing.T) {
	a, b := newFedPair(t)
	be := mover(t, a)
	x, w := a.mint(), a.mint()
	decl, err := be.StudyForm(w, x, nil)
	require.NoError(t, err)
	be.SetObservedForms(w, decl.Studies)
	_, err = a.as("probe").Move(callCtx(t), x, b.id)
	require.NoError(t, err)
	deps := be.Moves().Departures()
	require.Len(t, deps, 1)
	before, _ := studyDeaths(t, be, w, x)
	const token = "00000000000000000000000000000081"
	commitReturnByHand(t, be, mover(t, b), b.id, x, token)

	require.NoError(t, a.hs.LetGoForTest(deps[0].Token))

	_, here := be.Node(x)
	require.True(t, here, "the old departure let go of the aria that had come back")
	require.False(t, be.Buried(x))
	after, _ := studyDeaths(t, be, w, x)
	require.Len(t, after, len(before), "a studier was told the aria moved while it was here")
}

// When the return's old departures cannot be reclaimed (a failed write), the
// arrival stays unlanded for the next settle, and the old departure is not let
// go over the aria that came back.
func TestAReturnWhoseReclaimFailsIsNotLetGo(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes through a read-only directory")
	}
	a, b := newFedPair(t)
	be := mover(t, a)
	x, w := a.mint(), a.mint()
	studyFor(t, be, w, x)
	_, err := a.as("probe").Move(callCtx(t), x, b.id)
	require.NoError(t, err)
	deps := be.Moves().Departures()
	require.Len(t, deps, 1)
	const token = "00000000000000000000000000000082"
	commitReturnByHand(t, be, mover(t, b), b.id, x, token)
	studyFor(t, be, w, x)
	before, _ := studyDeaths(t, be, w, x)
	outDir := a.dir + "/arias/_moves/out"
	require.NoError(t, os.Chmod(outDir, 0o500))
	t.Cleanup(func() { os.Chmod(outDir, 0o700) })

	require.Error(t, a.hs.LetGoForTest(deps[0].Token))

	requireUntouchedByTheOldDeparture(t, a, be, w, x, before)
	arrival, ok := be.Moves().Arrival(token)
	require.True(t, ok)
	require.False(t, arrival.Landed, "an arrival whose reclaim failed was recorded as landed: it is never retried")
	require.NoError(t, os.Chmod(outDir, 0o700))
	require.NoError(t, a.hs.LetGoForTest(deps[0].Token))
	_, here := be.Node(x)
	require.True(t, here)
	require.Empty(t, be.Moves().Departures())
}

// A node from before the fold names no store generation in its import, or an
// older one: its arias carry stamps this store no longer reads, so the import
// is refused before anything is staged.
func TestAnImportFromAnUnfoldedStoreIsRefused(t *testing.T) {
	for _, gen := range []int{0, store.OldestImportableGeneration - 1} {
		a, b := newFedPair(t)
		id := a.mint()
		ctx := callCtx(t)
		const token = "00000000000000000000000000000074"
		out, err := mover(t, a).ExportComponent(id, token)
		require.NoError(t, err)
		d := &peer.Dialer{Members: a.members}
		l, err := d.Open(ctx, b.id, rpc.Passage{Forwarded: true, Bearer: a.issuer.Mint("probe", time.Hour)}, nil)
		require.NoError(t, err)
		comp, _ := json.Marshal(out.Component)
		params, _ := json.Marshal(rpc.ImportBeginRequest{Token: token, Component: comp, StoreGeneration: gen})
		_, err = l.Call(ctx, rpc.MethodImportBegin, params)
		l.Close()
		out.Close()
		require.ErrorContains(t, err, "upgrade that node")
		_, staged := mover(t, b).Moves().Arrival(token)
		require.False(t, staged, "the refused import recorded an arrival")
		require.Empty(t, mover(t, b).PendingImports(), "the refused import staged a graft")
	}
}

// One return that cannot land holds only the moves of its own arias: another
// aria moves away as usual.
func TestAReturnThatCannotLandHoldsNoOtherMove(t *testing.T) {
	a, b := newFedPair(t)
	be := mover(t, a)
	x, y := a.mint(), a.mint()
	_, err := a.as("probe").Move(callCtx(t), x, b.id)
	require.NoError(t, err)
	deps := be.Moves().Departures()
	require.Len(t, deps, 1)
	w := a.mint()
	const token = "00000000000000000000000000000083"
	commitReturnByHand(t, be, mover(t, b), b.id, x, token)
	studyFor(t, be, w, x)
	before, _ := studyDeaths(t, be, w, x)
	stuck := a.dir + "/arias/_moves/out/" + deps[0].Token + ".json"
	require.NoError(t, os.Remove(stuck))
	require.NoError(t, os.MkdirAll(stuck+"/held", 0o700))
	t.Cleanup(func() { os.RemoveAll(stuck) })

	_, err = a.as("probe").Move(callCtx(t), y, b.id)
	require.NoError(t, err, "a return that cannot land held an unrelated move")
	_, onA := be.Node(y)
	require.False(t, onA)
	_, onB := b.a.Backend.Node(y)
	require.True(t, onB)

	require.Error(t, a.hs.LetGoForTest(deps[0].Token))
	requireUntouchedByTheOldDeparture(t, a, be, w, x, before)
}

func studyFor(t *testing.T, be *store.XwalBackend, studier, formID string) {
	t.Helper()
	decl, err := be.StudyForm(studier, formID, nil)
	require.NoError(t, err)
	be.SetObservedForms(studier, decl.Studies)
}

// requireUntouchedByTheOldDeparture holds that a let-go refused over an aria
// that came back left it as it was: here, unburied, its studier told nothing,
// and open to a new study.
func requireUntouchedByTheOldDeparture(t *testing.T, a *fedNode, be *store.XwalBackend, studier, x string, deathsBefore []string) {
	t.Helper()
	_, here := be.Node(x)
	require.True(t, here, "the old departure was let go over the aria that came back")
	require.False(t, be.Buried(x), "the refused let-go buried the aria that came back")
	after, _ := studyDeaths(t, be, studier, x)
	require.Len(t, after, len(deathsBefore), "the studier was told the aria moved while it was here")
	_, err := be.StudyForm(a.mint(), x, nil)
	require.NoError(t, err, "a new study of the aria that came back was refused")
}

// The old home asks after a return the new home committed but could not
// land (its reclaim failed). The arias are here, so the answer is committed:
// an abandon would drop the arrival and the old home would keep the aria too.
func TestACommittedReturnThatCannotLandIsReportedCommitted(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes through a read-only directory")
	}
	a, b := newFedPair(t)
	be := mover(t, a)
	x := a.mint()
	_, err := a.as("probe").Move(callCtx(t), x, b.id)
	require.NoError(t, err)
	const token = "00000000000000000000000000000084"
	outDir := a.dir + "/arias/_moves/out"
	require.NoError(t, os.Chmod(outDir, 0o500))
	t.Cleanup(func() { os.Chmod(outDir, 0o700) })
	shipByHand(t, b, a, x, token, true)
	arrival, ok := be.Moves().Arrival(token)
	require.True(t, ok)
	require.False(t, arrival.Landed, "the fixture's landing did not fail")

	ctx := callCtx(t)
	d := &peer.Dialer{Members: b.members}
	l, err := d.Open(ctx, a.id, rpc.Passage{}, nil)
	require.NoError(t, err)
	defer l.Close()
	params, _ := json.Marshal(rpc.ImportStatusRequest{Token: token, Abandon: true})
	raw, err := l.Call(ctx, rpc.MethodImportStatus, params)
	require.NoError(t, err)
	var resp rpc.ImportStatusResponse
	require.NoError(t, json.Unmarshal(raw, &resp))
	require.Equal(t, rpc.ImportCommitted, resp.State)
	_, kept := be.Moves().Arrival(token)
	require.True(t, kept, "the committed return's arrival was abandoned")
}

// A start over a return whose landing failed does not hold the aria that came
// back as moving: it lives here, and a later settle lands the return.
func TestAStartOverAFailedLandingHoldsNothing(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes through a read-only directory")
	}
	a, b := newFedPair(t)
	id := a.mint()
	_, err := a.as("probe").Move(callCtx(t), id, b.id)
	require.NoError(t, err)
	a = a.restart()
	const token = "00000000000000000000000000000086"
	home, away := mover(t, a), mover(t, b)
	commitReturnByHand(t, home, away, b.id, id, token)
	outDir := a.dir + "/arias/_moves/out"
	require.NoError(t, os.Chmod(outDir, 0o500))
	t.Cleanup(func() { os.Chmod(outDir, 0o700) })
	a.start()
	require.NotEmpty(t, home.Moves().Departures(), "the fixture's landing at start did not fail")
	require.False(t, a.hs.MovingForTest(id), "a start held the aria that came back as moving")

	require.NoError(t, os.Chmod(outDir, 0o700))
	a.hs.SettleDeparturesForTest(callCtx(t))

	require.Empty(t, home.Moves().Departures())
	require.False(t, a.hs.MovingForTest(id), "the aria that came back is held as moving")
}

// A return whose Reclaim ran and whose Land write failed stays unlanded, and
// the next move of its aria lands it inside its own let-go. That landing keeps
// the outgoing move's claim: a write to the aria and a second move of it are
// refused as moving while the old home lets it go.
func TestALandingInsideALetGoKeepsTheMovesClaim(t *testing.T) {
	a, b := newFedPair(t)
	be, bb := mover(t, a), mover(t, b)
	x := a.mint()
	_, err := a.as("probe").Move(callCtx(t), x, b.id)
	require.NoError(t, err)
	const token = "00000000000000000000000000000091"
	out := commitReturnByHand(t, be, bb, b.id, x, token)
	require.NoError(t, bb.RemoveMoved(out.Component, token, bb.StudiersOfEach(out.Component.TrunkIDs())))
	arrival, ok := be.Moves().Arrival(token)
	require.True(t, ok)
	require.NoError(t, be.Moves().Reclaim(arrival))
	require.Empty(t, be.Moves().Departures())

	var tells int
	var claimed bool
	var setErr, second error
	a.hs.DuringTellForTest(func() {
		tells++
		claimed = a.hs.MovingForTest(x)
		_, setErr = a.ariaAs("probe", x, nil).Set(callCtx(t), *rawPatch(map[string]string{"mantra": `"written during the let-go"`}), 0)
		_, second = a.as("probe").Move(callCtx(t), x, b.id)
	})
	_, err = a.as("probe").Move(callCtx(t), x, b.id)
	require.NoError(t, err)

	require.Equal(t, 1, tells)
	require.True(t, claimed, "the landing of the earlier return released the outgoing move's claim")
	require.Error(t, setErr, "a write to the aria was accepted during its let-go")
	require.ErrorContains(t, second, "moving")
}

// A fork tree came back and committed while its Reclaim failed, then one of
// its forks died before the landing. The aria that is here is still the
// return's: the old departure is not let go over it, its studier is told
// nothing, and once the write works again the return lands and no claim stays.
func TestAReturnMissingAForkStillHoldsItsOldDeparture(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes through a read-only directory")
	}
	a, b := newFedPair(t)
	be, bb := mover(t, a), mover(t, b)
	ctx := callCtx(t)
	x, w := a.mint(), a.mint()
	kid, err := a.as("probe").Fork(ctx, x, 0, 0, nil, nil)
	require.NoError(t, err)
	decl, err := be.StudyForm(w, x, nil)
	require.NoError(t, err)
	be.SetObservedForms(w, decl.Studies)
	_, err = a.as("probe").Move(ctx, x, b.id)
	require.NoError(t, err)
	require.Len(t, be.Moves().Departures(), 1)
	before, _ := studyDeaths(t, be, w, x)
	const token = "00000000000000000000000000000092"
	out := commitReturnByHand(t, be, bb, b.id, x, token)
	require.NoError(t, bb.RemoveMoved(out.Component, token, bb.StudiersOfEach(out.Component.TrunkIDs())))
	outDir := a.dir + "/arias/_moves/out"
	require.NoError(t, os.Chmod(outDir, 0o500))
	t.Cleanup(func() { os.Chmod(outDir, 0o700) })
	if again, err := be.StudyForm(w, x, nil); err == nil {
		be.SetObservedForms(w, again.Studies)
	}
	victim := kid.Alternative
	if victim == "" || victim == x {
		victim = kid.Continuation
	}
	_, err = a.as("probe").Kill(ctx, rpc.KillRequest{FigaroID: victim, Now: true})
	require.NoError(t, err)

	a.hs.SettleDeparturesForTest(ctx)

	_, here := be.Node(x)
	require.True(t, here)
	require.False(t, be.Buried(x), "the old departure buried the aria that came back")
	after, _ := studyDeaths(t, be, w, x)
	require.Len(t, after, len(before), "the studier was told the aria moved while it was here")

	require.NoError(t, os.Chmod(outDir, 0o700))
	a = a.restart()
	a.start()
	be = mover(t, a)
	require.False(t, a.hs.MovingForTest(x), "the aria that came back stays claimed as moving")
	require.Empty(t, be.Moves().Departures())
	_, err = a.as("probe").Form(ctx, x)
	require.NoError(t, err)
}
