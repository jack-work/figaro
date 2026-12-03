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
	mu     sync.Mutex
	deltas []string
}

func followDeltasAs(t *testing.T, h *handlers, ctx context.Context) *deltaFollower {
	t.Helper()
	server, client := net.Pipe()
	f := &follower{hubs: map[*ariaHub]struct{}{}}
	f.srv = jkrpc.NewServer(jkrpc.NewConn(server), nil)
	t.Cleanup(f.close)
	out := &deltaFollower{ctx: context.WithValue(ctx, followerKey{}, f)}
	c := jkrpc.NewClient(jkrpc.NewConn(client), func(method string, raw json.RawMessage) {
		if method == rpc.MethodFormDelta {
			out.mu.Lock()
			out.deltas = append(out.deltas, string(raw))
			out.mu.Unlock()
		}
	})
	t.Cleanup(func() { c.Close() })
	if _, err := h.callerFormMethod(out.ctx, rpc.AriasFormID, rpc.MethodFollow, nil); err != nil {
		t.Fatal(err)
	}
	return out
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
