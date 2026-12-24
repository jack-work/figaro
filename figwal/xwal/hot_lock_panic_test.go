package xwal

import (
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
)

const (
	syncsWork int32 = iota
	syncsFail
	syncsPanic
)

// The flush of a retired store runs under the lock every open takes. After a
// recovered panic in it the lock stayed, and no figaro could be opened. With
// the lock given back the flush must not count as done either: the store
// holds records that are on no disk, and the next append would take their LT.
func TestAFlushThatPanicsStopsNobodyAndLosesNothing(t *testing.T) {
	for _, row := range []struct {
		where string
		run   func(t *testing.T, s *Store, tr string, syncs *atomic.Int32) (panics func())
	}{
		{"when the last borrow of a retired store returns", func(t *testing.T, s *Store, tr string, syncs *atomic.Int32) func() {
			view, err := s.Trunks.Head(tr)
			if err != nil {
				t.Fatal(err)
			}
			s.Trunks.retireHot()
			return func() { _ = view.Close() }
		}},
		{"when an open tries a failed flush again", func(t *testing.T, s *Store, tr string, syncs *atomic.Int32) func() {
			syncs.Store(syncsFail)
			s.Trunks.retireHot()
			return func() { _, _ = s.Append(tr, "ir", 0, []byte(`{"i":99}`), nil) }
		}},
		{"when a store is retired", func(t *testing.T, s *Store, tr string, syncs *atomic.Int32) func() {
			return s.Trunks.retireHot
		}},
	} {
		t.Run(row.where, func(t *testing.T) {
			dir := t.TempDir()
			s := bufferedStore(t, dir)
			var figaros []string
			for range 3 {
				tr, err := s.SpawnUnderRoot()
				if err != nil {
					t.Fatal(err)
				}
				figaros = append(figaros, tr)
			}
			durableNow(t, s)
			first := map[string]uint64{}
			for _, tr := range figaros {
				lt, err := s.Append(tr, "ir", 0, []byte(`{"i":0}`), nil)
				if err != nil {
					t.Fatal(err)
				}
				first[tr] = lt
			}
			var syncs atomic.Int32
			s.Trunks.testHeadSync = func(string) error {
				switch syncs.Load() {
				case syncsFail:
					return errors.New("no space left on device")
				case syncsPanic:
					panic("the flush")
				}
				return nil
			}
			run := row.run(t, s, figaros[0], &syncs)
			syncs.Store(syncsPanic)
			panicked := make(chan any, 1)
			go func() {
				defer func() { panicked <- recover() }()
				run()
			}()
			if got := inTime(t, "the panic reaches whoever flushed", panicked); got != "the flush" {
				t.Fatalf("recovered %v, want the panic of the flush", got)
			}
			syncs.Store(syncsWork)

			type appended struct {
				lt  uint64
				err error
			}
			for i := len(figaros) - 1; i >= 0; i-- {
				tr, done := figaros[i], make(chan appended, 1)
				go func() {
					lt, err := s.Append(tr, "ir", 0, []byte(`{"i":1}`), nil)
					done <- appended{lt, err}
				}()
				if got := inTime(t, fmt.Sprintf("an append to figaro %d", i), done); got.err != nil || got.lt != first[tr]+1 {
					t.Errorf("an append to figaro %d got LT %d, %v, want LT %d", i, got.lt, got.err, first[tr]+1)
				}
			}
			if n := rootBorrowsOf(s.Trunks.registryRoot, s.Trunks); n != 0 {
				t.Errorf("%d borrows of the root are still counted", n)
			}
			closed := make(chan error, 1)
			go func() { closed <- s.Close() }()
			if err := inTime(t, "the store closes", closed); err != nil {
				t.Fatalf("closing the store: %v", err)
			}

			again := bufferedStore(t, dir)
			defer again.Close()
			for i, tr := range figaros {
				for n := range uint64(2) {
					_, payload, err := again.Read(tr, "ir", first[tr]+n)
					if want := fmt.Sprintf(`{"i":%d}`, n); err != nil || string(payload) != want {
						t.Errorf("figaro %d, record %d reads %s, %v, want %s", i, n, payload, err, want)
					}
				}
			}
		})
	}
}

