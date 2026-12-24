package xwal

import (
	"sync/atomic"
	"testing"
)

// A cut of a figaro's channel fences its node and first unloads the heads
// that read it. A panic in there, with a turn above it that recovers, left
// the fence standing: every open of the node waited for ever.
func TestAFenceWhoseUnloadPanicsIsLifted(t *testing.T) {
	s, err := OpenStore(t.TempDir(), StoreOptions{Main: "main"})
	if err != nil {
		t.Fatal(err)
	}
	tr, err := s.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	fillNotes(t, s, tr, 6)
	node, err := s.Trunks.headKey(tr)
	if err != nil {
		t.Fatal(err)
	}
	s.Trunks.retireHot()

	entered, goOn := make(chan struct{}), make(chan struct{})
	var armed atomic.Bool
	gen := s.Trunks.cfg.channelGen
	s.Trunks.cfg.channelGen = func() uint64 {
		if armed.CompareAndSwap(true, false) {
			close(entered)
			<-goOn
			panic("the unload")
		}
		return gen()
	}
	if got := noteLTs(t, s, tr); len(got) != 6 {
		t.Fatalf("fixture: notes %v, want six", got)
	}
	armed.Store(true)

	panicked := make(chan any, 1)
	go func() {
		defer func() { panicked <- recover() }()
		_ = s.TruncateFrom(tr, "notes", 4)
	}()
	inTime(t, "the cut unloads the heads", entered)
	s.Trunks.hotMu.Lock()
	fence := s.Trunks.fences[node]
	s.Trunks.hotMu.Unlock()
	if fence == nil {
		t.Fatal("fixture: the panic does not come from behind the fence")
	}
	opened := make(chan error, 1)
	go func() {
		_, release, err := s.Trunks.borrowHotUntracked([]string{node})
		if err == nil {
			err = release()
		}
		opened <- err
	}()
	close(goOn)

	if got := inTime(t, "the panic reaches the cutter", panicked); got != "the unload" {
		t.Errorf("the cutter recovered %v, want its own panic", got)
	}
	inTime(t, "the fence is lifted", fence)
	if err := inTime(t, "an open that met the fence", opened); err != nil {
		t.Errorf("an open that met the fence: %v", err)
	}
	cut := make(chan error, 1)
	go func() { cut <- s.TruncateFrom(tr, "notes", 4) }()
	if err := inTime(t, "the next cut", cut); err != nil {
		t.Errorf("the next cut: %v", err)
	}
	if got := noteLTs(t, s, tr); len(got) != 3 {
		t.Errorf("after the next cut: notes %v, want three", got)
	}
	closed := make(chan error, 1)
	go func() { closed <- s.Close() }()
	if err := inTime(t, "the store closes", closed); err != nil {
		t.Errorf("closing the store: %v", err)
	}
}
