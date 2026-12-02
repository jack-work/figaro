package angelus

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/store"
	"github.com/jack-work/jkrpc"
)

type enumerations struct {
	*store.XwalBackend
	n atomic.Int32
}

func (e *enumerations) Conversations() []store.NodeView {
	e.n.Add(1)
	return e.XwalBackend.Conversations()
}

func (e *enumerations) UnreapedConversations() []store.NodeView {
	e.n.Add(1)
	return e.XwalBackend.UnreapedConversations()
}

func holdsRow(snap form.Snapshot, id string) bool {
	for k, v := range snap.All() {
		if strings.HasSuffix(k, ".id") && strings.Trim(string(v), `"`) == id {
			return true
		}
	}
	return false
}

type readsByID struct {
	*store.XwalBackend
	mu    sync.Mutex
	reads map[string]int
}

func (r *readsByID) note(id string) {
	r.mu.Lock()
	if r.reads == nil {
		r.reads = map[string]int{}
	}
	r.reads[id]++
	r.mu.Unlock()
}

func (r *readsByID) Meta(id string) (*store.AriaMeta, error) {
	r.note(id)
	return r.XwalBackend.Meta(id)
}

func (r *readsByID) LastTS(id string) int64 {
	r.note(id)
	return r.XwalBackend.LastTS(id)
}

func (r *readsByID) readOf(ids []string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, id := range ids {
		n += r.reads[id]
	}
	return n
}

func TestOpeningAriasReadsNoReapedConversation(t *testing.T) {
	s := ariasStoreOf(t, 5, 40)
	all := map[string]bool{}
	for _, n := range s.backend.Conversations() {
		all[n.ID] = true
	}
	for _, id := range s.live {
		delete(all, id)
	}
	var reaped []string
	for id := range all {
		reaped = append(reaped, id)
	}
	h := s.handlers(t)
	h.angelus.fanoutCounts()
	reads := &readsByID{XwalBackend: s.backend}
	h.angelus.Backend = reads
	resp := openArias(t, h, ownerCtx(), rpc.FormRequest{})
	if n := reads.readOf(reaped); n != 0 {
		t.Fatalf("opening @arias read %d sidecars or log heads of the %d reaped conversations it does not show", n, len(reaped))
	}
	if reads.readOf(s.live) == 0 {
		t.Fatal("opening @arias read nothing of the live conversations it shows")
	}
	for _, id := range s.live {
		if !holdsRow(resp.Snapshot, id) {
			t.Fatalf("live conversation %s missing from @arias", id)
		}
	}
	for _, id := range reaped {
		if holdsRow(resp.Snapshot, id) {
			t.Fatalf("reaped conversation %s shown in @arias", id)
		}
	}
}

func TestTenFigarosOpeningAriasListTheStoreOnce(t *testing.T) {
	s := ariasStoreOf(t, 12, 3)
	h := s.handlers(t)
	counter := &enumerations{XwalBackend: s.backend}
	h.angelus.Backend = counter
	for _, id := range s.live[:10] {
		openArias(t, h, authz.WithToolOf(ownerCtx(), id), rpc.FormRequest{})
	}
	if n := counter.n.Load(); n != 1 {
		t.Fatalf("ten figaros opening @arias listed the store %d times, want once", n)
	}
}

func TestANarrowedFigaroSeesOnlyItsGrantsInTheSharedList(t *testing.T) {
	r := newNarrowRig(t)
	h := r.hs.h
	owner := openArias(t, h, r.ownerCtx, rpc.FormRequest{})
	for _, id := range []string{r.x, r.y, r.z} {
		if !holdsRow(owner.Snapshot, id) {
			t.Fatalf("the owner's @arias lacks %s", id)
		}
	}
	narrowed := openArias(t, h, authz.WithToolOf(r.ownerCtx, r.z), rpc.FormRequest{})
	if holdsRow(narrowed.Snapshot, r.x) {
		t.Fatal("a figaro granted only y and itself sees x in @arias: the shared list leaked past its scopes")
	}
	if !holdsRow(narrowed.Snapshot, r.y) || !holdsRow(narrowed.Snapshot, r.z) {
		t.Fatal("a figaro granted y and itself does not see them in @arias")
	}
	again := openArias(t, h, r.ownerCtx, rpc.FormRequest{})
	if !holdsRow(again.Snapshot, r.x) {
		t.Fatal("the owner lost x after a narrowed figaro opened @arias")
	}
}

