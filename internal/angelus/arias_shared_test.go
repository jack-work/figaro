package angelus

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/store"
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
