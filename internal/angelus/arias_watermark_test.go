package angelus

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/jkrpc"
)

func forgetWatches(h *handlers) {
	h.arias.mu.Lock()
	h.arias.watches = map[string]*ariasWatch{}
	h.arias.mu.Unlock()
}

type closedFollower struct {
	ctx    context.Context
	closed chan string
}

func followAs(t *testing.T, h *handlers, ctx context.Context) closedFollower {
	t.Helper()
	server, client := net.Pipe()
	f := &follower{hubs: map[*ariaHub]struct{}{}}
	f.srv = jkrpc.NewServer(jkrpc.NewConn(server), nil)
	t.Cleanup(f.close)
	out := closedFollower{ctx: context.WithValue(ctx, followerKey{}, f), closed: make(chan string, 8)}
	c := jkrpc.NewClient(jkrpc.NewConn(client), func(method string, raw json.RawMessage) {
		if method == rpc.MethodAriaClosed {
			out.closed <- rpc.AriaOf(raw)
		}
	})
	t.Cleanup(func() { c.Close() })
	if _, err := h.callerFormMethod(out.ctx, rpc.AriasFormID, rpc.MethodFollow, nil); err != nil {
		t.Fatal(err)
	}
	return out
}

func (c closedFollower) wasClosed(within time.Duration) bool {
	select {
	case id := <-c.closed:
		return id == rpc.AriasFormID
	case <-time.After(within):
		return false
	}
}

// The watermark outlives the view that handed it out: a pager that closed the
// list and comes back after its view was dropped still names a version the
// daemon can answer with only what changed.
func TestAReopenAfterTheViewWasDroppedGetsOnlyTheRowsChangedSince(t *testing.T) {
	s := ariasStoreOf(t, 6, 2)
	h := s.handlers(t)
	held := openArias(t, h, ownerCtx(), rpc.FormRequest{})
	forgetWatches(h)
	setMantra(t, s.backend, s.live[2], "changed while closed")
	again := openArias(t, h, ownerCtx(), rpc.FormRequest{Since: held.Version, Incarnation: held.Incarnation})
	if !again.Delta || again.Incarnation != held.Incarnation {
		t.Fatalf("a reopen after the view was dropped got delta=%v incarnation=%d, want a delta in %d", again.Delta, again.Incarnation, held.Incarnation)
	}
	keys := patchedIDs(t, again)
	if len(keys) != 1 {
		t.Fatalf("one changed mantra came back as %v, want that one key", keys)
	}
	for k := range keys {
		if !strings.HasSuffix(k, ".mantra") {
			t.Fatalf("the delta touched %s, want a mantra", k)
		}
	}
}

// A figaro that reads every row is served the daemon's one list, with the
// owner's watermark: a reopen as that figaro after its view was dropped is a
// delta too.
func TestAFigaroThatReadsEveryRowSharesTheDaemonsList(t *testing.T) {
	s := ariasStoreOf(t, 6, 2)
	h := s.handlers(t)
	owner := openArias(t, h, ownerCtx(), rpc.FormRequest{})
	as := authz.WithToolOf(ownerCtx(), s.live[0])
	tool := openArias(t, h, as, rpc.FormRequest{})
	if tool.Incarnation != owner.Incarnation || tool.Version != owner.Version {
		t.Fatalf("a figaro that reads every row got (%d, %d), the owner (%d, %d): it built a list of its own", tool.Incarnation, tool.Version, owner.Incarnation, owner.Version)
	}
	forgetWatches(h)
	setMantra(t, s.backend, s.live[4], "poke")
	again := openArias(t, h, as, rpc.FormRequest{Since: tool.Version, Incarnation: tool.Incarnation})
	if !again.Delta {
		t.Fatal("a figaro reopening the shared list after its view was dropped got the whole list")
	}
}

// Two figaros whose scopes differ only in what they may do, not in what they
// may read, see the same rows; they share one view instead of building one
// each.
func TestFigarosWhoseScopesDifferOnlyBeyondReadingShareAView(t *testing.T) {
	r := newNarrowRig(t)
	h := r.hs.h
	a := mintConversation(t, &handlers{angelus: h.angelus})
	b := mintConversation(t, &handlers{angelus: h.angelus})
	grantScopes(t, h, a, "read:aria:"+r.y)
	grantScopes(t, h, b, "read:aria:"+r.y, "send:aria:"+r.x)
	asA, asB := authz.WithToolOf(r.ownerCtx, a), authz.WithToolOf(r.ownerCtx, b)
	if h.ariasKey(asA) != h.ariasKey(asB) {
		t.Fatal("two figaros that may read the same rows got different @arias keys because one may also send: each builds its own view")
	}
}

