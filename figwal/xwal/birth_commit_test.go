package xwal

import (
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
)

// A spawn left to its commit is invisible on disk until CommitBirth: its
// marker waits under a temporary name, its first segment's directory sync is
// left to the commit, and the commit syncs the marker, renames it into place
// and syncs each of the child's directories once. A store that closes with a
// birth pending commits it.
func TestABirthLeftToItsCommitIsInvisibleUntilCommitted(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir, StoreOptions{Main: "main", IdleUnload: -1, NoBackgroundFlush: true})
	if err != nil {
		t.Fatal(err)
	}
	marker := func(trunk string) bool {
		t.Helper()
		_, err := os.Stat(filepath.Join(s.irDir(s.head(trunk)), nodeMarkerName))
		return err == nil
	}
	var syncMu sync.Mutex
	var synced []string
	s.testSyncNodeDir = func(dir string) {
		syncMu.Lock()
		synced = append(synced, filepath.Clean(dir))
		syncMu.Unlock()
	}

	written, err := s.SpawnUnderRootKind("conversation", CommitWithFirstSegment())
	if err != nil {
		t.Fatal(err)
	}
	if marker(written) {
		t.Fatal("a birth left to its commit put its marker in place before the commit")
	}
	lt, err := s.Append(written, "main", 0, []byte(`"birth"`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteChannelThrough(written, "main", lt); err != nil {
		t.Fatal(err)
	}
	if err := s.SyncChannelThrough(written, "main", lt); err != nil {
		t.Fatal(err)
	}
	if marker(written) || len(synced) != 0 {
		t.Fatalf("the first segment committed the birth (marker %v, synced %v)", marker(written), synced)
	}
	if err := s.CommitBirth(written); err != nil {
		t.Fatal(err)
	}
	want := filepath.Clean(s.irDir(s.head(written)))
	if !marker(written) || !slices.Contains(synced, want) {
		t.Fatalf("CommitBirth left marker %v, synced %v; want the marker in place and %s synced", marker(written), synced, want)
	}

	left, err := s.SpawnUnderRootKind("conversation", CommitWithFirstSegment())
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Clean(s.irDir(s.head(left)))
	synced = nil
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(synced, key) {
		t.Fatalf("close synced %v, want %s committed", synced, key)
	}
	if _, err := os.Stat(filepath.Join(key, nodeMarkerName)); err != nil {
		t.Fatalf("close left a pending birth uncommitted: %v", err)
	}

	plain, err := OpenStore(dir, StoreOptions{Main: "main", IdleUnload: -1, NoBackgroundFlush: true})
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	id, err := plain.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	plain.births.mu.Lock()
	n := len(plain.births.dirs)
	plain.births.mu.Unlock()
	if n != 0 {
		t.Fatalf("a spawn that did not ask to wait for its segment (%s) left its directory unsynced", id)
	}
}

// A fork of a node whose .node is not yet durable must make the parent
// durable first: otherwise a crash can keep the child's .node, which names
// the parent, and lose the parent's.
func TestAForkOfAnUncommittedNodeCommitsTheParentFirst(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir, StoreOptions{Main: "main", IdleUnload: -1, NoBackgroundFlush: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	markers := func() int {
		m, _ := filepath.Glob(filepath.Join(dir, "main", "*", nodeMarkerName))
		return len(m)
	}
	parent, err := s.SpawnUnderRootKind("conversation", CommitWithFirstSegment())
	if err != nil {
		t.Fatal(err)
	}
	parentDir := filepath.Clean(s.irDir(s.head(parent)))
	before := markers()
	synced := map[string]int{}
	var syncMu sync.Mutex
	s.testSyncNodeDir = func(d string) {
		n := markers()
		syncMu.Lock()
		synced[filepath.Clean(d)] = n
		syncMu.Unlock()
	}
	if _, err := s.ForkTail(parent); err != nil {
		t.Fatal(err)
	}
	at, ok := synced[parentDir]
	if !ok {
		t.Fatal("the fork wrote its child's .node while the parent's was still uncommitted")
	}
	if at != before+1 {
		t.Fatalf("the parent's directory was synced with %d markers in place, want %d: its own and not yet the child's", at, before+1)
	}
}
