package xwal

import (
	"fmt"
	"maps"
	"path/filepath"
	"testing"
	"time"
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

// The absorb copies history and syncs files; it holds the topology lock
// shared, so reads and births of other figaros go on while it runs.
func TestReadsAndBirthsGoOnWhileADetachAbsorbs(t *testing.T) {
	f, parent := seedMapTrunk(t, filepath.Join(t.TempDir(), "f"))
	other, err := f.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		if _, _, err := f.Append(parent, 0, fmt.Appendf(nil, `"p%d"`, i), nil); err != nil {
			t.Fatal(err)
		}
	}
	child, err := f.ForkTail(parent)
	if err != nil {
		t.Fatal(err)
	}
	var during error
	f.testDetachStep = func(step string) {
		if step != "absorbing" {
			return
		}
		done := make(chan error, 1)
		go func() {
			if _, ok := f.LightInfo(other); !ok {
				done <- fmt.Errorf("no info for %s", other)
				return
			}
			f.IsStump(f.head(other))
			_, err := f.ForkTail(other)
			done <- err
		}()
		select {
		case during = <-done:
		case <-time.After(5 * time.Second):
			during = fmt.Errorf("a read or a birth waited for the absorb")
		}
	}
	if err := f.Detach(f.head(child)); err != nil {
		t.Fatal(err)
	}
	if during != nil {
		t.Fatal(during)
	}
}

// A move that lands between the absorb and the index update wrote its own
// marker after the detach's; the detach leaves the move's lineage in place.
func TestAMoveBetweenTheAbsorbAndTheIndexUpdateStands(t *testing.T) {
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
	home, err := f.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	key := f.head(child)
	f.testDetachStep = func(step string) {
		if step == "absorbed" {
			if err := f.Reparent(key, f.head(home)); err != nil {
				t.Errorf("move between the phases: %v", err)
			}
		}
	}
	if err := f.Detach(key); err != nil {
		t.Fatal(err)
	}
	if got := f.idx.ParentOf(key); got != f.head(home) {
		t.Fatalf("parent after the detach = %q, want the move's %q", got, f.head(home))
	}
	live := f.idx.All()
	if err := f.Refresh(); err != nil {
		t.Fatal(err)
	}
	if rescan := f.idx.All(); !maps.EqualFunc(live, rescan, func(a, b *NodeInfo) bool { return *a == *b }) {
		t.Fatalf("index differs from a rescan of the markers:\nlive   %v\nrescan %v", live, rescan)
	}
}
