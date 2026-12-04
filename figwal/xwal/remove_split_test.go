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

// The set a removal planned is checked again under the write lock: a
// figaro moved under it in between is taken with it rather than left
// pointing at a removed parent, and the stale plan is gone from disk, so a
// restart cannot finish it.
func TestARemovalWhoseSetChangedAfterItsPlanPlansAgain(t *testing.T) {
	f, _, doomed, _ := seedDoomed(t)
	mover, err := f.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	moverKey, doomedKey := f.head(mover), f.head(doomed)
	moved := false
	f.testRemovalStep = func(step string) {
		if step != "sync-root" || moved {
			return
		}
		moved = true
		if err := f.Reparent(moverKey, doomedKey); err != nil {
			t.Errorf("move between the plan and the unlink: %v", err)
		}
	}
	if err := f.Remove(doomed, true); err != nil {
		t.Fatal(err)
	}
	if !moved {
		t.Fatal("the removal never reached its plan sync")
	}
	for key, n := range f.idx.All() {
		if n.From != "" && f.node(n.From) == nil {
			t.Fatalf("%s is left pointing at removed %s", key, n.From)
		}
	}
	if f.head(mover) != "" {
		t.Fatal("the figaro moved under the doomed one survived its removal")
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
