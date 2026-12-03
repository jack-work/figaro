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

// A figaro served the shared list because it reads every row must not be
// pushed a row it cannot read when someone else's read refreshes the list:
// every caller served the shared list is placed again before the list moves.
func TestAFollowerOfTheSharedListIsNotPushedARowItCannotRead(t *testing.T) {
	for _, ownerFirst := range []bool{true, false} {
		r := newNarrowRig(t)
		h := r.hs.h
		if ownerFirst {
			openArias(t, h, r.ownerCtx, rpc.FormRequest{})
		}
		f := mintConversation(t, &handlers{angelus: h.angelus})
		grantScopes(t, h, f, "*:aria:"+r.x, "*:aria:"+r.y, "*:aria:"+r.z, "*:aria:self")
		as := authz.WithToolOf(r.ownerCtx, f)
		d := followDeltasAs(t, h, as)
		if w, _ := h.ariasWatchFor(as, rpc.AriasFormID); !w.isShared() {
			t.Fatal("a figaro that reads every row was not served the shared list")
		}
		n := mintConversation(t, &handlers{angelus: h.angelus})
		setMantra(t, h.angelus.Backend, n, "out of scope")
		openArias(t, h, r.ownerCtx, rpc.FormRequest{})
		time.Sleep(300 * time.Millisecond)
		if d.saw(n) {
			t.Fatalf("owner first=%v: the follower was pushed row %s, which it holds no grant on", ownerFirst, n)
		}
	}
}