// Ten figaros with ten different scope sets, all of which read every row,
// cost the daemon one list between them.
func TestTenFigarosThatReadEveryRowCostOneList(t *testing.T) {
	s := ariasStoreOf(t, 12, 3)
	h := s.handlers(t)
	ids := distinctScopes(t, s, 10)
	shared := map[*ariasView]bool{}
	for _, id := range ids {
		openArias(t, h, authz.WithToolOf(ownerCtx(), id), rpc.FormRequest{})
		w, _ := h.ariasWatchFor(authz.WithToolOf(ownerCtx(), id), rpc.AriasFormID)
		shared[w.current()] = true
	}
	if len(shared) != 1 {
		t.Fatalf("ten figaros that read every row hold %d views, want the daemon's one", len(shared))
	}
}

// A figaro served the daemon's list that stops being able to read one of its
// rows leaves it on the next tick: its follower is closed and its next read
// is a list of its own without that row.
func TestAFigaroThatLosesARowLeavesTheSharedList(t *testing.T) {
	r := newNarrowRig(t)
	h := r.hs.h
	b := mintConversation(t, &handlers{angelus: h.angelus})
	grantScopes(t, h, b, "*:aria:"+r.x, "*:aria:"+r.y, "*:aria:"+r.z, "*:aria:"+b)
	as := authz.WithToolOf(r.ownerCtx, b)
	f := followAs(t, h, as)
	w, _ := h.ariasWatchFor(as, rpc.AriasFormID)
	if !w.isShared() {
		t.Fatal("a figaro that reads every row was not served the daemon's list")
	}
	stranger := mintConversation(t, &handlers{angelus: h.angelus})
	h.ariasTick()
	if !f.wasClosed(5 * time.Second) {
		t.Fatal("a figaro that cannot read a new row still follows the daemon's list, which shows it")
	}
	if holdsRow(openArias(t, h, as, rpc.FormRequest{}).Snapshot, stranger) {
		t.Fatal("the figaro's own list shows a row it cannot read")
	}
	if !holdsRow(openArias(t, h, r.ownerCtx, rpc.FormRequest{}).Snapshot, stranger) {
		t.Fatal("the owner's list lost the new row when another figaro left it")
	}
}

// A scope edit reaches an open list on the next tick, not at the minute's
// reconcile: the edit is a form write, the journal marks it, and every tick
// that sees a mark rechecks each follower's scopes.
func TestAFollowerWhoseScopesChangeIsClosedOnTheNextTick(t *testing.T) {
	r := newNarrowRig(t)
	h := r.hs.h
	b := mintConversation(t, &handlers{angelus: h.angelus})
	grantScopes(t, h, b, "*:aria:"+r.y, "*:aria:"+r.x)
	f := followAs(t, h, authz.WithToolOf(r.ownerCtx, b))
	grantScopes(t, h, b, "*:aria:"+r.y)
	h.ariasTick()
	if !f.wasClosed(5 * time.Second) {
		t.Fatal("a follower whose scopes narrowed still follows the wider view after a tick")
	}
}

// A figaro served the shared list holds no copy of it, so its watch is kept
// as long as the owner's pager's: one that opens the list again a minute
// later checks only the rows changed since, not all of them. A figaro with a
// list of its own still lets it go after 30 s.
func TestAFigaroOnTheSharedListKeepsItsWatchAndChecksOnlyChangedRows(t *testing.T) {
	s := ariasStoreOf(t, 40, 2)
	h := s.handlers(t)
	as := authz.WithToolOf(ownerCtx(), s.live[0])
	openArias(t, h, as, rpc.FormRequest{})
	w, _ := h.ariasWatchFor(as, rpc.AriasFormID)
	h.arias.mu.Lock()
	w.used = time.Now().Add(-time.Minute)
	h.arias.mu.Unlock()
	h.ariasTick()
	setMantra(t, s.backend, s.live[5], "changed while away")
	openArias(t, h, as, rpc.FormRequest{})
	again, _ := h.ariasWatchFor(as, rpc.AriasFormID)
	if again != w {
		t.Fatal("a figaro on the shared list lost its watch a minute after its last read")
	}
	again.mu.Lock()
	checked, shared := again.checked, again.shared
	again.mu.Unlock()
	if !shared {
		t.Fatal("the reopened figaro was not served the shared list")
	}
	if checked > 2 {
		t.Fatalf("the reopened figaro checked %d rows, want only the one that changed", checked)
	}
}

// The shared list goes only to readers that read every row: a figaro that
// reads all rows but one, or only a few, keeps a list of its own, whether it
// opens first, after the owner, or again after its watch was dropped.
func TestAReaderThatCannotReadEveryRowIsNeverServedTheSharedList(t *testing.T) {
	r := newNarrowRig(t)
	h := r.hs.h
	most := mintConversation(t, &handlers{angelus: h.angelus})
	grantScopes(t, h, most, "*:aria:"+r.x, "*:aria:"+r.y, "*:aria:self")
	few := r.z
	for round := range 3 {
		if round == 1 {
			openArias(t, h, r.ownerCtx, rpc.FormRequest{})
		}
		if round == 2 {
			forgetWatches(h)
		}
		for name, id := range map[string]string{"all rows but one": most, "a few rows": few} {
			as := authz.WithToolOf(r.ownerCtx, id)
			resp := openArias(t, h, as, rpc.FormRequest{})
			w, _ := h.ariasWatchFor(as, rpc.AriasFormID)
			if w.isShared() {
				t.Fatalf("round %d: a figaro reading %s was served the shared list", round, name)
			}
			if holdsRow(resp.Snapshot, r.z) && id == most {
				t.Fatalf("round %d: a figaro without a grant on z sees it", round)
			}
		}
	}
}

