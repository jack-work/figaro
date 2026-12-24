package xwal

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func inTime[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatalf("still waiting after 10 s: %s", what)
		panic("unreachable")
	}
}

// An open of a node that panicked, with a turn above it that recovers, left
// its head behind: every later open of the figaro waited for ever, and the
// counts it had taken kept the store from ever closing.
func TestANodeOpenThatPanicsIsOverForEverybodyWhoWaits(t *testing.T) {
	for _, store := range []string{"in the hot store", "in a store that was retired meanwhile"} {
		t.Run(store, func(t *testing.T) {
			s, err := OpenStore(t.TempDir(), testStoreOptions())
			if err != nil {
				t.Fatal(err)
			}
			tr, err := s.SpawnUnderRoot()
			if err != nil {
				t.Fatal(err)
			}
			lt, err := s.Append(tr, "ir", 0, []byte(`{"i":0}`), nil)
			if err != nil {
				t.Fatal(err)
			}
			node, err := s.Trunks.headKey(tr)
			if err != nil {
				t.Fatal(err)
			}
			s.Trunks.retireHot()

			entered, goOn := make(chan struct{}), make(chan struct{})
			var opens atomic.Int32
			gen := s.Trunks.cfg.channelGen
			s.Trunks.cfg.channelGen = func() uint64 {
				if opens.Add(1) == 1 {
					close(entered)
					<-goOn
					panic("the open")
				}
				return gen()
			}
			panicked := make(chan any, 1)
			go func() {
				defer func() { panicked <- recover() }()
				_, _, _ = s.Trunks.borrowHotUntracked([]string{node})
			}()
			inTime(t, "the open begins", entered)

			second := make(chan error, 1)
			go func() {
				_, _, err := s.Trunks.borrowHotUntracked([]string{node})
				second <- err
			}()
			for deadline := time.Now().Add(10 * time.Second); s.Trunks.openHeadRefs() != 2; time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the second opener never came to wait for the first")
				}
			}
			if store == "in a store that was retired meanwhile" {
				s.Trunks.retireHot()
			}
			close(goOn)

			if got := inTime(t, "the panic reaches the opener", panicked); got != "the open" {
				t.Errorf("the opener recovered %v, want its own panic", got)
			}
			if err := inTime(t, "the second opener is told", second); !errors.Is(err, errOpenPanicked) {
				t.Errorf("the second opener got %v, want %v", err, errOpenPanicked)
			}
			if refs := s.Trunks.openHeadRefs(); refs != 0 {
				t.Errorf("%d borrows are still counted", refs)
			}
			s.Trunks.hotMu.Lock()
			retired := len(s.Trunks.retired)
			s.Trunks.hotMu.Unlock()
			if retired != 0 {
				t.Errorf("%d retired stores are still held", retired)
			}

			if _, payload, err := s.Read(tr, "ir", lt); err != nil || string(payload) != `{"i":0}` {
				t.Errorf("a read after it: %q, %v", payload, err)
			}
			closed := make(chan error, 1)
			go func() { closed <- s.Close() }()
			if err := inTime(t, "the store closes", closed); err != nil {
				t.Errorf("closing the store: %v", err)
			}
		})
	}
}

// A view of a node holds the store's tree read-locked while it opens. After a
// panic the lock stayed: the next kill, of any figaro, waited for ever, and
// behind it every open of every figaro.
func TestAViewWhoseOpenPanicsGivesBackWhatItHeld(t *testing.T) {
	for _, view := range []string{"of a figaro", "of a stump"} {
		t.Run(view, func(t *testing.T) {
			s, err := OpenStore(t.TempDir(), testStoreOptions())
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Trunks.CreateStump("base"); err != nil {
				t.Fatal(err)
			}
			tr, err := s.SpawnUnderRoot()
			if err != nil {
				t.Fatal(err)
			}
			other, err := s.SpawnUnderRoot()
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{tr, other} {
				if _, err := s.Append(id, "ir", 0, []byte(`{"i":0}`), nil); err != nil {
					t.Fatal(err)
				}
			}
			open, lineage := func() (*XWAL, error) { return s.Trunks.Head(tr) }, tr
			if view == "of a stump" {
				open, lineage = func() (*XWAL, error) { return s.Trunks.StumpHead("base") }, "stump:base"
			}
			s.Trunks.retireHot()

			var opens atomic.Int32
			gen := s.Trunks.cfg.channelGen
			s.Trunks.cfg.channelGen = func() uint64 {
				if opens.Add(1) == 1 {
					panic("the open")
				}
				return gen()
			}
			panicked := make(chan any, 1)
			go func() {
				defer func() { panicked <- recover() }()
				_, _ = open()
			}()
			if got := inTime(t, "the panic reaches the opener", panicked); got != "the open" {
				t.Errorf("the opener recovered %v, want its own panic", got)
			}

			killed := make(chan error, 1)
			go func() { killed <- s.Remove(other, false) }()
			if err := inTime(t, "a kill of another figaro", killed); err != nil {
				t.Errorf("the kill of another figaro: %v", err)
			}
			again := make(chan error, 1)
			go func() {
				x, err := open()
				if err == nil {
					err = x.Close()
				}
				again <- err
			}()
			if err := inTime(t, "the next view of the same node", again); err != nil {
				t.Errorf("the next view of the same node: %v", err)
			}
			if n := rootBorrowsOf(s.Trunks.registryRoot, s.Trunks); n != 0 {
				t.Errorf("%d borrows of the root are still counted", n)
			}
			held := s.Trunks.rootLineage(lineage)
			held.mu.Lock()
			heads := held.heads[s.Trunks]
			held.mu.Unlock()
			if heads != 0 {
				t.Errorf("%d heads of the lineage are still counted", heads)
			}
			closed := make(chan error, 1)
			go func() { closed <- s.Close() }()
			if err := inTime(t, "the store closes", closed); err != nil {
				t.Errorf("closing the store: %v", err)
			}
		})
	}
}
