package xwal

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
)

// A figaro whose last records a retired store could not flush (a full disk)
// refuses to open until they are on the disk. A fork of it did not: its open
// read the parent's log from the disk, without those records, into the new
// store. The parent then took that short log: it read without its last
// records, gave an LT out twice, and refused every write until a restart.
func TestAForkRefusesWhileItsParentIsUnflushed(t *testing.T) {
	for _, forkLoaded := range []bool{false, true} {
		t.Run(fmt.Sprintf("fork loaded beside its parent: %v", forkLoaded), func(t *testing.T) {
			dir := t.TempDir()
			s := bufferedStore(t, dir)
			parent, err := s.SpawnUnderRoot()
			if err != nil {
				t.Fatal(err)
			}
			first, err := s.Append(parent, "ir", 0, []byte(`{"i":0}`), nil)
			if err != nil {
				t.Fatal(err)
			}
			durableNow(t, s)
			fork, err := s.ForkTail(parent)
			if err != nil {
				t.Fatal(err)
			}
			grandchild, err := s.ForkTail(fork)
			if err != nil {
				t.Fatal(err)
			}
			s.Trunks.retireHot()
			if _, err := s.Append(parent, "ir", 0, []byte(`{"i":1}`), nil); err != nil {
				t.Fatal(err)
			}
			if forkLoaded {
				if _, _, err := s.Read(fork, "ir", first); err != nil {
					t.Fatal(err)
				}
			}

			node, _ := s.HeadNode(parent)
			var full atomic.Bool
			full.Store(true)
			s.Trunks.testHeadSync = func(key string) error {
				if full.Load() && key == node {
					return errors.New("no space left on device")
				}
				return nil
			}
			s.Trunks.retireHot()
			for name, id := range map[string]string{"the parent": parent, "the fork": fork, "the fork's fork": grandchild} {
				if _, _, err := s.Read(id, "ir", first); err == nil || !strings.Contains(err.Error(), "could not flush") {
					t.Errorf("%s reads with %v while the parent is unflushed, want the could-not-flush refusal", name, err)
				}
			}
			full.Store(false)
			if _, payload, err := s.Read(fork, "ir", first); err != nil || string(payload) != `{"i":0}` {
				t.Errorf("once the disk has room the fork reads %s, %v", payload, err)
			}
			if lt, err := s.Append(parent, "ir", 0, []byte(`{"i":2}`), nil); err != nil || lt != first+2 {
				t.Errorf("the parent's next append got LT %d, %v, want LT %d", lt, err, first+2)
			}
			if err := s.Close(); err != nil {
				t.Fatalf("closing the store: %v", err)
			}

			again := bufferedStore(t, dir)
			defer again.Close()
			for i := range uint64(3) {
				_, payload, err := again.Read(parent, "ir", first+i)
				if want := fmt.Sprintf(`{"i":%d}`, i); err != nil || string(payload) != want {
					t.Errorf("the parent's record %d reads %s, %v, want %s", i, payload, err, want)
				}
			}
		})
	}
}

// Every open passes this question, so without a retired store it must cost
// what it did: it looks for no parents at all.
func TestAnOpenLooksForNoParentsWhileNoStoreIsRetired(t *testing.T) {
	s := bufferedStore(t, t.TempDir())
	defer s.Close()
	parent, err := s.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	fork, err := s.ForkTail(parent)
	if err != nil {
		t.Fatal(err)
	}
	node, _ := s.HeadNode(fork)
	var asked atomic.Int32
	parentOf := s.Trunks.cfg.ParentOf
	s.Trunks.cfg.ParentOf = func(key string) string {
		asked.Add(1)
		return parentOf(key)
	}
	s.Trunks.hotMu.Lock()
	err = s.Trunks.unflushedLocked(node)
	s.Trunks.hotMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if n := asked.Load(); n != 0 {
		t.Errorf("an open looked for parents %d times although no store is retired", n)
	}
}
