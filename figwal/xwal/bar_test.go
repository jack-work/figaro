package xwal

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func barredParent(t *testing.T) (*Store, string) {
	t.Helper()
	s := forkCacheStore(t, t.TempDir())
	t.Cleanup(func() { s.Close() })
	p, err := s.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(p, "main", 0, []byte(`"p0"`), nil); err != nil {
		t.Fatal(err)
	}
	return s, p
}

func refusedAsDeleted(t *testing.T, err error, trunk, what string) {
	t.Helper()
	if !errors.Is(err, ErrBeingDeleted) || !strings.Contains(err.Error(), trunk+" is being deleted") {
		t.Fatalf("%s: %v, want %q", what, err, trunk+" is being deleted")
	}
}

func TestABarRefusesBirthsAndHistoryMovesUntilItIsReleased(t *testing.T) {
	s, p := barredParent(t)
	own, err := s.Append(p, "main", 0, []byte(`"p1"`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(p, "main", 0, []byte(`"p2"`), nil); err != nil {
		t.Fatal(err)
	}
	other, err := s.SpawnUnderRoot()
	if err != nil {
		t.Fatal(err)
	}
	node := func(trunk string) string {
		n, ok := s.HeadNode(trunk)
		if !ok {
			t.Fatalf("no node for %s", trunk)
		}
		return n
	}
	child, err := s.ForkTail(p)
	if err != nil {
		t.Fatal(err)
	}
	first, second := s.BarBirths([]TrunkID{p}), s.BarBirths([]TrunkID{p})
	for _, when := range []string{"two bars stand", "one bar stands"} {
		_, err := s.ForkTail(p)
		refusedAsDeleted(t, err, p, when+": a fork at the tail")
		_, err = s.Trunks.ForkAt(p, own)
		refusedAsDeleted(t, err, p, when+": a fork at a record")
		refusedAsDeleted(t, s.Reparent(node(other), node(p)), p, when+": a move under it")
		refusedAsDeleted(t, s.Reparent(node(p), node(other)), p, when+": a move of it")
		if _, err := s.ForkTail(child); err != nil {
			t.Fatalf("%s: a fork of a trunk below it: %v", when, err)
		}
		if when == "two bars stand" {
			first()
		}
	}
	if _, err := s.Append(p, "main", 0, []byte(`"p3"`), nil); err != nil {
		t.Fatalf("an append under the bar: %v", err)
	}
	if _, err := s.ForkTail(other); err != nil {
		t.Fatalf("a fork of a trunk nobody barred: %v", err)
	}
	second()
	if _, err := s.ForkTail(p); err != nil {
		t.Fatalf("a fork after the bar is gone: %v", err)
	}
	if state := rootTopologyStateFor(s.Trunks.registryRoot); len(state.barred) != 0 {
		t.Fatalf("bars left behind: %v", state.barred)
	}
}

// What is dead and only waits to be unlinked stays barred with no holder to
// release it, and a trunk of the same name that comes later is not.
func TestABarUntilTheUnlinkEndsWithIt(t *testing.T) {
	s, p := barredParent(t)
	s.BarUntilUnlinked([]TrunkID{p})
	s.BarUntilUnlinked([]TrunkID{p})
	s.BarBirths([]TrunkID{p})()
	_, err := s.ForkTail(p)
	refusedAsDeleted(t, err, p, "a fork after another bar came and went")
	if err := s.RemoveExactly(p, []TrunkID{p}); err != nil {
		t.Fatal(err)
	}
	if state := rootTopologyStateFor(s.Trunks.registryRoot); len(state.barredForGood) != 0 {
		t.Fatalf("bars left behind: %v", state.barredForGood)
	}
}

// A birth in flight when the bar is set is on one of two sides. One that has
// not validated meets the bar. One that has validated holds the index lock
// until it is published, and setting the bar passes that lock: it is in the
// set whoever set the bar reads next.
func TestABirthInFlightIsPublishedBeforeABarReturnsOrRefusedByIt(t *testing.T) {
	for _, tc := range []struct {
		step string
		born bool
	}{{"registered", false}, {"written", false}, {"validated", true}, {"marker", true}} {
		t.Run(tc.step, func(t *testing.T) {
			s, p := barredParent(t)
			held := holdFirstBirthAt(s.Trunks, tc.step)
			defer held.release()
			type birth struct {
				child string
				err   error
			}
			born := make(chan birth, 1)
			go func() { c, err := s.ForkTail(p); born <- birth{c, err} }()
			held.wait(t)
			barred := make(chan func(), 1)
			go func() { barred <- s.BarBirths([]TrunkID{p}) }()
			var release func()
			select {
			case release = <-barred:
				if tc.born {
					t.Fatal("the bar returned while a validated birth was unpublished")
				}
			case <-time.After(100 * time.Millisecond):
				if !tc.born {
					t.Fatal("the bar waited for a birth it refuses")
				}
			}
			held.release()
			if release == nil {
				release = <-barred
			}
			defer release()
			listed := map[string]bool{}
			for _, n := range s.List() {
				listed[n.ID] = true
			}
			b := <-born
			if !tc.born {
				refusedAsDeleted(t, b.err, p, "a birth that had not validated")
				return
			}
			if b.err != nil || !listed[b.child] {
				t.Fatalf("a validated birth: child %q err %v, listed once the bar returned %v", b.child, b.err, listed[b.child])
			}
		})
	}
}

func TestRemoveExactlyTakesTheDecidedSetOrNothing(t *testing.T) {
	s, p := barredParent(t)
	child, err := s.ForkTail(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveExactly(p, []TrunkID{p}); !errors.Is(err, ErrRemovesMore) || !strings.Contains(err.Error(), child) {
		t.Fatalf("a removal that would take an undecided child: %v, want ErrRemovesMore naming it", err)
	}
	for _, id := range []string{p, child} {
		if _, err := s.Append(id, "main", 0, []byte(`"after"`), nil); err != nil {
			t.Fatalf("%s after a refused removal: %v", id, err)
		}
	}
	if err := s.RemoveExactly(p, []TrunkID{child, p}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{p, child} {
		if _, ok := s.HeadNode(id); ok {
			t.Fatalf("%s outlived its removal", id)
		}
	}
}
