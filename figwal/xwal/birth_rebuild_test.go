package xwal

import (
	"path/filepath"
	"testing"
)

func pendingBirthWithPeer(t *testing.T) (*Trunks, *Trunks, TrunkID, TrunkID) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "f")
	f, err := createTrunks(dir, trunksCfg())
	if err != nil {
		t.Fatal(err)
	}
	cleanupTrunks(t, f)
	other, err := f.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	pending, err := f.SpawnUnderRootKind("conversation", CommitWithFirstSegment())
	if err != nil {
		t.Fatal(err)
	}
	peer, err := openTrunks(dir, trunksCfg())
	if err != nil {
		t.Fatal(err)
	}
	cleanupTrunks(t, peer)
	return f, peer, other, pending
}

func movePeerEpoch(t *testing.T, peer *Trunks) {
	t.Helper()
	if err := peer.Refresh(); err != nil {
		t.Fatal(err)
	}
}

func TestEveryIndexRebuildKeepsABirthAwaitingItsCommit(t *testing.T) {
	cases := map[string]func(t *testing.T, f, peer *Trunks, other TrunkID){
		"detach": func(t *testing.T, f, _ *Trunks, other TrunkID) {
			if err := f.Detach(f.head(string(other))); err != nil {
				t.Fatal(err)
			}
		},
		"refresh": func(t *testing.T, f, _ *Trunks, _ TrunkID) {
			if err := f.Refresh(); err != nil {
				t.Fatal(err)
			}
		},
		"beginFlatCreate": func(t *testing.T, f, peer *Trunks, _ TrunkID) {
			movePeerEpoch(t, peer)
			if err := f.CreateStump("after-the-peer"); err != nil {
				t.Fatal(err)
			}
		},
		"lockCurrent": func(t *testing.T, f, peer *Trunks, other TrunkID) {
			movePeerEpoch(t, peer)
			if err := f.Remove(string(other), false); err != nil {
				t.Fatal(err)
			}
		},
		"ensureCurrentTopology": func(t *testing.T, f, peer *Trunks, _ TrunkID) {
			movePeerEpoch(t, peer)
			if err := f.ensureCurrentTopology(); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, rebuildVia := range cases {
		t.Run(name, func(t *testing.T) {
			f, peer, other, pending := pendingBirthWithPeer(t)
			rebuilds := f.idx.rebuilds.Load()
			rebuildVia(t, f, peer, other)
			if f.idx.rebuilds.Load() == rebuilds {
				t.Fatalf("fixture: %s did not rebuild the index", name)
			}
			if f.head(string(pending)) == "" {
				t.Fatalf("a rebuild by %s dropped a published birth awaiting its commit from the index", name)
			}
			if err := f.CommitBirth(pending); err != nil {
				t.Fatal(err)
			}
			if f.head(string(pending)) == "" {
				t.Fatal("the committed birth is not in the index")
			}
		})
	}
}

func TestAReopenListsNoBirthThatWasNeverCommitted(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "f")
	f, err := createTrunks(dir, trunksCfg())
	if err != nil {
		t.Fatal(err)
	}
	pending, err := f.SpawnUnderRootKind("conversation", CommitWithFirstSegment())
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := openTrunks(dir, trunksCfg())
	if err != nil {
		t.Fatal(err)
	}
	cleanupTrunks(t, reopened)
	if reopened.head(string(pending)) != "" {
		t.Fatal("a birth never committed is listed by a fresh open of the store")
	}
	f.Close()
}

func TestARebuildAddsNoNodeForABirthNotYetPublished(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "f")
	f, err := createTrunks(dir, trunksCfg())
	if err != nil {
		t.Fatal(err)
	}
	cleanupTrunks(t, f)
	parent, err := f.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	held := holdFirstBirthAt(f, "settled")
	defer held.release()
	forked := make(chan error, 1)
	go func() { _, err := f.ForkTail(string(parent), CommitWithFirstSegment()); forked <- err }()
	held.wait(t)
	f.commits.mu.Lock()
	var reserved string
	for k := range f.commits.nodes {
		reserved = k
	}
	f.commits.mu.Unlock()
	if reserved == "" {
		t.Fatal("fixture: no birth is reserved")
	}
	if err := f.Refresh(); err != nil {
		t.Fatal(err)
	}
	if f.node(reserved) != nil {
		t.Fatalf("a rebuild added %s, a birth reserved but not yet published", reserved)
	}
	held.release()
	if err := <-forked; err != nil {
		t.Fatal(err)
	}
}

func TestARebuildDuringACommitThatAlreadyRenamedItsMarkerSucceeds(t *testing.T) {
	f, _, _, pending := pendingBirthWithPeer(t)
	var rebuildErr error
	ran := false
	f.testBirthStep = func(step string) {
		if step == "committed" && !ran {
			ran = true
			rebuildErr = f.Refresh()
		}
	}
	defer func() { f.testBirthStep = nil }()
	if err := f.CommitBirth(pending); err != nil {
		t.Fatal(err)
	}
	if !ran {
		t.Fatal("the commit never reached its end")
	}
	if rebuildErr != nil {
		t.Fatalf("a rebuild while the committed birth was still pending failed: %v", rebuildErr)
	}
	if f.head(string(pending)) == "" {
		t.Fatal("the birth is not in the index after the rebuild")
	}
}

func TestTheLineageCheckScansAnUnchangedSegmentOnce(t *testing.T) {
	dir := t.TempDir()
	s := bufferedStore(t, dir)
	defer s.Close()
	a := seededParent(t, s)
	durableNow(t, s)
	scanned := map[string]int{}
	testLineageScan = func(p string) { scanned[p]++ }
	defer func() { testLineageScan = nil }()
	for range 2 {
		if err := s.CheckLineage(a, "ir"); err != nil {
			t.Fatal(err)
		}
	}
	if len(scanned) == 0 {
		t.Fatal("fixture: the lineage check scanned nothing")
	}
	for p, n := range scanned {
		if n != 1 {
			t.Fatalf("an unchanged segment %s was scanned %d times by two checks, want once", p, n)
		}
	}
}
