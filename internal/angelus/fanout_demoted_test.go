package angelus

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jack-work/figaro/api/rpc"
)

// succeedLingering forks pred's successor as pred and demotes pred beneath
// it, the way a lingering succession leaves them: pred is neither retired nor
// expired.
func succeedLingering(t *testing.T, hs *Handlers, pred string) (string, error) {
	t.Helper()
	out, err := callForkAsFigaro(t, hs, pred, rpc.ForkRequest{FigaroID: pred})
	if err != nil {
		return "", err
	}
	succ := out.Alternative
	raw, _ := json.Marshal(rpc.DemoteRequest{FigaroID: pred, Prefer: succ})
	if _, err := hs.Map[rpc.MethodDemote](inProcess(context.Background()), raw); err != nil {
		t.Fatalf("demoting %s under its successor: %v", pred, err)
	}
	return succ, nil
}

// A predecessor lingering after its succession is drawn beneath its
// successor. It is not one of the successor's children for admission: a
// holder at max_children 1 succeeds again and again, and each successor
// still has its one slot for a fork of its own.
func TestALingeringPredecessorHoldsNoSlotOfItsSuccessor(t *testing.T) {
	hs, b, outfit := fanoutHandlers(t)
	holder, _ := b.CreateConversation(outfit)
	setMaxChildren(t, b, holder, 1)
	a := hs.h.angelus
	for i := range 4 {
		succ, err := succeedLingering(t, hs, holder)
		if err != nil {
			t.Fatalf("succession %d refused with only lingering predecessors beneath the holder: %v", i+1, err)
		}
		if n := a.liveChildCount(succ); n != 0 {
			t.Fatalf("after succession %d the successor counts %d children, want 0 (its lingering predecessor does not count)", i+1, n)
		}
		holder = succ
	}
	requireCacheMatchesTree(t, hs, "lingering successions")

	fork, err := callForkAsFigaro(t, hs, holder, rpc.ForkRequest{FigaroID: holder})
	if err != nil {
		t.Fatalf("the holder's one slot was not free for a fork of its own: %v", err)
	}
	if _, err := callForkAsFigaro(t, hs, holder, rpc.ForkRequest{FigaroID: holder}); err == nil {
		t.Fatalf("a live fork (%s) did not hold the holder's only slot", fork.Alternative)
	}

	a.fanoutCounts().reset(a.fanoutNodes(), a.fanoutRoles())
	if n := a.liveChildCount(holder); n != 1 {
		t.Fatalf("after a rebuild the holder counts %d children, want only its live fork", n)
	}
}

// At max_children 8, eight retired children leave every slot free; eight
// live ones hold them all.
func TestRetiredChildrenHoldNoSlotsAndLiveOnesHoldTheirs(t *testing.T) {
	hs, b, outfit := fanoutHandlers(t)
	holder, _ := b.CreateConversation(outfit)
	setMaxChildren(t, b, holder, 8)
	var kids []string
	for range 8 {
		out, err := callForkAsFigaro(t, hs, holder, rpc.ForkRequest{FigaroID: holder})
		if err != nil {
			t.Fatal(err)
		}
		kids = append(kids, out.Alternative)
	}
	if _, err := callForkAsFigaro(t, hs, holder, rpc.ForkRequest{FigaroID: holder}); err == nil {
		t.Fatal("eight live children at max_children 8 admitted a ninth")
	}
	for _, k := range kids {
		retireAria(t, b, k)
	}
	if _, err := succeedLingering(t, hs, holder); err != nil {
		t.Fatalf("eight retired children at max_children 8 refused the succession: %v", err)
	}
}
