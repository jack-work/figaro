package xwal

import (
	"fmt"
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

func TestAForkSyncsNoHeadAndInheritsOnlyWhatItsParentMadeDurable(t *testing.T) {
	s := bufferedStore(t, t.TempDir())
	defer s.Close()
	a, err := s.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if _, err := s.Append(a, "ir", 0, fmt.Appendf(nil, `{"durable":%d}`, i), nil); err != nil {
			t.Fatal(err)
		}
	}
	s.syncDirty()
	durable := mainTailOf(t, s, a)
	if _, err := s.Append(a, "ir", 0, []byte(`{"buffered":true}`), nil); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	synced := map[string]int{}
	s.Trunks.testHeadSync = func(key string) error {
		mu.Lock()
		synced[key]++
		mu.Unlock()
		return nil
	}
	defer func() { s.Trunks.testHeadSync = nil }()

	tail, err := s.ForkTail(a)
	if err != nil {
		t.Fatal(err)
	}
	at, err := s.ForkAt(a, durable+1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SpawnUnderRoot(); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(synced) != 0 {
		t.Fatalf("a birth flushed heads %v; it must read only what is already durable", synced)
	}
	mu.Unlock()
	branched := map[string]uint64{}
	for _, info := range s.Trunks.List() {
		branched[string(info.ID)] = info.BranchedLT
	}
	for _, child := range []string{tail, at} {
		if got, ok := branched[child]; !ok || got != durable+1 {
			t.Fatalf("fork %s branches at %d (listed %v); its parent is durable through %d", child, got, ok, durable)
		}
	}
}

func durableNow(t testing.TB, tr interface{ syncHot() error }) {
	t.Helper()
	if err := tr.syncHot(); err != nil {
		t.Fatal(err)
	}
}
