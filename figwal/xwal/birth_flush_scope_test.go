package xwal

import (
	"sync"
	"testing"
)

func bufferedStore(t *testing.T, dir string) *Store {
	t.Helper()
	opts := testStoreOptions()
	opts.NoBackgroundFlush = true
	opts.IdleUnload = -1
	s, err := OpenStore(dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A birth used to flush every loaded head in the store, so one fork paid for
// every other figaro's unsynced tail. It needs only its parent's.
func TestABirthFlushesItsParentsHeadAndNoOther(t *testing.T) {
	s := bufferedStore(t, t.TempDir())
	defer s.Close()
	a, err := s.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	s.syncDirty()
	for _, tr := range []string{a, b} {
		if _, err := s.Append(tr, "ir", 0, []byte(`{"buffered":true}`), nil); err != nil {
			t.Fatal(err)
		}
	}
	nodeA, _ := s.HeadNode(a)
	nodeB, _ := s.HeadNode(b)
	var mu sync.Mutex
	synced := map[string]int{}
	s.Trunks.testHeadSync = func(key string) error {
		mu.Lock()
		synced[key]++
		mu.Unlock()
		return nil
	}
	defer func() { s.Trunks.testHeadSync = nil }()

	if _, err := s.ForkTail(a); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if synced[nodeA] == 0 {
		t.Fatalf("the fork of %s did not flush its parent's head (synced %v)", a, synced)
	}
	if synced[nodeB] != 0 {
		t.Fatalf("the fork of %s flushed an unrelated head %s (synced %v)", a, nodeB, synced)
	}
}
