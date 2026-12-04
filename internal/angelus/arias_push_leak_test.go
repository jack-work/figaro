package angelus

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/jkrpc"
)

type deltaFollower struct {
	ctx    context.Context
	f      *follower
	mu     sync.Mutex
	deltas []string
	closed bool
}

func followDeltasAs(t *testing.T, h *handlers, ctx context.Context) *deltaFollower {
	t.Helper()
	server, client := net.Pipe()
	f := &follower{hubs: map[*ariaHub]struct{}{}}
	f.srv = jkrpc.NewServer(jkrpc.NewConn(server), nil)
	t.Cleanup(f.close)
	out := &deltaFollower{ctx: context.WithValue(ctx, followerKey{}, f), f: f}
	c := jkrpc.NewClient(jkrpc.NewConn(client), func(method string, raw json.RawMessage) {
		out.mu.Lock()
		defer out.mu.Unlock()
		switch method {
		case rpc.MethodFormDelta:
			out.deltas = append(out.deltas, string(raw))
		case rpc.MethodAriaClosed:
			out.closed = true
		}
	})
	t.Cleanup(func() { c.Close() })
	if _, err := h.callerFormMethod(out.ctx, rpc.AriasFormID, rpc.MethodFollow, nil); err != nil {
		t.Fatal(err)
	}
	return out
}

func (d *deltaFollower) wasClosed() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.closed
}

func (d *deltaFollower) saw(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, raw := range d.deltas {
		if strings.Contains(raw, id) {
			return true
		}
	}
	return false
}

func sharedFollower(t *testing.T, r *narrowRig, scopes ...string) (string, *deltaFollower) {
	t.Helper()
	h := r.hs.h
	f := mintConversation(t, &handlers{angelus: h.angelus})
	grantScopes(t, h, f, scopes...)
	as := authz.WithToolOf(r.ownerCtx, f)
	d := followDeltasAs(t, h, as)
	if w, _ := h.ariasWatchFor(as, rpc.AriasFormID); !w.isShared() {
		t.Fatalf("figaro %s with %v is not on the shared list", f, scopes)
	}
	return f, d
}

func firstOpenBy(t *testing.T, r *narrowRig, owner bool) {
	t.Helper()
	h := r.hs.h
	if owner {
		openArias(t, h, r.ownerCtx, rpc.FormRequest{})
		return
	}
	g := mintConversation(t, &handlers{angelus: h.angelus})
	grantScopes(t, h, g, "*:aria:"+r.x)
	openArias(t, h, authz.WithToolOf(r.ownerCtx, g), rpc.FormRequest{})
}

// A figaro served the shared list because it reads every row must not be
// pushed a row it cannot read when another caller's first open moves the
// list: every caller served it is placed again before the list moves.
func TestAFollowerOfTheSharedListIsNotPushedARowItCannotRead(t *testing.T) {
	for _, owner := range []bool{true, false} {
		r := newNarrowRig(t)
		_, d := sharedFollower(t, r, "*:aria:"+r.x, "*:aria:"+r.y, "*:aria:"+r.z, "*:aria:self")
		n := mintConversation(t, &handlers{angelus: r.hs.h.angelus})
		setMantra(t, r.hs.h.angelus.Backend, n, "out of scope")
		firstOpenBy(t, r, owner)
		time.Sleep(300 * time.Millisecond)
		if d.saw(n) {
			t.Fatalf("opened by the owner=%v: the follower was pushed row %s, which it holds no grant on", owner, n)
		}
	}
}

// A follower whose scopes were narrowed after it joined the shared list is
// not pushed an update to a row it just lost: its scopes are checked again
// before the list moves, not only at the next tick.
func TestAFollowerWhoseScopesNarrowedIsNotPushedARowItLost(t *testing.T) {
	for _, owner := range []bool{true, false} {
		r := newNarrowRig(t)
		h := r.hs.h
		f, d := sharedFollower(t, r, "*:aria:"+r.x, "*:aria:"+r.y, "*:aria:"+r.z, "*:aria:self")
		grantScopes(t, h, f, "*:aria:"+r.x, "*:aria:self")
		setMantra(t, h.angelus.Backend, r.y, "lost-row-update")
		firstOpenBy(t, r, owner)
		time.Sleep(300 * time.Millisecond)
		if d.saw("lost-row-update") {
			t.Fatalf("opened by the owner=%v: follower %s, narrowed to x, was pushed y's update", owner, f)
		}
	}
}

