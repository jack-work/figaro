package xwal

import (
	"errors"
	"path/filepath"
	"testing"
)

// The cut is only made on the rows that were read, and never on one a fork reads.
func TestCutToAsideRefusesWhatItsCallerDidNotSee(t *testing.T) {
	cases := []struct {
		name   string
		before func(t *testing.T, s *Store, trunk string)
		cut    func(from, last uint64) (uint64, uint64)
		left   uint64
		kept   bool
		err    error
	}{
		{name: "nothing happened", kept: true},
		{name: "a row was written", left: 5, err: ErrChannelMoved,
			before: func(t *testing.T, s *Store, trunk string) { asideRowsOn(t, s, trunk, 1) }},
		{name: "a fork was born", left: 4, err: ErrChannelMoved,
			before: func(t *testing.T, s *Store, trunk string) {
				if _, err := s.ForkTail(trunk); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "the tail alone is cut", left: 2, kept: true,
			cut: func(from, last uint64) (uint64, uint64) { return 3, last }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := seamStore(t)
			trunk, err := s.SpawnUnderRoot()
			if err != nil {
				t.Fatal(err)
			}
			asideRowsOn(t, s, trunk, 4)
			from, last, err := s.UnsharedRows(trunk, "notes")
			if err != nil || from != 1 || last != 4 {
				t.Fatalf("own rows %d to %d: %v", from, last, err)
			}
			if c.before != nil {
				c.before(t, s, trunk)
			}
			if c.cut != nil {
				from, last = c.cut(from, last)
			}
			if err := s.CutToAside(trunk, "notes", from, last, []byte("kept")); !errors.Is(err, c.err) {
				t.Fatalf("cut: %v, want %v", err, c.err)
			}
			x, err := s.Head(trunk)
			if err != nil {
				t.Fatal(err)
			}
			_, left, _ := x.ChannelBounds("notes")
			x.Close()
			asides, err := s.Asides(trunk, "notes")
			if err != nil || left != c.left || (len(asides) == 1) != c.kept {
				t.Fatalf("%d rows left, %d asides (%v), want %d rows, kept %v", left, len(asides), err, c.left, c.kept)
			}
			asideRowsOn(t, s, trunk, 1)
			if x, err = s.Head(trunk); err != nil {
				t.Fatal(err)
			}
			_, next, _ := x.ChannelBounds("notes")
			x.Close()
			if next != c.left+1 {
				t.Fatalf("the next row is %d, want %d", next, c.left+1)
			}
			if err := s.Clear(trunk, "notes"); err != nil {
				t.Fatal(err)
			}
			if files, _ := filepath.Glob(filepath.Join(s.root, "notes", "*", asideName)); len(files) != 0 {
				t.Fatalf("a clear left %v", files)
			}
		})
	}
}

func asideRowsOn(t *testing.T, s *Store, trunk string, n int) {
	t.Helper()
	for range n {
		lt, err := s.Append(trunk, "main", 0, []byte(`{}`), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Append(trunk, "notes", lt, []byte(`{}`), nil); err != nil {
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

func TestAnAsideWithForksIsNotDropped(t *testing.T) {
	s := seamStore(t)
	trunk, err := s.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	asideRowsOn(t, s, trunk, 2)
	if err := s.CutToAside(trunk, "notes", 1, 2, []byte("kept")); err != nil {
		t.Fatal(err)
	}
	fork, err := s.ForkTail(trunk)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DropAside(trunk, "notes"); !errors.Is(err, ErrChannelMoved) {
		t.Fatalf("dropped under a fork: %v", err)
	}
	got, err := s.Asides(fork, "notes")
	if err != nil || len(got) != 1 || got[0].Trunk != trunk {
		t.Fatalf("the fork reads %v: %v", got, err)
	}
}
