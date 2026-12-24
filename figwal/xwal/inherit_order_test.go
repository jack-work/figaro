package xwal

import (
	"path/filepath"
	"testing"
)

func TestTheInheritPassTakesTheCutLockBeforeTheTopologyRead(t *testing.T) {
	f, _ := seedTrunk(t, filepath.Join(t.TempDir(), "f"))
	var heldAtRead []bool
	f.testAfterReadLock = func() {
		held := !f.cutMu.TryLock()
		if !held {
			f.cutMu.Unlock()
		}
		heldAtRead = append(heldAtRead, held)
	}
	if _, err := f.InheritForkWatermarks("noop", func(_ string, err error) error { return err }); err != nil {
		t.Fatal(err)
	}
	f.testAfterReadLock = nil
	withCut := 0
	for _, held := range heldAtRead {
		if held {
			withCut++
		}
	}
	if withCut == 0 {
		t.Fatalf("no topology read of the pass ran under the cut lock (%v): the pass takes the topology read first, the reverse of retention", heldAtRead)
	}
}
