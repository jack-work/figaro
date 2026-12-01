package angelus

import (
	"strings"
	"sync"
	"testing"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/store"
)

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
