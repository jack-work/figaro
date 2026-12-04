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
