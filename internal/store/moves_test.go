package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/jack-work/figaro/figwal/xwal"
)

func departureOf(token, to string, ids ...string) Departure {
	var c xwal.Component
	for i, id := range ids {
		n := xwal.ComponentNode{Key: "n" + id, Kind: "conversation", Trunk: id}
		if i > 0 {
			n.From = "n" + ids[0]
		}
		c.Nodes = append(c.Nodes, n)
	}
	return Departure{Token: token, To: to, Component: c, Facts: map[string]MovedFacts{ids[0]: {MintedBy: "user:1000"}}}
}

// What a node remembers about arias that left survives a restart: a pending
// departure stays pending, a final one forwards, and an aborted one forwards
// nothing.
func TestDeparturesSurviveAReopen(t *testing.T) {
	root := t.TempDir()
	m, err := OpenMoves(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []Departure{departureOf("t1", "nb", "a", "b"), departureOf("t2", "nc", "c"), departureOf("t3", "nd", "d")} {
		if err := m.Depart(d); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Settle("t1"); err != nil {
		t.Fatal(err)
	}
	if err := m.Abort("t3"); err != nil {
		t.Fatal(err)
	}
	if err := m.Depart(departureOf("t4", "nb", "a")); err == nil {
		t.Fatal("an aria departed twice")
	}

	m, err = OpenMoves(root)
	if err != nil {
		t.Fatal(err)
	}
	if ts, ok := m.Tombstone("b"); !ok || ts.To != "nb" || ts.State != MoveFinal {
		t.Fatalf("b: %+v %v", ts, ok)
	}
	if ts, ok := m.Tombstone("a"); !ok || ts.Facts.MintedBy != "user:1000" {
		t.Fatalf("a lost its facts: %+v", ts)
	}
	if ts, ok := m.Tombstone("c"); !ok || ts.State != MovePending {
		t.Fatalf("c: %+v %v", ts, ok)
	}
	if _, ok := m.Tombstone("d"); ok {
		t.Fatal("an aborted move forwards")
	}
	if err := m.Depart(departureOf("t5", "nb", "d")); err != nil {
		t.Fatalf("an aborted move holds its aria: %v", err)
	}
	if err := m.Cancel("t3"); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Tombstone("d"); !ok {
		t.Fatal("cancelling an old aborted move dropped a newer departure of the same aria")
	}
}

// An aria that comes back drops its forwarding address; the rest of its old
// tree keeps forwarding.
func TestAReturningAriaIsReclaimed(t *testing.T) {
	root := t.TempDir()
	m, err := OpenMoves(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Depart(departureOf("t1", "nb", "a", "b")); err != nil {
		t.Fatal(err)
	}
	if err := m.Settle("t1"); err != nil {
		t.Fatal(err)
	}
	if err := m.Arrive(Arrival{Token: "t2", From: "nb", IDs: []string{"b"}}); err != nil {
		t.Fatal(err)
	}
	if err := m.Reclaim(mustArrival(t, m, "t2")); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Tombstone("b"); ok {
		t.Fatal("b came back and still forwards")
	}
	if _, ok := m.Tombstone("a"); !ok {
		t.Fatal("a stopped forwarding")
	}
	if err := m.Arrive(Arrival{Token: "t3", From: "nb", IDs: []string{"a"}}); err != nil {
		t.Fatal(err)
	}
	if err := m.Reclaim(mustArrival(t, m, "t3")); err != nil {
		t.Fatal(err)
	}
	m, err = OpenMoves(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Departures()) != 0 || len(m.MatchTombstones("", -1)) != 0 {
		t.Fatalf("an emptied departure was kept: %+v", m.Departures())
	}
}

// An arrival that never landed must not reclaim a move away made after it:
// the aria left again, and that departure is the one that forwards it.
func TestAnArrivalReclaimsOnlyTheDeparturesBeforeIt(t *testing.T) {
	root := t.TempDir()
	m, err := OpenMoves(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Depart(departureOf("t1", "nb", "a")); err != nil {
		t.Fatal(err)
	}
	if err := m.Arrive(Arrival{Token: "t2", From: "nb", IDs: []string{"a"}}); err != nil {
		t.Fatal(err)
	}
	if err := m.Reclaim(mustArrival(t, m, "t2")); err != nil {
		t.Fatal(err)
	}
	if err := m.Depart(departureOf("t3", "nb", "a")); err != nil {
		t.Fatal(err)
	}
	m, err = OpenMoves(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Reclaim(mustArrival(t, m, "t2")); err != nil {
		t.Fatal(err)
	}
	if tomb, ok := m.Tombstone("a"); !ok || tomb.To != "nb" {
		t.Fatal("an old arrival reclaimed the departure made after it: the aria is forwarded nowhere")
	}
	if _, ok := m.Departure("t3"); !ok {
		t.Fatal("the later departure is gone")
	}
}

func mustArrival(t *testing.T, m *Moves, token string) Arrival {
	t.Helper()
	a, ok := m.Arrival(token)
	if !ok {
		t.Fatalf("no arrival %s", token)
	}
	return a
}

func TestALandThatKeepsFailingSaysSoOnce(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes through a read-only directory")
	}
	m, err := OpenMoves(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Arrive(Arrival{Token: "t1", From: "nb", IDs: []string{"a"}}); err != nil {
		t.Fatal(err)
	}
	in := filepath.Join(m.dir, "in")
	if err := os.Chmod(in, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(in, 0o700) })
	first := m.Land("t1")
	if first == nil || errors.Is(first, ErrLandStillFailing) {
		t.Fatalf("the first failed land: %v", first)
	}
	if again := m.Land("t1"); !errors.Is(again, ErrLandStillFailing) {
		t.Fatalf("a land failing again is not told apart from the first: %v", again)
	}
	if a := mustArrival(t, m, "t1"); a.Landed {
		t.Fatal("a land that failed is recorded as landed")
	}
	os.Chmod(in, 0o700)
	if err := m.Land("t1"); err != nil {
		t.Fatal(err)
	}
}

// An arrival written before arrivals carried an order says nothing about which
// came first: it must not reclaim a departure that does carry one.
func TestAnArrivalOfUnknownOrderReclaimsNoOrderedDeparture(t *testing.T) {
	m, err := OpenMoves(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Depart(departureOf("t1", "nb", "a")); err != nil {
		t.Fatal(err)
	}
	if err := m.Reclaim(Arrival{Token: "t0", From: "nb", IDs: []string{"a"}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Tombstone("a"); !ok {
		t.Fatal("an arrival of unknown order reclaimed a departure recorded in order")
	}
}

// The order continues across a reopen from whatever records are on disk: an
// arrival after a reopen with only departures on disk is later than all of
// them, not tied with the first.
func TestTheOrderOfMovesContinuesAcrossAReopen(t *testing.T) {
	root := t.TempDir()
	m, err := OpenMoves(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Depart(departureOf("t1", "nb", "a")); err != nil {
		t.Fatal(err)
	}
	if err := m.Depart(departureOf("t2", "nb", "b")); err != nil {
		t.Fatal(err)
	}
	if m, err = OpenMoves(root); err != nil {
		t.Fatal(err)
	}
	if err := m.Arrive(Arrival{Token: "t3", From: "nb", IDs: []string{"b"}}); err != nil {
		t.Fatal(err)
	}
	if err := m.Reclaim(mustArrival(t, m, "t3")); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Tombstone("b"); ok {
		t.Fatal("an arrival after a reopen was ordered before the departure on disk")
	}
}