func patchedIDs(t *testing.T, resp rpc.FormResponse) map[string]bool {
	t.Helper()
	ids := map[string]bool{}
	for _, p := range resp.Patches {
		for _, e := range p.Patch.Entries() {
			if strings.HasSuffix(e.Key, ".id") {
				continue
			}
			ids[e.Key] = true
		}
	}
	return ids
}

func TestAReopenWithItsIncarnationGetsOnlyTheRowsChangedSince(t *testing.T) {
	s := ariasStoreOf(t, 6, 2)
	h := s.handlers(t)
	held := openArias(t, h, ownerCtx(), rpc.FormRequest{})
	if held.Incarnation == 0 {
		t.Fatal("an @arias read carries no incarnation, so a client cannot tell a resumable version from a new form")
	}
	setMantra(t, s.backend, s.live[3], "changed since")
	again := openArias(t, h, ownerCtx(), rpc.FormRequest{Since: held.Version, Incarnation: held.Incarnation})
	if !again.Delta || again.Incarnation != held.Incarnation {
		t.Fatalf("a reopen naming its incarnation got delta=%v incarnation=%d, want the delta in %d", again.Delta, again.Incarnation, held.Incarnation)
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
	stranger := openArias(t, h, ownerCtx(), rpc.FormRequest{Since: held.Version, Incarnation: held.Incarnation + 1})
	if stranger.Delta {
		t.Fatal("a version from another incarnation was answered with a delta")
	}
	bare := openArias(t, h, ownerCtx(), rpc.FormRequest{Since: held.Version})
	if bare.Delta {
		t.Fatal("a since with no incarnation, as an older client sends, was answered with a delta")
	}
}

func TestAPolicyReloadGivesAFullSnapshotNeverADelta(t *testing.T) {
	s := ariasStoreOf(t, 4, 1)
	h := s.handlers(t)
	held := openArias(t, h, ownerCtx(), rpc.FormRequest{})
	if err := h.angelus.Policies.Reload(s.policy); err != nil {
		t.Fatal(err)
	}
	again := openArias(t, h, ownerCtx(), rpc.FormRequest{Since: held.Version, Incarnation: held.Incarnation})
	if again.Delta {
		t.Fatal("after a policy reload a client holding the old incarnation got a delta")
	}
	if again.Incarnation <= held.Incarnation {
		t.Fatalf("the incarnation went from %d to %d across a policy reload, want it to grow", held.Incarnation, again.Incarnation)
	}
	for _, id := range s.live {
		if !holdsRow(again.Snapshot, id) {
			t.Fatalf("the snapshot after a reload lacks %s", id)
		}
	}
}

func TestARestartedDaemonAnswersAnOldVersionWithASnapshot(t *testing.T) {
	s := ariasStoreOf(t, 3, 1)
	held := openArias(t, s.handlers(t), ownerCtx(), rpc.FormRequest{})
	again := openArias(t, s.handlers(t), ownerCtx(), rpc.FormRequest{Since: held.Version, Incarnation: held.Incarnation})
	if again.Delta || again.Incarnation == held.Incarnation {
		t.Fatalf("a new daemon answered (%d, %d) with delta=%v in incarnation %d", held.Incarnation, held.Version, again.Delta, again.Incarnation)
	}
}

func TestAriasDeltasCarryTheIncarnationTheirReadsDo(t *testing.T) {
	s := ariasStoreOf(t, 3, 1)
	h := s.handlers(t)
	server, client := net.Pipe()
	f := &follower{hubs: map[*ariaHub]struct{}{}}
	f.srv = jkrpc.NewServer(jkrpc.NewConn(server), nil)
	t.Cleanup(f.close)
	deltas := make(chan rpc.FormDelta, 16)
	c := jkrpc.NewClient(jkrpc.NewConn(client), func(method string, raw json.RawMessage) {
		var d rpc.FormDelta
		if method == rpc.MethodFormDelta && json.Unmarshal(raw, &d) == nil {
			deltas <- d
		}
	})
	t.Cleanup(func() { c.Close() })
	ctx := context.WithValue(ownerCtx(), followerKey{}, f)
	if _, err := h.callerFormMethod(ctx, rpc.AriasFormID, rpc.MethodFollow, nil); err != nil {
		t.Fatal(err)
	}
	held := openArias(t, h, ownerCtx(), rpc.FormRequest{})
	setMantra(t, s.backend, s.live[1], "followed")
	h.ariasTick()
	select {
	case d := <-deltas:
		if d.Incarnation != held.Incarnation {
			t.Fatalf("a delta carried incarnation %d, its read %d: a mirror ordering on (incarnation, version) drops it", d.Incarnation, held.Incarnation)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no delta reached the follower")
	}
}
