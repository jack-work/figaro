package xwal

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// The chain found on the real store (12-03), node n3980, channel
// translations-v2/rou2-responses: the birth (11-27) recorded base 28 in .node
// and wrote the channel's .fork as an unsynced cache, which did not survive;
// with no .fork the channel reads as its own, so the node's translation
// writes (11-30) started its own log at index 1; an unclean open (12-02 00:15)
// rebuilt the missing .fork from .node as base=28. From then every open of the
// channel takes it for a Detach interrupted after its absorb, finds the
// segment below the base is not the parent's prefix, and refuses with
// ErrAbsorbConflict: reads, forks and moves of the figaro fail.
func TestColdForkReproALostForkCacheThenAnUncleanOpen(t *testing.T) {
	s, dir := openLazyStore(t)
	parent, err := s.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	lt, err := s.Append(parent, "ir", 0, []byte(`{"turn":1}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		if _, err := s.Append(parent, "turnlog", lt, fmt.Appendf(nil, `{"parent":%d}`, i), nil); err != nil {
			t.Fatal(err)
		}
	}
	child, err := s.Fork(parent, 0)
	if err != nil {
		t.Fatal(err)
	}
	node, _ := s.HeadNode(child)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	chDir := filepath.Join(dir, "turnlog", fsName(node))
	if base, err := readForkBaseFile(chDir); err != nil || base != 5 {
		t.Fatalf("setup: the birth wrote turnlog base %d (err %v), want 5", base, err)
	}
	if err := os.Remove(filepath.Join(chDir, ".fork")); err != nil {
		t.Fatal(err)
	}

	s2, err := OpenStore(dir, lazyStoreOptions())
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if _, err := s2.Append(child, "turnlog", lt, fmt.Appendf(nil, `{"own":%d}`, i), nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s2.Read(child, "turnlog", 1); err != nil {
		t.Fatalf("before the unclean open the child's own log reads: %v", err)
	}
	s2.syncDirty()
	close(s2.stop)
	<-s2.done
	if err := unlockRoot(s2.lockFile); err != nil {
		t.Fatal(err)
	}

	s3, err := OpenStore(dir, lazyStoreOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer s3.Close()
	if base, _ := readForkBaseFile(chDir); base != 5 {
		t.Fatalf("the unclean open left turnlog base %d", base)
	}
	if _, _, err := s3.Read(child, "turnlog", 1); !errors.Is(err, ErrAbsorbConflict) {
		t.Fatalf("the chain did not reproduce the refusal: read %v", err)
	}
}