// One figaro whose flush panics every time, and three loaded beside it: it
// stops itself and its fork, which reads through it, and nobody else.
func TestAHeadWhoseFlushAlwaysPanicsStopsOnlyItselfAndItsForks(t *testing.T) {
	dir := t.TempDir()
	s := bufferedStore(t, dir)
	figaros := map[string]string{}
	first := map[string]uint64{}
	for _, name := range []string{"bad", "one", "two", "three"} {
		id, err := s.SpawnUnderRoot()
		if err != nil {
			t.Fatal(err)
		}
		if first[name], err = s.Append(id, "ir", 0, []byte(`{"i":0}`), nil); err != nil {
			t.Fatal(err)
		}
		figaros[name] = id
	}
	durableNow(t, s)
	fork, err := s.ForkTail(figaros["bad"])
	if err != nil {
		t.Fatal(err)
	}
	s.Trunks.retireHot()
	appends := func(name string, i int) error {
		lt, err := s.Append(figaros[name], "ir", 0, fmt.Appendf(nil, `{"i":%d}`, i), nil)
		if want := first[name] + uint64(i); err == nil && lt != want {
			return fmt.Errorf("LT %d, want %d", lt, want)
		}
		return err
	}
	for name := range figaros {
		if err := appends(name, 1); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	node, _ := s.HeadNode(figaros["bad"])
	var broken atomic.Bool
	broken.Store(true)
	s.Trunks.testHeadSync = func(key string) error {
		if broken.Load() && key == node {
			panic("the flush")
		}
		return nil
	}
	panicOf := func(run func()) any {
		out := make(chan any, 1)
		go func() {
			defer func() { out <- recover() }()
			run()
		}()
		return inTime(t, "a turn beside a broken flush", out)
	}
	if got := panicOf(s.Trunks.retireHot); got != "the flush" {
		t.Fatalf("the retirement recovered %v, want the panic of the flush", got)
	}
	for i := 2; i <= 3; i++ {
		for _, name := range []string{"one", "two", "three"} {
			if got := panicOf(func() {
				if err := appends(name, i); err != nil {
					t.Errorf("append %d of %s: %v", i, name, err)
				}
			}); got != nil {
				t.Errorf("append %d of %s ran into another figaro's panic: %v", i, name, got)
			}
		}
		if got := panicOf(func() { _ = appends("bad", 2) }); got != "the flush" {
			t.Errorf("an append of the broken one recovered %v, want the panic of its flush", got)
		}
		if got := panicOf(func() { _, _, _ = s.Read(fork, "ir", first["bad"]) }); got != "the flush" {
			t.Errorf("a read of its fork recovered %v: it read through a parent that is unflushed", got)
		}
	}
	broken.Store(false)
	if _, payload, err := s.Read(fork, "ir", first["bad"]); err != nil || string(payload) != `{"i":0}` {
		t.Errorf("once the flush works the fork reads %s, %v", payload, err)
	}
	if err := appends("bad", 2); err != nil {
		t.Errorf("once the flush works, the next append of the broken one: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("closing the store: %v", err)
	}
	again := bufferedStore(t, dir)
	defer again.Close()
	for name, records := range map[string]int{"bad": 3, "one": 4, "two": 4, "three": 4} {
		for i := range records {
			_, payload, err := again.Read(figaros[name], "ir", first[name]+uint64(i))
			if want := fmt.Sprintf(`{"i":%d}`, i); err != nil || string(payload) != want {
				t.Errorf("%s, record %d reads %s, %v, want %s", name, i, payload, err, want)
			}
		}
	}
}

// A figaro that is removed while it refuses takes its refusal along. The mark
// kept the retired store open until the daemon ended, and would have refused
// a node that came to bear the same name.
func TestARemovedNodeTakesItsRefusalAlong(t *testing.T) {
	s := bufferedStore(t, t.TempDir())
	defer s.Close()
	tr, err := s.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	durableNow(t, s)
	if _, err := s.Append(tr, "ir", 0, []byte(`{"i":0}`), nil); err != nil {
		t.Fatal(err)
	}
	node, _ := s.HeadNode(tr)
	s.Trunks.testHeadSync = func(key string) error {
		if key == node {
			return errors.New("no space left on device")
		}
		return nil
	}
	s.Trunks.retireHot()
	if holder := rootFenceHolder(s.Trunks.registryRoot, node); holder != s.Trunks {
		t.Fatal("fixture: the node does not refuse")
	}
	if err := s.Remove(tr, false); err != nil {
		t.Fatal(err)
	}
	s.Trunks.hotMu.Lock()
	retired := len(s.Trunks.retired)
	s.Trunks.hotMu.Unlock()
	if retired != 0 {
		t.Errorf("%d retired stores are kept open for a node that is gone", retired)
	}
	if holder := rootFenceHolder(s.Trunks.registryRoot, node); holder != nil {
		t.Error("the name of the removed node still refuses")
	}
}

// Reading a head's channels can read the manifest, so it is work that can
// panic, and a cut that did it under the lock every open takes would leave
// that lock behind.
func TestACutReadsNoChannelsUnderTheHotLock(t *testing.T) {
	s, err := OpenStore(t.TempDir(), StoreOptions{Main: "main", IdleUnload: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tr, err := s.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	fillNotes(t, s, tr, 6)
	s.Trunks.retireHot()
	var cutting, asked, underLock atomic.Int32
	gen := s.Trunks.cfg.channelGen
	s.Trunks.cfg.channelGen = func() uint64 {
		if cutting.Load() == 1 {
			asked.Add(1)
			if s.Trunks.hotMu.TryLock() {
				s.Trunks.hotMu.Unlock()
			} else {
				underLock.Add(1)
			}
		}
		return gen()
	}
	if got := noteLTs(t, s, tr); len(got) != 6 {
		t.Fatalf("fixture: notes %v, want six", got)
	}
	cutting.Store(1)
	err = s.TruncateFrom(tr, "notes", 4)
	cutting.Store(0)
	if err != nil {
		t.Fatal(err)
	}
	if asked.Load() == 0 {
		t.Fatal("fixture: the cut asked for no channels, so nothing is being tested")
	}
	if n := underLock.Load(); n != 0 {
		t.Errorf("the cut asked %d times for the channels of a head while it held the lock", n)
	}
	if got := noteLTs(t, s, tr); len(got) != 3 {
		t.Errorf("after the cut: notes %v, want three", got)
	}
}
