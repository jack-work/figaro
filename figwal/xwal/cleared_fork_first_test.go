package xwal

import (
	"fmt"
	"testing"
)

// A cleared fork owns its channel from its first record. What its ancestors
// hold, or lack, says nothing about where its rows begin.
func TestAClearedForkBeginsAtItsOwnFirstRow(t *testing.T) {
	s := seamStore(t)
	add := func(trunk string, n int) {
		t.Helper()
		for range n {
			lt, err := s.Append(trunk, "main", 0, []byte(`{"m":1}`), nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Append(trunk, "notes", lt, fmt.Appendf(nil, `{"by":%q}`, trunk), nil); err != nil {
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
	bounds := func(trunk string, first, last uint64) {
		t.Helper()
		x, err := s.Head(trunk)
		if err != nil {
			t.Fatal(err)
		}
		defer x.Close()
		if f, l, err := x.ChannelBounds("notes"); err != nil || f != first || l != last {
			t.Errorf("%s holds rows %d to %d (%v), want %d to %d", trunk, f, l, err, first, last)
		}
	}
	top, err := s.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	add(top, 4)
	middle, err := s.ForkTail(top)
	if err != nil {
		t.Fatal(err)
	}
	add(middle, 1)
	leaf, err := s.ForkTail(middle)
	if err != nil {
		t.Fatal(err)
	}
	add(leaf, 1)
	bounds(leaf, 1, 6)
	for _, trunk := range []string{top, leaf} {
		if err := s.Clear(trunk, "notes"); err != nil {
			t.Fatal(err)
		}
	}
	add(leaf, 3)
	bounds(leaf, 1, 3)

	child, err := s.ForkTail(leaf)
	if err != nil {
		t.Fatal(err)
	}
	bounds(child, 1, 3)
	add(leaf, 1)
	if rows := lateRows(t, s, child); len(rows) != 3 {
		t.Errorf("the fork of the cleared fork shows %d rows, want the 3 it was born with", len(rows))
	}
}

func lateRows(t *testing.T, s *Store, trunk string) []Record {
	t.Helper()
	rows, err := s.RecordsFrom(trunk, "notes", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}
