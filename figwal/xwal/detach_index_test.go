package xwal

import (
	"fmt"
	"maps"
	"path/filepath"
	"testing"
)

// A Detach changes one node's lineage, so it updates that entry and walks no
// marker: a purge detaches survivors one at a time under the topology write
// lock, and a full walk per survivor stalled every reader for seconds. The
// index it leaves is the one a rescan of the markers builds.
func TestADetachUpdatesTheIndexWithoutWalkingEveryMarker(t *testing.T) {
	f, parent := seedMapTrunk(t, filepath.Join(t.TempDir(), "f"))
	for i := range 4 {
		if _, _, err := f.Append(parent, 0, fmt.Appendf(nil, `"p%d"`, i), nil); err != nil {
			t.Fatal(err)
		}
	}
	child, err := f.ForkTail(parent)
	if err != nil {
		t.Fatal(err)
	}
	grandchild, err := f.ForkTail(child)
	if err != nil {
		t.Fatal(err)
	}
	key := f.head(child)
	walks, version := f.idx.rebuilds.Load(), f.Version()

	if err := f.Detach(key); err != nil {
		t.Fatal(err)
	}
	if f.idx.rebuilds.Load() != walks {
		t.Fatal("a detach walked every marker in the store")
	}
	if f.Version() <= version {
		t.Fatal("a detach left the topology version where it was")
	}
	if got := f.idx.ParentOf(key); got != "" {
		t.Fatalf("detached node's parent is %q, want none", got)
	}
	if got := f.idx.ParentOf(f.head(grandchild)); got != key {
		t.Fatalf("the detached node's own fork moved to %q", got)
	}
	live := f.idx.All()
	if err := f.Refresh(); err != nil {
		t.Fatal(err)
	}
	if rescan := f.idx.All(); !maps.EqualFunc(live, rescan, func(a, b *NodeInfo) bool { return *a == *b }) {
		t.Fatalf("index after the detach differs from a rescan of the markers:\nlive   %v\nrescan %v", live, rescan)
	}
}