// A follower narrowed after it joined shares its watch with every other
// figaro of its old scopes. When one of those opens @arias, the list moves
// for the whole watch, so the opener's own watch is checked for changed
// members too, not only the others'.
func TestANarrowedMemberIsNotPushedARowWhenAFigaroOfItsOldScopesOpens(t *testing.T) {
	for i := range 9 {
		r := newNarrowRig(t)
		h := r.hs.h
		openArias(t, h, r.ownerCtx, rpc.FormRequest{})
		f := mintConversation(t, &handlers{angelus: h.angelus})
		grantScopes(t, h, f, "*:*")
		other := mintConversation(t, &handlers{angelus: h.angelus})
		grantScopes(t, h, other, "*:*")
		as := authz.WithToolOf(r.ownerCtx, f)
		d := followDeltasAs(t, h, as)
		if w, _ := h.ariasWatchFor(as, rpc.AriasFormID); !w.isShared() {
			t.Fatal("a figaro with every scope was not served the shared list")
		}
		grantScopes(t, h, f, "*:aria:"+r.y)
		n := mintConversation(t, &handlers{angelus: h.angelus})
		setMantra(t, h.angelus.Backend, n, "new row")
		switch i % 3 {
		case 0:
			openArias(t, h, authz.WithToolOf(r.ownerCtx, other), rpc.FormRequest{})
		case 1:
			openArias(t, h, r.ownerCtx, rpc.FormRequest{})
		default:
			followDeltasAs(t, h, authz.WithToolOf(r.ownerCtx, other))
		}
		time.Sleep(120 * time.Millisecond)
		if d.saw(n) {
			t.Fatalf("round %d (shape %d): the narrowed member was pushed the new row", i, i%3)
		}
	}
}

// The tick checks the callers of the shared list against its rows before it
// moves the list, not after: a follower that cannot read a new row is closed
// out and is never pushed the row.
func TestTheTickClosesAFollowerOutBeforeItPushesARowItCannotRead(t *testing.T) {
	r := newNarrowRig(t)
	h := r.hs.h
	_, d := sharedFollower(t, r, "*:aria:"+r.x, "*:aria:"+r.y, "*:aria:"+r.z, "*:aria:self")
	followDeltasAs(t, h, r.ownerCtx)
	n := mintConversation(t, &handlers{angelus: h.angelus})
	setMantra(t, h.angelus.Backend, n, "new row")
	h.ariasTick()
	time.Sleep(200 * time.Millisecond)
	if !d.wasClosed() {
		t.Fatal("the tick left a follower that cannot read a new row on the shared list")
	}
	if d.saw(n) {
		t.Fatal("the tick pushed the new row before it closed out the follower that cannot read it")
	}
}

// The tick checks the members of a caller's own list before it moves that
// list: a member whose scopes were narrowed is closed out before an update to
// a row it lost goes out.
func TestTheTickClosesANarrowedMemberOutBeforeItMovesItsOwnList(t *testing.T) {
	r := newNarrowRig(t)
	h := r.hs.h
	f := mintConversation(t, &handlers{angelus: h.angelus})
	grantScopes(t, h, f, "*:aria:"+r.x, "*:aria:"+r.y)
	as := authz.WithToolOf(r.ownerCtx, f)
	d := followDeltasAs(t, h, as)
	if w, _ := h.ariasWatchFor(as, rpc.AriasFormID); w.isShared() {
		t.Fatal("a figaro reading two rows was served the shared list")
	}
	grantScopes(t, h, f, "*:aria:"+r.y)
	setMantra(t, h.angelus.Backend, r.x, "update to a lost row")
	h.ariasTick()
	time.Sleep(200 * time.Millisecond)
	if d.saw("update to a lost row") {
		t.Fatal("the tick moved the list before it closed out the member that lost the row")
	}
	if !d.wasClosed() {
		t.Fatal("the narrowed member is still on its old list")
	}
}

