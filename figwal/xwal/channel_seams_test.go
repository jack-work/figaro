package xwal

import (
	"fmt"
	"slices"
	"testing"
)

// The seams are the first own positions along the fork chain that a reader of
// the last fork passes. A cleared fork owns its whole channel, so nobody sees
// past it.
func TestTheSeamsAreTheBasesAReaderPasses(t *testing.T) {
	s := seamStore(t)
	trunk, err := s.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	add := func(trunk string, n int) {
		t.Helper()
		for i := range n {
			lt, err := s.Append(trunk, "main", 0, fmt.Appendf(nil, `{"m":%d}`, i), nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Append(trunk, "notes", lt, fmt.Appendf(nil, `{"n":%d}`, i), nil); err != nil {
				t.Fatal(err)
			}
		}
		x, err := s.Head(trunk)
		if err != nil {
			t.Fatal(err)
		}
		defer x.Close()
		if err := x.SyncCoherent(); err != nil {
			t.Fatal(err)
		}
	}
	want := func(trunk string, seams ...uint64) {
		t.Helper()
		x, err := s.Head(trunk)
		if err != nil {
			t.Fatal(err)
		}
		defer x.Close()
		l, err := x.channel("notes").Log()
		if err != nil {
			t.Fatal(err)
		}
		if got := seamsOf(l); !slices.Equal(got, seams) {
			t.Errorf("seams of %s: %v, want %v", trunk, got, seams)
		}
	}
	add(trunk, 3)
	want(trunk)
	fork, err := s.ForkTail(trunk)
	if err != nil {
		t.Fatal(err)
	}
	want(fork, 4)
	add(fork, 2)
	leaf, err := s.ForkTail(fork)
	if err != nil {
		t.Fatal(err)
	}
	add(leaf, 1)
	want(leaf, 6, 4)
	tip, err := s.ForkTail(leaf)
	if err != nil {
		t.Fatal(err)
	}
	want(tip, 7, 6, 4)
	if err := s.Clear(leaf, "notes"); err != nil {
		t.Fatal(err)
	}
	want(leaf)
	want(tip, 7)
	want(fork, 4)
	for trunk, meets := range map[string]bool{fork: true, leaf: true, tip: false} {
		x, err := s.Head(trunk)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := x.InheritedMeetsOwn("notes"); err != nil || got != meets {
			t.Errorf("%s: its inherited rows meet its own: %v (%v), want %v", trunk, got, err, meets)
		}
		x.Close()
	}
}
