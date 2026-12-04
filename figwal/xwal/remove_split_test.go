package xwal

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func seedDoomed(t *testing.T) (*Trunks, TrunkID, TrunkID, TrunkID) {
	t.Helper()
	f, other := seedTrunk(t, filepath.Join(t.TempDir(), "f"))
	doomed, err := f.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if _, _, err := f.Append(doomed, 0, fmt.Appendf(nil, `"d%d"`, i), nil); err != nil {
			t.Fatal(err)
		}
	}
	child, err := f.ForkTail(doomed)
	if err != nil {
		t.Fatal(err)
	}
	return f, other, doomed, child
}

// A removal writes and syncs its plan without the topology write lock, so
// reads of other figaros go on while it does.
func TestReadsGoOnWhileARemovalSyncsItsPlan(t *testing.T) {
	f, other, doomed, _ := seedDoomed(t)
	var during error
	f.testRemovalStep = func(step string) {
		if step != "sync-root" {
			return
		}
		done := make(chan bool, 1)
		go func() {
			_, ok := f.LightInfo(other)
			done <- ok
		}()
		select {
		case ok := <-done:
			if !ok {
				during = fmt.Errorf("no info for %s", other)
			}
		case <-time.After(5 * time.Second):
			during = fmt.Errorf("a read waited for the removal's plan")
		}
	}
	if err := f.Remove(doomed, true); err != nil {
		t.Fatal(err)
	}
	if during != nil {
		t.Fatal(during)
	}
}

// The set a removal planned is checked again under the write lock: a node
// that lands under it in between (here put straight into the index, since
// births, detaches and moves of dead nodes are refused) is taken with it
// rather than left under a removed parent, and the stale plan is gone from
// disk, so a restart cannot finish it.
func TestARemovalWhoseSetChangedAfterItsPlanPlansAgain(t *testing.T) {
	f, _, doomed, _ := seedDoomed(t)
	doomedKey := f.head(doomed)
	landed := false
	f.testRemovalStep = func(step string) {
		if step != "sync-root" || landed {
			return
		}
		landed = true
		f.idx.SpawnFlat(doomedKey, "intruder", "tintruder", "conversation")
	}
	if err := f.Remove(doomed, true); err != nil {
		t.Fatal(err)
	}
	if !landed {
		t.Fatal("the removal never reached its plan sync")
	}
	for key, n := range f.idx.All() {
		if n.From != "" && f.node(n.From) == nil {
			t.Fatalf("%s is left pointing at removed %s", key, n.From)
		}
	}
	if f.head("tintruder") != "" {
		t.Fatal("the node that landed under the doomed one survived its removal")
	}
	ents, err := os.ReadDir(f.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), removalPrefix) {
			t.Fatalf("plan %s left behind", e.Name())
		}
	}
}

// A move into or out of a set being removed is refused while the removal
// runs, like a birth or a detach: a crash with the plan durable would
// otherwise leave the moved node under a removed parent.
func TestAMoveIntoOrOutOfASetBeingRemovedIsRefused(t *testing.T) {
	f, _, doomed, child := seedDoomed(t)
	mover, err := f.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	moverKey, doomedKey, childKey := f.head(mover), f.head(doomed), f.head(child)
	tried := false
	f.testRemovalStep = func(step string) {
		if step != "sync-root" || tried {
			return
		}
		tried = true
		if err := f.Reparent(moverKey, doomedKey); err == nil {
			t.Error("moved a node under one being removed")
		}
		if err := f.Reparent(childKey, ""); err == nil {
			t.Error("moved a node being removed")
		}
	}
	if err := f.Remove(doomed, true); err != nil {
		t.Fatal(err)
	}
	if !tried {
		t.Fatal("the removal never reached its plan sync")
	}
	if f.head(mover) != moverKey {
		t.Fatal("the refused move took the mover with the removal")
	}
}