type slowListing struct {
	*store.XwalBackend
	slow atomic.Bool
}

func (s *slowListing) UnreapedConversations() []store.NodeView {
	if s.slow.Load() {
		time.Sleep(600 * time.Millisecond)
	}
	return s.XwalBackend.UnreapedConversations()
}

// The minute's whole relist is the tick's: it builds it before taking the
// lock opens and follows wait on, and an open leaves it to the tick unless
// the tick has missed two minutes, so an open during a slow relist is not
// held for it.
func TestAnOpenDoesNotWaitForTheTicksWholeRelist(t *testing.T) {
	s := ariasStoreOf(t, 12, 3)
	h := s.handlers(t)
	slow := &slowListing{XwalBackend: s.backend}
	h.angelus.Backend = slow
	followAs(t, h, ownerCtx())
	openArias(t, h, ownerCtx(), rpc.FormRequest{})
	h.ariasShared.mu.Lock()
	h.ariasShared.fullAt = time.Now().Add(-3 * ariasReconcile / 2)
	h.ariasShared.mu.Unlock()
	slow.slow.Store(true)
	ticked := make(chan struct{})
	go func() { h.ariasTick(); close(ticked) }()
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	openArias(t, h, authz.WithToolOf(ownerCtx(), s.live[3]), rpc.FormRequest{})
	if waited := time.Since(start); waited > 300*time.Millisecond {
		t.Fatalf("an open during the tick's whole relist took %v: it waited for the relist", waited)
	}
	<-ticked
}

func sharedHolds(h *handlers, id string) bool {
	s := &h.ariasShared
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.rows[id]
	return ok
}

// The tick's whole relist is built before it takes the lock; a row an open
// patched in while it was built must not vanish when the relist is swapped
// in. A relist built before the list moved is dropped.
func TestTheTicksRelistDoesNotRewindARowAnOpenPatchedIn(t *testing.T) {
	r := newNarrowRig(t)
	h := r.hs.h
	openArias(t, h, r.ownerCtx, rpc.FormRequest{})
	s := &h.ariasShared
	s.mu.Lock()
	s.fullAt = time.Now().Add(-3 * ariasReconcile / 2)
	s.mu.Unlock()
	pre := h.prelistIfDue()
	if pre == nil {
		t.Fatal("the relist was not due")
	}
	x := mintConversation(t, &handlers{angelus: h.angelus})
	h.refreshShared(false)
	if !sharedHolds(h, x) {
		t.Fatal("the open did not patch the new row in")
	}
	h.refreshSharedFrom(false, pre)
	if !sharedHolds(h, x) {
		t.Fatal("swapping in a relist built before the open dropped the row the open patched in")
	}
}

// Under churn, a change on every tick, the tick's relist still lands: it is
// swapped in and the changes made while it was built are replayed in the same
// step, instead of the relist being thrown away and redone under the lock.
func TestUnderChurnTheTicksRelistLandsWithoutListingUnderTheLock(t *testing.T) {
	s := ariasStoreOf(t, 12, 3)
	h := s.handlers(t)
	counter := &enumerations{XwalBackend: s.backend}
	h.angelus.Backend = counter
	openArias(t, h, ownerCtx(), rpc.FormRequest{})
	sh := &h.ariasShared
	sh.mu.Lock()
	stale := time.Now().Add(-3 * ariasReconcile / 2)
	sh.fullAt = stale
	sh.mu.Unlock()
	landed := false
	for tick := range 2 {
		pre := h.prelistIfDue()
		if pre == nil {
			t.Fatalf("tick %d: the relist was not built though it was due", tick)
		}
		mantra := fmt.Sprintf("churn %d", tick)
		setMantra(t, s.backend, s.live[tick], mantra)
		before := counter.n.Load()
		sh.moving.Lock()
		h.refreshSharedFrom(false, pre)
		sh.moving.Unlock()
		if counter.n.Load() != before {
			t.Fatalf("tick %d listed every row under the lock", tick)
		}
		sh.mu.Lock()
		landed = sh.fullAt.After(stale)
		row := sh.rows[s.live[tick]]
		sh.mu.Unlock()
		if landed && row.Mantra != mantra {
			t.Fatalf("tick %d: the relist landed without the change made while it was built (mantra %q)", tick, row.Mantra)
		}
		if landed {
			break
		}
	}
	if !landed {
		t.Fatal("under a change per tick the relist did not land within two ticks")
	}
}