// A follow checks the members of the watch it joins: a member narrowed since
// it joined is closed out when another figaro of its old scopes follows.
func TestAFollowClosesOutAMemberOfItsWatchWhoseScopesChanged(t *testing.T) {
	r := newNarrowRig(t)
	h := r.hs.h
	f := mintConversation(t, &handlers{angelus: h.angelus})
	grantScopes(t, h, f, "*:*")
	d := followDeltasAs(t, h, authz.WithToolOf(r.ownerCtx, f))
	grantScopes(t, h, f, "*:aria:"+r.y)
	other := mintConversation(t, &handlers{angelus: h.angelus})
	grantScopes(t, h, other, "*:*")
	followDeltasAs(t, h, authz.WithToolOf(r.ownerCtx, other))
	time.Sleep(200 * time.Millisecond)
	if !d.wasClosed() {
		t.Fatal("a follow left a member whose scopes changed on the watch it joined")
	}
}

// A follow places its watch before joining: a figaro that could read every
// row when it opened, and cannot read one that arrived since, joins a list of
// its own, never the shared list.
func TestAFollowJoinsTheListItsCallerMayReadNow(t *testing.T) {
	r := newNarrowRig(t)
	h := r.hs.h
	f := mintConversation(t, &handlers{angelus: h.angelus})
	grantScopes(t, h, f, "*:aria:"+r.x, "*:aria:"+r.y, "*:aria:"+r.z, "*:aria:self")
	as := authz.WithToolOf(r.ownerCtx, f)
	openArias(t, h, as, rpc.FormRequest{})
	mintConversation(t, &handlers{angelus: h.angelus})
	d := followDeltasAs(t, h, as)
	if h.sharedView().holds(d.f) {
		t.Fatal("a figaro that cannot read a row that arrived since its open joined the shared list")
	}
}

// A follow that finds its watch gone when it takes the lock (the tick drops a
// watch on a policy reload or when its caller may no longer watch) takes the
// current watch instead, so its follower is on a watch the tick rechecks.
func TestAFollowWhoseWatchWasDroppedJoinsTheCurrentOne(t *testing.T) {
	r := newNarrowRig(t)
	h := r.hs.h
	openArias(t, h, r.ownerCtx, rpc.FormRequest{})
	f := mintConversation(t, &handlers{angelus: h.angelus})
	grantScopes(t, h, f, "*:*")
	as := authz.WithToolOf(r.ownerCtx, f)
	old, _ := h.ariasWatchFor(as, rpc.AriasFormID)
	h.ariasShared.moving.Lock()
	joined := make(chan *deltaFollower)
	go func() { joined <- followDeltasAs(t, h, as) }()
	time.Sleep(100 * time.Millisecond)
	h.arias.mu.Lock()
	delete(h.arias.watches, old.key)
	h.arias.mu.Unlock()
	old.close()
	h.ariasShared.moving.Unlock()
	d := <-joined
	grantScopes(t, h, f, "*:aria:"+r.y)
	n := mintConversation(t, &handlers{angelus: h.angelus})
	setMantra(t, h.angelus.Backend, n, "after the narrowing")
	other := mintConversation(t, &handlers{angelus: h.angelus})
	grantScopes(t, h, other, "*:*")
	for range 3 {
		openArias(t, h, authz.WithToolOf(r.ownerCtx, other), rpc.FormRequest{})
		h.ariasTick()
		time.Sleep(100 * time.Millisecond)
	}
	if d.saw(n) {
		t.Fatal("a follower that joined a dropped watch was never rechecked and was pushed a row it lost")
	}
}
