package angelus

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/store"
)

type rowReads struct {
	*store.XwalBackend
	metas  atomic.Int64
	lastTS atomic.Int64
}

func (c *rowReads) Meta(id string) (*store.AriaMeta, error) {
	c.metas.Add(1)
	return c.XwalBackend.Meta(id)
}

func (c *rowReads) LastTS(id string) int64 {
	c.lastTS.Add(1)
	return c.XwalBackend.LastTS(id)
}

func (c *rowReads) reset() { c.metas.Store(0); c.lastTS.Store(0) }

type deafJournal struct{ *store.XwalBackend }

func (d deafJournal) ChangedSince(seq uint64) ([]string, uint64) { return nil, seq }

func ownerCtx() context.Context {
	return authz.WithPrincipal(context.Background(), rpc.Principal{Kind: rpc.PrincipalUser, ID: "0"})
}

func forkMany(t *testing.T, r ariasRig, n int) []string {
	t.Helper()
	ids := make([]string, n)
	for i := range ids {
		id, _, err := r.backend.ForkWith(r.owned, 0, form.Build(form.Snapshot{}, map[string]json.RawMessage{
			"mantra": json.RawMessage(fmt.Sprintf("%q", fmt.Sprintf("aria %d", i))),
		}, nil), store.MintedBy("user:0"))
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = id
	}
	return ids
}

func setMantra(t *testing.T, b store.Backend, id, mantra string) {
	t.Helper()
	if err := b.(interface {
		UpdateMeta(string, func(*store.AriaMeta)) error
	}).UpdateMeta(id, func(m *store.AriaMeta) { m.Mantra = mantra }); err != nil {
		t.Fatal(err)
	}
}

func rowMantra(w *ariasWatch, id string) string {
	snap, _ := w.current().forms[rpc.AriasFormID].form.Snapshot()
	for k, v := range snap.All() {
		if strings.HasSuffix(k, ".id") && strings.Trim(string(v), `"`) == id {
			m, _ := snap.Get(strings.TrimSuffix(k, ".id") + ".mantra")
			return strings.Trim(string(m), `"`)
		}
	}
	return ""
}

func TestATickWithNothingChangedReadsNoRowOfTwoThousand(t *testing.T) {
	r := newAriasRig(t)
	forkMany(t, r, 2000)
	reads := &rowReads{XwalBackend: r.backend}
	r.h.angelus.Backend = reads
	w := r.h.newAriasWatch(ownerCtx())
	r.h.rebuildArias(w)
	reads.reset()
	for range 3 {
		r.h.rebuildArias(w)
	}
	if m, l := reads.metas.Load(), reads.lastTS.Load(); m != 0 || l != 0 {
		t.Fatalf("three idle ticks over 2,000 rows read %d sidecars and %d log heads, want none", m, l)
	}
}

func TestOneChangedAriaPatchesOnlyItsRow(t *testing.T) {
	r := newAriasRig(t)
	ids := forkMany(t, r, 2000)
	reads := &rowReads{XwalBackend: r.backend}
	r.h.angelus.Backend = reads
	w := r.h.newAriasWatch(ownerCtx())
	r.h.rebuildArias(w)
	var patches []form.Patch
	w.current().forms[rpc.AriasFormID].form.OnCommit(func(c store.Commit) { patches = append(patches, c.Patch) })

	changed := ids[1234]
	setMantra(t, r.backend, changed, "moved")
	reads.reset()
	r.h.rebuildArias(w)

	if got := rowMantra(w, changed); got != "moved" {
		t.Fatalf("the changed row's mantra = %q, want moved", got)
	}
	if m := reads.metas.Load(); m > 4 {
		t.Errorf("one changed aria read %d sidecars, want only its own", m)
	}
	if len(patches) != 1 {
		t.Fatalf("one change made %d commits, want 1", len(patches))
	}
	var keys []string
	for _, e := range patches[0].Entries() {
		keys = append(keys, e.Key)
	}
	if len(keys) != 1 || !strings.HasSuffix(keys[0], ".mantra") {
		t.Errorf("one changed mantra patched %v, want that row's mantra alone", keys)
	}
}

