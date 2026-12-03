package angelus

import (
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/jkrpc"
)

func grantScopes(t *testing.T, h *handlers, id string, scopes ...string) {
	t.Helper()
	g, _ := json.Marshal(scopes)
	if _, err := h.angelus.Backend.ApplyForm(id, form.Build(form.Snapshot{}, map[string]json.RawMessage{form.ScopesKey: g}, nil)); err != nil {
		t.Fatal(err)
	}
}

func twoSiblingsOnY(t *testing.T) (*narrowRig, *handlers, string, string) {
	t.Helper()
	r := newNarrowRig(t)
	h := r.hs.h
	a := mintConversation(t, &handlers{angelus: h.angelus})
	b := mintConversation(t, &handlers{angelus: h.angelus})
	grantScopes(t, h, a, "*:aria:"+r.y)
	grantScopes(t, h, b, "*:aria:"+r.y)
	if h.ariasKey(authz.WithToolOf(r.ownerCtx, a)) != h.ariasKey(authz.WithToolOf(r.ownerCtx, b)) {
		t.Fatal("two figaros with the same scopes got different @arias keys, so they never share a view")
	}
	return r, h, a, b
}

func TestAWidenedFirstOpenerDoesNotWidenASiblingWithTheSameScopes(t *testing.T) {
	r, h, a, b := twoSiblingsOnY(t)
	openArias(t, h, authz.WithToolOf(r.ownerCtx, a), rpc.FormRequest{})
	grantScopes(t, h, a, "*:aria:"+r.y, "*:aria:"+r.x)
	setMantra(t, h.angelus.Backend, r.x, "poke")
	asB := openArias(t, h, authz.WithToolOf(r.ownerCtx, b), rpc.FormRequest{})
	if holdsRow(asB.Snapshot, r.x) {
		t.Fatal("b holds no grant on x yet sees it: the shared watch evaluated rows with the first opener's current scopes")
	}
	if !holdsRow(asB.Snapshot, r.y) {
		t.Fatal("b lost y, which it holds")
	}
	asA := openArias(t, h, authz.WithToolOf(r.ownerCtx, a), rpc.FormRequest{})
	if !holdsRow(asA.Snapshot, r.x) {
		t.Fatal("the widened opener does not see x after reopening")
	}
}

func TestARevokedFirstOpenerDoesNotNarrowASiblingWithTheSameScopes(t *testing.T) {
	r, h, a, b := twoSiblingsOnY(t)
	openArias(t, h, authz.WithToolOf(r.ownerCtx, a), rpc.FormRequest{})
	grantScopes(t, h, a)
	setMantra(t, h.angelus.Backend, r.y, "poke")
	asB := openArias(t, h, authz.WithToolOf(r.ownerCtx, b), rpc.FormRequest{})
	if !holdsRow(asB.Snapshot, r.y) {
		t.Fatal("b lost y when the first opener was revoked: the shared watch evaluated rows with the opener's current scopes")
	}
	asA := openArias(t, h, authz.WithToolOf(r.ownerCtx, a), rpc.FormRequest{})
	if holdsRow(asA.Snapshot, r.y) {
		t.Fatal("the revoked opener still sees y after reopening")
	}
}

func TestAFollowerWhoseScopesNarrowIsClosedOutOfTheSharedView(t *testing.T) {
	r := newNarrowRig(t)
	h := r.hs.h
	b := mintConversation(t, &handlers{angelus: h.angelus})
	grantScopes(t, h, b, "*:aria:"+r.y, "*:aria:"+r.x)
	server, client := net.Pipe()
	f := &follower{hubs: map[*ariaHub]struct{}{}}
	f.srv = jkrpc.NewServer(jkrpc.NewConn(server), nil)
	t.Cleanup(f.close)
	closed := make(chan string, 4)
	c := jkrpc.NewClient(jkrpc.NewConn(client), func(method string, raw json.RawMessage) {
		if method == rpc.MethodAriaClosed {
			closed <- rpc.AriaOf(raw)
		}
	})
	t.Cleanup(func() { c.Close() })
	ctx := context.WithValue(authz.WithToolOf(r.ownerCtx, b), followerKey{}, f)
	if _, err := h.callerFormMethod(ctx, rpc.AriasFormID, rpc.MethodFollow, nil); err != nil {
		t.Fatal(err)
	}
	w, _ := h.ariasWatchFor(ctx, rpc.AriasFormID)
	grantScopes(t, h, b, "*:aria:"+r.y)
	h.evictChangedMembers(w)
	select {
	case id := <-closed:
		if id != rpc.AriasFormID {
			t.Fatalf("the narrowed follower was closed out of %s, want %s", id, rpc.AriasFormID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a follower whose scopes narrowed stays on the wider shared view")
	}
	if n := w.current().forms[rpc.AriasFormID].hub.Attached(); n != 0 {
		t.Fatalf("the wider view still holds %d followers", n)
	}
}

func TestAPolicyReloadClosesTheOldViewsSoFollowersReopen(t *testing.T) {
	s := ariasStoreOf(t, 3, 1)
	h := s.handlers(t)
	old, _ := h.ariasWatchFor(ownerCtx(), rpc.AriasFormID)
	if err := h.angelus.Policies.Reload(s.policy); err != nil {
		t.Fatal(err)
	}
	fresh, _ := h.ariasWatchFor(ownerCtx(), rpc.AriasFormID)
	if fresh == old {
		t.Fatal("a read after a policy reload reached the view whose scopes were frozen under the old policy")
	}
	h.ariasTick()
	h.arias.mu.Lock()
	defer h.arias.mu.Unlock()
	for _, w := range h.arias.watches {
		if w == old {
			t.Fatal("the tick after a policy reload kept the view frozen under the old policy")
		}
	}
}

func TestAViewKeyedOnAFigaroIdlesOutSoonerThanTheOwnersPager(t *testing.T) {
	r := newNarrowRig(t)
	h := r.hs.h
	owner, _ := h.ariasWatchFor(r.ownerCtx, rpc.AriasFormID)
	tool, _ := h.ariasWatchFor(authz.WithToolOf(r.ownerCtx, r.z), rpc.AriasFormID)
	h.arias.mu.Lock()
	owner.used = time.Now().Add(-time.Minute)
	tool.used = time.Now().Add(-time.Minute)
	h.arias.mu.Unlock()
	h.ariasTick()
	h.arias.mu.Lock()
	defer h.arias.mu.Unlock()
	kept := map[*ariasWatch]bool{}
	for _, w := range h.arias.watches {
		kept[w] = true
	}
	if !kept[owner] {
		t.Fatal("the owner's view idled out after a minute; it resumes the pager across longer gaps")
	}
	if kept[tool] {
		t.Fatal("a view keyed on a figaro's scopes is still held a minute after its last read: each holds a full row copy")
	}
}
