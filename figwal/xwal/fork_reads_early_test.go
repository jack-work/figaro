package xwal

import (
	"fmt"
	"sync"
	"testing"
)

func TestAForkThatOpensBetweenAnAppendAndItsRecordLeavesTheParentWritable(t *testing.T) {
	dir := t.TempDir()
	opts := testStoreOptions()
	opts.IdleUnload = -1
	s, err := OpenStore(dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	parent := seededParent(t, s)
	fork, err := s.ForkTail(parent)
	if err != nil {
		t.Fatal(err)
	}
	borrowed, write := make(chan struct{}), make(chan struct{})
	var once sync.Once
	s.Trunks.testAppendBorrow = func() {
		once.Do(func() {
			close(borrowed)
			<-write
		})
	}
	type result struct {
		lt  uint64
		err error
	}
	first := make(chan result, 1)
	go func() {
		lt, err := s.Append(parent, "ir", 0, []byte(`{"held":true}`), nil)
		first <- result{lt, err}
	}()
	<-borrowed
	s.Trunks.retireHot()
	if _, _, err := s.Read(fork, "ir", 1); err != nil {
		t.Fatal(err)
	}
	close(write)
	held := <-first
	if held.err != nil {
		t.Fatal(held.err)
	}
	for i := range uint64(3) {
		lt, err := s.Append(parent, "ir", 0, fmt.Appendf(nil, `{"after":%d}`, i), nil)
		if err != nil {
			t.Fatalf("append %d after the held one: %v", i, err)
		}
		if want := held.lt + 1 + i; lt != want {
			t.Fatalf("append %d took LT %d, want %d", i, lt, want)
		}
	}
	if err := s.Trunks.SyncChannelThrough(parent, "ir", held.lt+3); err != nil {
		t.Fatal(err)
	}
	_, payload, err := s.Read(parent, "ir", held.lt)
	if err != nil || string(payload) != `{"held":true}` {
		t.Fatalf("the held record reads %s, %v", payload, err)
	}
}
