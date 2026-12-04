package xwal

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"
)

// The journal answers for spawns of new trunks, for a move of a node (every
// trunk at or below it changes lineage) and for a drop of whole trunks.
// Anything else that can change an existing trunk is a barrier the caller
// answers with a full walk.
func TestTheChangeJournalAnswersForSpawnsMovesAndDrops(t *testing.T) {
	x := newIndex(nil)
	x.SpawnFlat("", "n0", "t0", "conversation")
	v0 := x.Version()

	x.SpawnFlat("n0", "n1", "t1", "conversation")
	x.SpawnFlat("n0", "n2", "", "loadout")
	x.SpawnFlat("n1", "n3", "t2", "conversation")
	d, ok := x.ChangedSince(v0)
	if !ok || d.At != x.Version() || !slices.Equal(d.Born, []string{"t1", "t2"}) || len(d.Relined)+len(d.Dropped) != 0 {
		t.Fatalf("after three spawns: %+v ok %v", d, ok)
	}
	if d, ok := x.ChangedSince(x.Version()); !ok || !d.Empty() {
		t.Fatalf("nothing since now: %+v ok %v", d, ok)
	}

	v1 := x.Version()
	x.SpawnFlat("n3", "n4", "t3", "conversation")
	v2 := x.Version()
	x.Reparent("n1", "")
	d, ok = x.ChangedSince(v2)
	if !ok || !slices.Equal(sorted(d.Relined), []string{"t1", "t2", "t3"}) || len(d.Born)+len(d.Dropped) != 0 {
		t.Fatalf("a move of n1 must reline it and everything below it: %+v ok %v", d, ok)
	}
	if d, ok := x.ChangedSince(v1); !ok || !slices.Equal(d.Born, []string{"t3"}) || !slices.Equal(sorted(d.Relined), []string{"t1", "t2"}) {
		t.Fatalf("a trunk born and then moved is still new to the caller: %+v ok %v", d, ok)
	}

	v3 := x.Version()
	x.Drop([]string{"n3", "n4"})
	d, ok = x.ChangedSince(v3)
	if !ok || !slices.Equal(sorted(d.Dropped), []string{"t2", "t3"}) || len(d.Born)+len(d.Relined) != 0 {
		t.Fatalf("a drop of a whole subtree: %+v ok %v", d, ok)
	}

	barriers := []struct {
		name   string
		mutate func()
	}{
		{"head move", func() { x.SpawnFlat("n1", fmt.Sprint("m", x.Version()), "t1", "conversation") }},
		{"drop leaving a node under a dropped one", func() {
			x.SpawnFlat("n0", "p", "tp", "conversation")
			x.SpawnFlat("p", "c", "tc", "conversation")
			x.Drop([]string{"p"})
		}},
		{"rebuild", func() { _ = x.RebuildFrom(t.TempDir(), nil) }},
	}
	for _, b := range barriers {
		before := x.Version()
		b.mutate()
		if _, ok := x.ChangedSince(before); ok {
			t.Fatalf("%s: the journal answered across a barrier", b.name)
		}
		after := x.Version()
		x.SpawnFlat("", fmt.Sprint("k", after), fmt.Sprint("tk", after), "conversation")
		if d, ok := x.ChangedSince(after); !ok || len(d.Born) != 1 {
			t.Fatalf("%s: a spawn after the barrier: %+v ok %v", b.name, d, ok)
		}
	}
}

func sorted(s []string) []string { return slices.Sorted(slices.Values(s)) }

func TestTheChangeJournalRefusesPastItsEnd(t *testing.T) {
	x := newIndex(nil)
	start := x.Version()
	for i := 0; i <= changeJournal; i++ {
		x.SpawnFlat("", fmt.Sprint("n", i), fmt.Sprint("t", i), "conversation")
	}
	if _, ok := x.ChangedSince(start); ok {
		t.Fatal("answered for a version the journal no longer reaches")
	}
	if d, ok := x.ChangedSince(start + 1); !ok || len(d.Born) != changeJournal {
		t.Fatalf("the oldest version still covered: %d trunks ok %v", len(d.Born), ok)
	}
	before := x.Version()
	x.Reparent("n0", "")
	x.SpawnFlat("", "under", "", "loadout")
	for i := 0; i <= changeJournal; i++ {
		x.SpawnFlat("under", fmt.Sprint("u", i), fmt.Sprint("tu", i), "conversation")
	}
	moved := x.Version()
	x.Reparent("under", "n0")
	if _, ok := x.ChangedSince(moved); ok {
		t.Fatal("a move of more trunks than the journal holds answered without a walk")
	}
	if _, ok := x.ChangedSince(before); ok {
		t.Fatal("answered across an overflowing move")
	}
}

// A purge detaches a survivor and drops a parent; the topology list patches
// the trunks those touched instead of walking every trunk again, and the
// patched list is the one a walk builds.
func TestAListAfterADetachAndADropPatchesWithoutAWalk(t *testing.T) {
	f, parent := seedMapTrunk(t, filepath.Join(t.TempDir(), "f"))
	for i := range 3 {
		if _, _, err := f.Append(parent, 0, fmt.Appendf(nil, `"p%d"`, i), nil); err != nil {
			t.Fatal(err)
		}
	}
	child, err := f.ForkTail(parent)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.ForkTail(child); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if _, err := f.SpawnUnderRoot(); err != nil {
			t.Fatal(err)
		}
	}
	prev, at := f.ListLight(), f.Version()
	if err := f.Detach(f.head(child)); err != nil {
		t.Fatal(err)
	}
	if err := f.Remove(parent, false); err != nil {
		t.Fatal(err)
	}
	got, _, walked := f.ListLightSince(prev, at)
	if walked {
		t.Fatal("a detach and a removal made the list walk every trunk")
	}
	if want := f.ListLight(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("patched list\n%v\nwant the walked one\n%v", got, want)
	}
}