func TestAChangeTheJournalMissedShowsAtTheReconcile(t *testing.T) {
	r := newAriasRig(t)
	ids := forkMany(t, r, 3)
	r.h.angelus.Backend = deafJournal{r.backend}
	w := r.h.newAriasWatch(ownerCtx())
	r.h.rebuildArias(w)

	setMantra(t, r.backend, ids[0], "unheard")
	r.h.rebuildArias(w)
	if got := rowMantra(w, ids[0]); got == "unheard" {
		t.Fatal("the deaf journal reported the change, so this test proves nothing")
	}
	r.h.ariasShared.fullAt = time.Now().Add(-ariasReconcile)
	r.h.rebuildArias(w)
	if got := rowMantra(w, ids[0]); got == "unheard" {
		t.Fatal("an open did the minute's reconcile, which is the tick's to do")
	}
	followAs(t, r.h, ownerCtx())
	r.h.ariasTick()
	if got := rowMantra(w, ids[0]); got != "unheard" {
		t.Fatalf("after the tick's reconcile the row's mantra = %q, want unheard", got)
	}
	setMantra(t, r.backend, ids[1], "heard late")
	r.h.ariasShared.fullAt = time.Now().Add(-2 * ariasReconcile)
	r.h.rebuildArias(w)
	if got := rowMantra(w, ids[1]); got != "heard late" {
		t.Fatalf("with no tick for two minutes an open did not reconcile: mantra = %q", got)
	}
}

func TestTicksThatFollowChangesAgreeWithAWholeListing(t *testing.T) {
	r := newAriasRigOn(t, true)
	ids := forkMany(t, r, 5)
	ctx := ownerCtx()
	w := r.h.newAriasWatch(ctx)
	w.want(rpc.RecentFormID)
	w.want(rpc.GlobalAriasFormID)
	r.h.rebuildArias(w)

	child, _, err := r.backend.ForkWith(ids[2], 0, form.Build(form.Snapshot{}, map[string]json.RawMessage{
		"mantra": json.RawMessage(`"a grandchild"`),
	}, nil), store.MintedBy("user:0"))
	if err != nil {
		t.Fatal(err)
	}
	r.h.rebuildArias(w)
	if err := r.backend.UpdateMeta(ids[3], func(m *store.AriaMeta) { m.RetiredAtMS = 1700000000000 }); err != nil {
		t.Fatal(err)
	}
	r.h.rebuildArias(w)
	if _, _, err := r.backend.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{
		"name":        json.RawMessage(`"Boss"`),
		"target-aria": json.RawMessage(fmt.Sprintf("%q", ids[1])),
	}, nil), store.MintedBy("user:0")); err != nil {
		t.Fatal(err)
	}
	r.h.rebuildArias(w)
	setMantra(t, r.backend, child, "renamed")
	r.h.rebuildArias(w)
	if err := r.backend.HierarchyEngine().WriteDrawn(map[string]string{ids[4]: ids[0]}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	r.h.rebuildArias(w)
	if err := r.backend.HierarchyEngine().Remove(ids[3], false, nil, nil, 0); err != nil {
		t.Fatal(err)
	}
	r.h.rebuildArias(w)

	whole := r.h.newAriasWatch(ctx)
	whole.want(rpc.RecentFormID)
	whole.want(rpc.GlobalAriasFormID)
	fresh := &handlers{angelus: r.h.angelus}
	fresh.rebuildArias(whole)
	if g, _ := w.current().forms[rpc.GlobalAriasFormID].form.Snapshot(); !strings.Contains(fmt.Sprint(flat(g)), child) {
		t.Fatal("the global form never listed the grandchild, so it was not compared")
	}
	for _, id := range callerFormIDs {
		got, _ := w.current().forms[id].form.Snapshot()
		want, _ := whole.current().forms[id].form.Snapshot()
		if g, w := flat(got), flat(want); !maps.Equal(g, w) {
			t.Errorf("%s after the ticks differs from a whole listing:\n got %v\nwant %v", id, g, w)
		}
	}
}

func flat(s form.Snapshot) map[string]string {
	out := map[string]string{}
	for k, v := range s.All() {
		out[k] = string(v)
	}
	return out
}

func TestAPolicyReloadRelistsTheWatchWholly(t *testing.T) {
	r := newAriasRig(t)
	ctx := guestIn()
	if ariasShows(t, r.h, ctx, r.owned) {
		t.Fatal("the guest sees the owner's aria before any grant")
	}
	widened := strings.Replace(ariasGroupPolicy, `permissions = ["read:owner:self", "listen:owner:self"]`, `permissions = ["read:*", "listen:*"]`, 1)
	if widened == ariasGroupPolicy {
		t.Fatal("the guest's grant was not found to widen")
	}
	if err := os.WriteFile(r.policy, []byte(widened), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.h.angelus.Policies.Reload(r.policy); err != nil {
		t.Fatal(err)
	}
	if !ariasShows(t, r.h, ctx, r.owned) {
		t.Error("after a reload grants the guest read:* its watch still hides the owner's aria")
	}
}
