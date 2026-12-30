package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/hierarchy"
	"github.com/jack-work/figaro/internal/hierarchy/hierarchytest"
)

var errCutBetweenSeals = errors.New("cut between two seals")

// cutAt runs a delete that stops, as a crash does, when the hook says so.
func cutAt(t *testing.T, b *XwalBackend, remove func() error) {
	t.Helper()
	defer func() {
		b.formSealing, b.removeStage = nil, nil
		if r := recover(); r != nil && r != errCutBetweenSeals {
			panic(r)
		}
	}()
	if err := remove(); err != nil {
		t.Fatalf("the delete ended before the cut: %v", err)
	}
	t.Fatal("the delete was not cut")
}

func cutBeforeSealing(b *XwalBackend, id string) {
	b.formSealing = func(at string) {
		if at == id {
			panic(errCutBetweenSeals)
		}
	}
}

func pass(b *XwalBackend) int {
	b.ReconcileStudyIndex()
	return b.CollectHusks()
}

func (f strandedForks) onTheNextStart(t *testing.T, dir string) strandedForks {
	t.Helper()
	f.b.Close()
	f.b = drawnBackend(t, elsewhere(t, dir))
	f.narrow = &narrowings{b: f.b}
	f.b.SetDetachCarry(f.narrow.carry)
	return f
}

func requireTakesWrites(t *testing.T, b *XwalBackend, id string) {
	t.Helper()
	if _, err := b.ApplyForm(id, setPatch(map[string]string{"written": "after"})); err != nil {
		t.Fatalf("%s lives and takes no write: %v", id, err)
	}
}

// A form sealed for a delete is deleted. The pass finishes, forward, what a
// delete left when it stopped after a seal; what was not sealed lives.
func TestADeleteCutBetweenItsSealsIsFinishedByTheNextPass(t *testing.T) {
	for _, tc := range []struct {
		name         string
		cutAtDecided bool
		studied      bool
	}{
		{name: "one of two is sealed"},
		{name: "one of two is sealed, and studied", studied: true},
		{name: "both are sealed", cutAtDecided: true},
		{name: "both are sealed, one studied", cutAtDecided: true, studied: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			f := strandedForkIn(t, dir)
			if tc.studied {
				f.study(t, f.forkee)
			}
			if tc.cutAtDecided {
				f.b.removeStage = func(_, stage string) {
					if stage == "decided" {
						panic(errCutBetweenSeals)
					}
				}
			} else {
				cutBeforeSealing(f.b, f.doomed)
			}
			cutAt(t, f.b, func() error { return f.remove(true, 0) })
			f = f.onTheNextStart(t, dir)
			if f.b.Buried(f.forkee) {
				t.Fatal("the fixture's delete got as far as a burial")
			}
			pass(f.b)
			_, here := f.b.store.trunks.Kind(f.forkee)
			if here != tc.studied || f.b.IsHusk(f.forkee) != tc.studied {
				t.Fatalf("the sealed fork is here %v and a husk %v, want %v", here, f.b.IsHusk(f.forkee), tc.studied)
			}
			switch _, here := f.b.store.trunks.Kind(f.doomed); {
			case !tc.cutAtDecided:
				if !here || f.b.Buried(f.doomed) {
					t.Fatal("a figaro that was never sealed went with the others")
				}
				requireTakesWrites(t, f.b, f.doomed)
				return
			case tc.studied:
				if !f.b.IsHusk(f.doomed) {
					t.Fatal("the parent of a husk is not a husk")
				}
			case here:
				t.Fatal("the sealed root is still here")
			}
			f.requireFree(t, f.survive, wide)
		})
	}
}

// The same without a crash: the delete fails after its first seal. What it had
// sealed is hidden at once and goes with the next pass, or with the delete that
// is asked again, for which it is no child any more.
func TestADeleteThatFailsAfterASealHandsOnWhatItSealed(t *testing.T) {
	for _, again := range []bool{false, true} {
		t.Run(map[bool]string{false: "to the pass", true: "to the next delete"}[again], func(t *testing.T) {
			f := strandedFork(t)
			f.b.formSealing = func(id string) {
				if id != f.doomed {
					return
				}
				doomed, err := f.b.form(id)
				if err != nil {
					t.Error(err)
					return
				}
				doomed.failed.Store(&formFailure{err: errors.New("the disk said no")})
			}
			err := f.remove(true, 0)
			var partly *hierarchy.PartlyGoneError
			if !errors.As(err, &partly) || !slices.Equal(partly.Gone, []string{f.forkee}) || !slices.Equal(partly.Spared, []string{f.doomed}) {
				t.Fatalf("the delete: %v, want %s gone and %s spared", err, f.forkee, f.doomed)
			}
			f.b.formSealing = nil
			f.b.dropForm(f.doomed)
			if !f.b.Buried(f.forkee) {
				t.Fatal("the sealed fork can still be seen")
			}
			requireTakesWrites(t, f.b, f.doomed)
			if again {
				if err := f.b.Remove(f.doomed, false); err != nil {
					t.Fatalf("asked again: %v", err)
				}
				if _, here := f.b.store.trunks.Kind(f.doomed); here {
					t.Fatal("asked again, and it still stands")
				}
			} else if n := pass(f.b); n != 1 {
				t.Fatalf("collected %d, want the one that was sealed", n)
			}
			if _, here := f.b.store.trunks.Kind(f.forkee); here {
				t.Fatal("the sealed fork is still in the store")
			}
			requireTakesWrites(t, f.b, f.survive)
		})
	}
}

// The burial mark of an answered delete is a plain file and may be lost. The
// seal is not, and it is enough.
func TestAnAnsweredDeleteWhoseMarkIsLostStaysADelete(t *testing.T) {
	dir := t.TempDir()
	f := strandedForkIn(t, dir)
	f.study(t, f.doomed)
	if err := f.remove(true, 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.b.metaPath(f.doomed)); err != nil {
		t.Fatal(err)
	}
	f = f.onTheNextStart(t, dir)
	if f.b.Buried(f.doomed) {
		t.Fatal("the fixture still holds the mark")
	}
	if n := pass(f.b); n != 0 {
		t.Fatalf("collected %d, and the form is studied", n)
	}
	if !f.b.IsHusk(f.doomed) {
		t.Fatal("a deleted figaro lives again")
	}
	if _, err := f.b.Studied(f.doomed); err != nil {
		t.Fatalf("its studier lost it: %v", err)
	}
}

// Nothing that a living figaro still reads through is hidden: the pass leaves
// it as it is, finishes what it can, and comes back.
func TestASealedFormStaysUntilItsSurvivorCanBeCutFree(t *testing.T) {
	dir := t.TempDir()
	f := strandedForkIn(t, dir)
	f.b.removeStage = func(_, stage string) {
		if stage == "decided" {
			panic(errCutBetweenSeals)
		}
	}
	cutAt(t, f.b, func() error { return f.remove(true, 0) })
	f = f.onTheNextStart(t, dir)
	f.b.SetDetachCarry(func([]string) error { return errors.New("the scopes cannot be read") })
	if n := pass(f.b); n != 1 {
		t.Fatalf("collected %d, want the fork that nobody reads through", n)
	}
	if f.b.Buried(f.doomed) {
		t.Fatal("a form was hidden under a survivor who still reads through it")
	}
	f.b.SetDetachCarry(f.narrow.carry)
	if n := pass(f.b); n != 1 {
		t.Fatalf("collected %d, want the root", n)
	}
	f.requireFree(t, f.survive, wide)
}

func boardUnread(b *XwalBackend, id string) (readsAgain func()) {
	b.dropForm(id)
	b.forgetReadable(id)
	check := b.checkChannel
	b.checkChannel = func(node, channel string) error {
		if node == id && channel == chanForm {
			return &os.PathError{Op: "read", Path: id, Err: syscall.EIO}
		}
		return check(node, channel)
	}
	return func() { b.checkChannel = check }
}

func warnings(t *testing.T) *bytes.Buffer {
	t.Helper()
	said, before := new(bytes.Buffer), slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(said, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(before) })
	return said
}

func (f strandedForks) stopBetweenSealAndBurial(t *testing.T) {
	t.Helper()
	f.b.removeStage = func(_, stage string) {
		if stage == "decided" {
			panic(errCutBetweenSeals)
		}
	}
	cutAt(t, f.b, func() error { return f.remove(true, 0) })
}

func (f strandedForks) requireUnderTheSealed(t *testing.T, child string, normalized bool) {
	t.Helper()
	if !f.b.doomed(f.doomed) || f.b.Buried(f.doomed) {
		t.Fatal("control: the root is not sealed and in sight")
	}
	if up, _ := f.b.store.TopologyAdjacency().From(child); up != f.doomed {
		t.Fatalf("control: the history of %s runs through %q", child, up)
	}
	if got := f.b.store.tree.Normalized(); got != normalized {
		t.Fatalf("control: the tree is normalized: %v, want %v", got, normalized)
	}
}

func (f strandedForks) requireUntouched(t *testing.T, child string) {
	t.Helper()
	if up, _ := f.b.store.TopologyAdjacency().From(child); up != f.doomed {
		t.Fatalf("%s was cut free: its history begins at %q", child, up)
	}
	if up, drawn := f.b.store.tree.Edges()[child]; drawn {
		t.Fatalf("%s was given a place, under %s", child, up)
	}
}

// A figaro can stand under a sealed one by its history alone, without an edge:
// its form did not open when the delete sealed the others, or it is a fork of
// an older record, born after the stop and before the pass, and the tree was
// normalized meanwhile. The pass looks for it whatever the tree says. One that
// cannot be read may be alive or sealed too: what it reads through stays until
// that is known.
func TestThePassFindsWhoStandsUnderASealedFigaroByHistoryAlone(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lives bool
		stop  func(t *testing.T, f strandedForks, dir string) (after strandedForks, child string)
	}{
		{"its form did not open at its seal", true, func(t *testing.T, f strandedForks, dir string) (strandedForks, string) {
			if err := f.b.Remove(f.survive, false); err != nil {
				t.Fatal(err)
			}
			talk(t, f.b, f.forkee, 2, "beta")
			readsAgain := boardUnread(f.b, f.forkee)
			if _, err := f.b.FormState(f.forkee); !errors.Is(err, syscall.EIO) {
				t.Fatalf("control: the form reads: %v", err)
			}
			f.stopBetweenSealAndBurial(t)
			readsAgain()
			return f.onTheNextStart(t, dir), f.forkee
		}},
		{"it was born after the stop", true, func(t *testing.T, f strandedForks, dir string) (strandedForks, string) {
			if err := f.b.Remove(f.forkee, false); err != nil {
				t.Fatal(err)
			}
			ir, err := f.b.OpenFigIR(f.doomed)
			if err != nil {
				t.Fatal(err)
			}
			records := ir.ReadFrom(1, 0)
			talk(t, f.b, f.survive, 2, "beta")
			f.stopBetweenSealAndBurial(t)
			f = f.onTheNextStart(t, dir)
			child, _, err := f.b.ForkWith(f.survive, records[len(records)-1].LT, birth("late"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.b.Normalize(false); err != nil {
				t.Fatal(err)
			}
			return f, child
		}},
		{"it is sealed too", false, func(t *testing.T, f strandedForks, dir string) (strandedForks, string) {
			if err := f.b.Remove(f.survive, false); err != nil {
				t.Fatal(err)
			}
			f.stopBetweenSealAndBurial(t)
			return f.onTheNextStart(t, dir), f.forkee
		}},
	} {
		for _, unread := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{false: "", true: ", and does not read at the pass"}[unread], func(t *testing.T) {
				dir := t.TempDir()
				f, child := tc.stop(t, strandedForkIn(t, dir), dir)
				f.requireUnderTheSealed(t, child, true)
				if sealed := f.b.doomed(child); sealed == tc.lives {
					t.Fatalf("control: the child is sealed: %v", sealed)
				}
				before := viewAria(t, f.b, child).IR
				if unread {
					said, readsAgain := warnings(t), boardUnread(f.b, child)
					for range 2 {
						if n := pass(f.b); n != 0 || f.b.Buried(f.doomed) {
							t.Fatalf("collected %d, the root is hidden: %v; want it to wait", n, f.b.Buried(f.doomed))
						}
						f.requireUntouched(t, child)
					}
					if n := strings.Count(said.String(), "stays until those whose history runs through it can be read"); n != 1 {
						t.Errorf("two passes say %d times why the root waits, want once:\n%s", n, said)
					}
					readsAgain()
				}
				if n, want := pass(f.b), map[bool]int{true: 1, false: 2}[tc.lives]; n != want {
					t.Fatalf("collected %d, want %d", n, want)
				}
				if _, here := f.b.store.trunks.Kind(f.doomed); here {
					t.Fatal("the sealed root is still here")
				}
				if _, here := f.b.store.trunks.Kind(child); here != tc.lives {
					t.Fatalf("the child is here: %v, want %v", here, tc.lives)
				}
				if !tc.lives {
					return
				}
				after := viewAria(t, f.b, child)
				if !reflect.DeepEqual(after.IR, before) {
					t.Fatalf("the child holds\n%+v\nwant\n%+v", after.IR, before)
				}
				snap, err := f.b.FormState(child)
				if err != nil {
					t.Fatal(err)
				}
				for key, want := range map[string]string{narrowedKey: wide, "system.model": "m"} {
					if v := snap.Lookup(key); v == nil || *v != want {
						t.Errorf("the child holds %v under %s, want %q", v, key, want)
					}
				}
				requireTakesWrites(t, f.b, child)
			})
		}
	}
}

// A dead figaro under a sealed one is no survivor of it: it is not cut free and
// gets no place, and the sealed one is hidden at once.
func TestAHuskIsNoSurvivorOfTheFigaroItStandsUnder(t *testing.T) {
	for _, normalized := range []bool{true, false} {
		t.Run(map[bool]string{true: "a normalized tree", false: "a tree with other places"}[normalized], func(t *testing.T) {
			dir := t.TempDir()
			f := strandedForkIn(t, dir)
			if err := f.b.Remove(f.survive, false); err != nil {
				t.Fatal(err)
			}
			if !normalized {
				_, other, err := f.b.Fork(f.home)
				if err != nil {
					t.Fatal(err)
				}
				if err := f.b.Arrange(map[string]string{other: f.studier}, nil, nil); err != nil {
					t.Fatal(err)
				}
			}
			f.study(t, f.forkee)
			if err := f.b.Remove(f.forkee, false); err != nil {
				t.Fatal(err)
			}
			f.stopBetweenSealAndBurial(t)
			f = f.onTheNextStart(t, dir)
			f.requireUnderTheSealed(t, f.forkee, normalized)
			if !f.b.IsHusk(f.forkee) {
				t.Fatal("control: the child is no husk")
			}
			said := warnings(t)
			if n := pass(f.b); n != 0 {
				t.Fatalf("collected %d, want none: the child is studied", n)
			}
			if !f.b.Buried(f.doomed) {
				t.Fatal("the sealed root is still in sight after the pass")
			}
			f.requireUntouched(t, f.forkee)
			if !f.b.IsHusk(f.forkee) {
				t.Fatal("the studied husk is no husk any more")
			}
			if strings.Contains(said.String(), "is not cut free") {
				t.Fatalf("the pass tried to cut a dead one free:\n%s", said)
			}
			if _, err := f.b.DropForm(f.studier, f.forkee); err != nil {
				t.Fatal(err)
			}
			if err := f.b.SettleDroppedStudy(f.studier, f.forkee); err != nil {
				t.Fatal(err)
			}
			if n := pass(f.b); n != 2 {
				t.Fatalf("collected %d once nobody studies the child, want both", n)
			}
		})
	}
}

func killsMeanwhile(t *testing.T, h *hierarchy.Hierarchy, id, when string) {
	t.Helper()
	killed := make(chan error, 1)
	go func() {
		_, err := h.Apply(context.Background(), hierarchy.Principal{Name: "test"}, hierarchy.Plan{Op: hierarchy.Kill, Node: id})
		killed <- err
	}()
	select {
	case err := <-killed:
		if err != nil {
			t.Errorf("a kill %s: %v", when, err)
		}
	case <-time.After(10 * time.Second):
		t.Errorf("a kill %s waits for the rest of the pass", when)
	}
}

// Each deleted figaro is hidden by itself and each tree unlinked by itself, so
// a kill waits for one of them, not for all that the pass found.
func TestAKillGoesThroughBetweenTwoDeletesOfAPass(t *testing.T) {
	b := drawnBackend(t, t.TempDir())
	ws := newWatchers(t, b, 4)
	for _, id := range ws[:2] {
		sealAsDeleted(t, b, id)
	}
	h := hierarchy.New(b.HierarchyEngine(), hierarchytest.Open{})
	left := map[string]string{"hidden": ws[2], "unlinked": ws[3]}
	b.removeStage = func(id, stage string) {
		if victim := left[stage]; victim != "" && slices.Contains(ws[:2], id) {
			delete(left, stage)
			killsMeanwhile(t, h, victim, "after the first was "+stage)
		}
	}
	if n := pass(b); n != 2 {
		t.Errorf("collected %d, want both", n)
	}
	b.removeStage = nil
	if len(left) != 0 {
		t.Fatalf("control: never seen: %v", left)
	}
	for _, id := range ws {
		if _, here := b.store.trunks.Kind(id); here {
			t.Errorf("%s is still here", id)
		}
	}
}

// Between the choice of what goes and its unlink a move can depart with it. The
// move unlinks it itself then, and would never end if it found it gone.
func TestAPassLeavesWhatDepartsMeanwhile(t *testing.T) {
	b := drawnBackend(t, t.TempDir())
	src := newWatchers(t, b, 1)[0]
	sealAsDeleted(t, b, src)
	c, err := b.Component(src)
	if err != nil {
		t.Fatal(err)
	}
	b.removeStage = func(id, stage string) {
		if id == src && stage == "decided" {
			b.removeStage = nil
			if err := b.moves.Depart(Departure{Token: "m1", To: "elsewhere", Component: c}); err != nil {
				t.Error(err)
			}
		}
	}
	if n := pass(b); n != 0 {
		t.Errorf("collected %d out of a departing component", n)
	}
	if _, here := b.store.trunks.Kind(src); !here {
		t.Fatal("the member of a departing component is gone")
	}
	if err := b.moves.Cancel("m1"); err != nil {
		t.Fatal(err)
	}
	if n := pass(b); n != 1 {
		t.Errorf("collected %d after the move was called off, want 1", n)
	}
}

// The place of a figaro that its history already draws there is an edge that
// says nothing, and the cleaning of the tree takes such an edge away. When that
// happens before the copy, the place is written once more after it.
func TestWhoIsCutFreeKeepsItsPlaceThroughACleaningOfTheTree(t *testing.T) {
	f := strandedFork(t)
	_, deep, err := f.b.Fork(f.survive)
	if err != nil {
		t.Fatal(err)
	}
	sealAsDeleted(t, f.b, f.doomed)
	cleaned := 0
	f.b.SetDetachCarry(func(ids []string) error {
		stale, err := f.b.store.CleanTopology(false)
		cleaned += len(stale)
		return errors.Join(err, f.narrow.carry(ids))
	})
	if n := pass(f.b); n != 1 {
		t.Errorf("collected %d, want the sealed figaro", n)
	}
	if cleaned == 0 {
		t.Fatal("control: the tree had nothing to clean")
	}
	if up, _ := f.b.store.tree.Parent(deep); up != f.survive {
		t.Errorf("it is drawn under %q, want %s", up, f.survive)
	}
	f.requireFree(t, f.survive, wide)
}

// The one it stood under can be killed while its history is copied. It is not
// written back under it then.
func TestWhoIsCutFreeIsNotPutUnderOneThatWasKilledMeanwhile(t *testing.T) {
	f := strandedFork(t)
	_, deep, err := f.b.Fork(f.survive)
	if err != nil {
		t.Fatal(err)
	}
	sealAsDeleted(t, f.b, f.doomed)
	killed := false
	f.b.SetDetachCarry(func(ids []string) error {
		if slices.Contains(ids, deep) && !killed {
			killed = true
			if _, err := f.b.store.CleanTopology(false); err != nil {
				return err
			}
			sealAsDeleted(t, f.b, f.survive)
		}
		return f.narrow.carry(ids)
	})
	pass(f.b)
	if !killed {
		t.Fatal("control: its history was never copied")
	}
	if up, _ := f.b.store.tree.Parent(deep); up == f.survive {
		t.Error("it is drawn under one that is being deleted")
	}
	requireTakesWrites(t, f.b, deep)
}

// The pass copies the history of everybody it cuts free. A kill waits for none
// of the others meanwhile: it can take the next one before its turn comes.
func TestAKillGoesThroughBetweenTwoCopiesOfAPass(t *testing.T) {
	f := strandedFork(t)
	sealAsDeleted(t, f.b, f.doomed)
	h := hierarchy.New(f.b.HierarchyEngine(), hierarchytest.Open{})
	var first, other string
	f.b.SetDetachCarry(func(ids []string) error {
		f.b.SetDetachCarry(f.narrow.carry)
		first, other = ids[0], f.survive
		if first == f.survive {
			other = f.forkee
		}
		killsMeanwhile(t, h, other, "between two copies")
		return f.narrow.carry(ids)
	})
	if n := pass(f.b); n != 1 {
		t.Errorf("collected %d, want the sealed figaro", n)
	}
	if first == "" {
		t.Fatal("control: the pass cut nobody free")
	}
	if _, here := f.b.store.trunks.Kind(other); here {
		t.Errorf("%s was killed and is still here", other)
	}
	if !slices.Equal(f.narrow.carried, []string{first}) {
		t.Errorf("carried for %v, want %s alone", f.narrow.carried, first)
	}
	requireTakesWrites(t, f.b, first)
}

// A pass that stops between two copies has put everybody in place before the
// first one. The next pass cuts the rest free and ends the delete.
func TestAPassCutBetweenTwoCopiesLeavesEverybodyInPlace(t *testing.T) {
	dir := t.TempDir()
	f := strandedForkIn(t, dir)
	above, _ := f.b.store.tree.Parent(f.doomed)
	sealAsDeleted(t, f.b, f.doomed)
	inPlace := func(when string) {
		t.Helper()
		for id, want := range map[string]string{f.survive: f.home, f.forkee: above} {
			if up, _ := f.b.store.tree.Parent(id); up != want {
				t.Errorf("%s: %s is drawn under %q, want %s", when, id, up, want)
			}
		}
	}
	copies := 0
	f.b.SetDetachCarry(func(ids []string) error {
		if copies++; copies == 2 {
			panic(errCutBetweenSeals)
		}
		return f.narrow.carry(ids)
	})
	cutAt(t, f.b, func() error { pass(f.b); return nil })
	f = f.onTheNextStart(t, dir)
	if f.b.Buried(f.doomed) {
		t.Fatal("a form was hidden under a survivor who still reads through it")
	}
	inPlace("after the stop")
	if n := pass(f.b); n != 1 {
		t.Errorf("collected %d, want the sealed figaro", n)
	}
	inPlace("after the next pass")
	for _, id := range []string{f.survive, f.forkee} {
		requireTakesWrites(t, f.b, id)
	}
}

// A move seals and unlinks its component itself, and refuses if a member is
// missing. The collector keeps its hands off until the departure ends.
func TestTheCollectorLeavesADepartingComponentAlone(t *testing.T) {
	f := strandedFork(t)
	if err := f.b.Remove(f.survive, false); err != nil {
		t.Fatal(err)
	}
	cutBeforeSealing(f.b, f.doomed)
	cutAt(t, f.b, func() error { return f.remove(true, 0) })
	c, err := f.b.Component(f.doomed)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.b.moves.Depart(Departure{Token: "m1", To: "elsewhere", Component: c}); err != nil {
		t.Fatal(err)
	}
	if n := pass(f.b); n != 0 {
		t.Fatalf("collected %d out of a departing component", n)
	}
	if _, here := f.b.store.trunks.Kind(f.forkee); !here || f.b.Buried(f.forkee) {
		t.Fatal("a member was taken out of a departing component")
	}
	if err := f.b.moves.Cancel("m1"); err != nil {
		t.Fatal(err)
	}
	if n := pass(f.b); n != 1 {
		t.Fatalf("collected %d after the move was called off, want 1", n)
	}
}

// A purged group of forks is one tree: one walk decides it, leaves first, and
// one unlink takes it, however deep it is.
func TestADeadTreeIsCollectedInOneWalkAndOneUnlink(t *testing.T) {
	const depth = 60
	b := drawnBackend(t, t.TempDir())
	ws := newWatchers(t, b, 2)
	root, studier := ws[0], ws[1]
	talk(t, b, root, 1, "alpha")
	chain := []string{root}
	for range depth {
		_, next, err := b.Fork(chain[len(chain)-1])
		if err != nil {
			t.Fatal(err)
		}
		chain = append(chain, next)
	}
	leaf := chain[len(chain)-1]
	if _, err := b.StudyForm(studier, leaf, nil); err != nil {
		t.Fatal(err)
	}
	if err := b.Remove(root, true); err != nil {
		t.Fatal(err)
	}
	if n := b.CollectHusks(); n != 0 {
		t.Fatalf("collected %d over a leaf that is studied", n)
	}
	if _, err := b.DropForm(studier, leaf); err != nil {
		t.Fatal(err)
	}
	if err := b.SettleDroppedStudy(studier, leaf); err != nil {
		t.Fatal(err)
	}
	var decided []string
	unlinks := 0
	b.removeStage = func(id, stage string) {
		switch stage {
		case "decided":
			decided = append(decided, id)
		case "unlinking":
			unlinks++
		}
	}
	if n := b.CollectHusks(); n != depth+1 {
		t.Fatalf("collected %d, want all %d", n, depth+1)
	}
	slices.Reverse(chain)
	if !slices.Equal(decided, chain) {
		t.Fatalf("decided %v, want every one once and the leaves first, %v", decided, chain)
	}
	if unlinks != 1 {
		t.Fatalf("%d unlinks for one tree", unlinks)
	}
}

// A figaro whose form cannot be opened is decided on by the set of its
// studiers alone, or its files would stay for good once a delete had to keep it.
func TestADamagedHuskIsCollected(t *testing.T) {
	dir := t.TempDir()
	b := drawnBackend(t, dir)
	damaged := newWatchers(t, b, 1)[0]
	corruptBoundForm(t, dir, b, damaged)
	b = drawnBackend(t, dir)
	if _, err := b.FormState(damaged); err == nil {
		t.Fatal("the fixture's form still reads")
	}
	b.buryAsHusk(damaged)
	if n := pass(b); n != 1 {
		t.Fatalf("collected %d, want the damaged husk nobody studies", n)
	}
	if _, here := b.store.trunks.Kind(damaged); here {
		t.Fatal("the damaged figaro is still here")
	}
}

// Only a delete's own seal says that a form is to go: not the seal of a move,
// and not a tombstone from before there were husks.
func TestOnlyASealOfADeleteIsTakenForOne(t *testing.T) {
	set := func(kv map[string]string) form.Snapshot { return form.Snapshot{}.Apply(setPatch(kv)) }
	for _, tc := range []struct {
		snap form.Snapshot
		want bool
	}{
		{set(map[string]string{TombstoneKey: "deleted", TombstoneHuskKey: "false"}), true},
		{set(map[string]string{TombstoneKey: "moved", TombstoneHuskKey: "false"}), false},
		{set(map[string]string{TombstoneKey: "deleted"}), false},
		{set(map[string]string{"brief": "alive"}), false},
	} {
		if got := sealedToDelete(tc.snap); got != tc.want {
			t.Errorf("%v reads as sealed for a delete: %v, want %v", tc.snap, got, tc.want)
		}
	}
}

// A fork of a sealed form would be born sealed, and the pass would take it for
// a member of the delete: a figaro that was answered a moment ago would go.
func TestNoBirthInheritsASeal(t *testing.T) {
	dir := t.TempDir()
	f := strandedForkIn(t, dir)
	template, _, err := f.b.CreateForm("", setPatch(map[string]string{"brief": "a template"}))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{f.doomed, template} {
		f.b.removeStage = func(_, stage string) {
			if stage == "decided" {
				panic(errCutBetweenSeals)
			}
		}
		pins := map[string]string{f.survive: f.home}
		cutAt(t, f.b, func() error { return f.b.HierarchyEngine().Remove(id, true, nil, pins, 0) })
	}
	f = f.onTheNextStart(t, dir)
	for what, bear := range map[string]func() error{
		"ForkWith":        func() error { _, _, err := f.b.ForkWith(f.doomed, 0, birth("late")); return err },
		"ForkWith before": func() error { _, _, err := f.b.ForkWith(f.doomed, 1, birth("late")); return err },
		"Fork":            func() error { _, _, err := f.b.Fork(f.doomed); return err },
		"ForkAt":          func() error { _, _, err := f.b.ForkAt(f.doomed, 1); return err },
		"CreateForm":      func() error { _, _, err := f.b.CreateForm(template, birth("late")); return err },
	} {
		if err := bear(); !errors.Is(err, ErrBeingDeleted) {
			t.Errorf("%s of a sealed form: %v, want ErrBeingDeleted", what, err)
		}
	}
	if err := f.b.Arrange(map[string]string{f.survive: f.doomed}, nil, nil); !errors.Is(err, ErrBeingDeleted) {
		t.Errorf("a figaro put under a sealed one: %v, want ErrBeingDeleted", err)
	}
	pass(f.b)
	for _, id := range []string{f.doomed, f.forkee, template} {
		if _, here := f.b.store.trunks.Kind(id); here {
			t.Errorf("%s is still here after the pass", id)
		}
	}
	f.requireFree(t, f.survive, wide)
}

// The children that a kill lifts stay lifted once their old parent is sealed:
// put back under it they would hang under what is hidden and must go.
func TestLiftedChildrenAreNotPutBackUnderAFigaroThatIsGone(t *testing.T) {
	for _, sealed := range []bool{false, true} {
		t.Run(map[bool]string{false: "refused before the seal", true: "failed after it"}[sealed], func(t *testing.T) {
			f := strandedFork(t)
			carries := 0
			f.b.SetDetachCarry(func(ids []string) error {
				if carries++; sealed == (carries > 1) {
					return errors.New("the scopes cannot be read")
				}
				return f.narrow.carry(ids)
			})
			h := hierarchy.New(f.b.HierarchyEngine(), hierarchytest.Open{})
			_, err := h.Apply(context.Background(), hierarchy.Principal{Name: "test"}, hierarchy.Plan{Op: hierarchy.Kill, Node: f.doomed, Lift: true})
			var partly *hierarchy.PartlyGoneError
			if err == nil || errors.As(err, &partly) != sealed {
				t.Fatalf("the kill: %v, want it to fail, partly done %v", err, sealed)
			}
			if up, _ := f.b.store.tree.Parent(f.forkee); (up == f.doomed) == sealed {
				t.Fatalf("the child is drawn under %s", up)
			}
			requireTakesWrites(t, f.b, f.forkee)
			f.b.SetDetachCarry(f.narrow.carry)
			want := map[bool]int{false: 0, true: 1}[sealed]
			if n := pass(f.b); n != want {
				t.Fatalf("collected %d, want %d", n, want)
			}
		})
	}
}

func sealAsDeleted(t *testing.T, b *XwalBackend, id string) {
	t.Helper()
	if _, err := b.ApplyFormPrivileged(id, form.Build(form.Snapshot{}, map[string]json.RawMessage{
		TombstoneKey: json.RawMessage(`"deleted"`), TombstoneHuskKey: json.RawMessage(`false`),
	}, nil)); err != nil {
		t.Fatal(err)
	}
}

// A kill lifts the children first, and puts them back when it fails. If their
// old parent has been sealed meanwhile they stay where they were lifted to,
// whoever stood there by its history and whoever was placed there.
func TestLiftedChildrenAreNotPutBackUnderAFigaroSealedMeanwhile(t *testing.T) {
	for _, sealed := range []bool{false, true} {
		t.Run(map[bool]string{false: "it lives", true: "it is sealed"}[sealed], func(t *testing.T) {
			f := strandedFork(t)
			if err := f.b.Arrange(map[string]string{f.studier: f.doomed}, nil, nil); err != nil {
				t.Fatal(err)
			}
			unread := errors.New("the scopes cannot be read")
			f.b.SetDetachCarry(func([]string) error {
				f.b.SetDetachCarry(f.narrow.carry)
				if sealed {
					sealAsDeleted(t, f.b, f.doomed)
				}
				return unread
			})
			h := hierarchy.New(f.b.HierarchyEngine(), hierarchytest.Open{})
			_, err := h.Apply(context.Background(), hierarchy.Principal{Name: "test"}, hierarchy.Plan{Op: hierarchy.Kill, Node: f.doomed, Lift: true})
			if !errors.Is(err, unread) || errors.Is(err, ErrBeingDeleted) {
				t.Errorf("the kill: %v, want why it failed and nothing of the children", err)
			}
			for what, id := range map[string]string{"by its history": f.forkee, "by its place": f.studier} {
				if up, _ := f.b.store.tree.Parent(id); (up == f.doomed) == sealed {
					t.Errorf("the child %s is drawn under %s", what, up)
				}
			}
			if n, want := pass(f.b), map[bool]int{false: 0, true: 1}[sealed]; n != want {
				t.Errorf("collected %d, want %d", n, want)
			}
			for _, id := range []string{f.forkee, f.studier} {
				requireTakesWrites(t, f.b, id)
			}
		})
	}
}

// Without its edge a figaro is drawn where its history puts it. One that lives
// does not get there while that place is being deleted; one that is deleted
// itself can always lose its edge.
func TestAnEdgeIsTakenAwayOnlyFromWhoDoesNotFallUnderASealedOne(t *testing.T) {
	f := strandedFork(t)
	eng := f.b.HierarchyEngine()
	sealAsDeleted(t, f.b, f.doomed)
	if err := eng.WriteDrawn(nil, []string{f.survive}, nil, nil); !errors.Is(err, ErrBeingDeleted) {
		t.Errorf("a living figaro falls back under a sealed one: %v, want ErrBeingDeleted", err)
	}
	if up, _ := f.b.store.tree.Parent(f.survive); up != f.home {
		t.Errorf("it is drawn under %s, want %s", up, f.home)
	}
	sealAsDeleted(t, f.b, f.survive)
	if err := eng.WriteDrawn(nil, []string{f.survive}, nil, nil); err != nil {
		t.Errorf("the edge of a deleted figaro stays: %v", err)
	}
	if _, drawn := eng.Overrides()[f.survive]; drawn {
		t.Error("the edge of a deleted figaro is still there")
	}
}

// Between its seal and its burial a deleted figaro is still shown. Whoever loses
// its place then does not go home under it: a kill would leave the child under
// what the next pass takes, and a departure could not write the new places of
// those it leaves behind.
func TestNobodyGoesHomeUnderASealedFigaro(t *testing.T) {
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for name, act := range map[string]func(t *testing.T, f strandedForks, h *hierarchy.Hierarchy) (child string){
		"a kill takes the history between, and its place does not fit it": func(t *testing.T, f strandedForks, h *hierarchy.Hierarchy) string {
			_, child, err := f.b.Fork(f.survive)
			must(t, err)
			must(t, f.b.Arrange(map[string]string{child: f.studier}, nil, nil))
			_, err = f.b.ApplyForm(f.studier, setPatch(map[string]string{"system.sandbox": "judge"}))
			must(t, err)
			sealAsDeleted(t, f.b, f.doomed)
			_, err = h.Apply(context.Background(), hierarchy.Principal{Name: "test"}, hierarchy.Plan{Op: hierarchy.Kill, Node: f.survive})
			must(t, err)
			return child
		},
		"the figaro it stands under leaves for another host": func(t *testing.T, f strandedForks, h *hierarchy.Hierarchy) string {
			must(t, f.b.Arrange(map[string]string{f.survive: f.studier}, nil, nil))
			sealAsDeleted(t, f.b, f.doomed)
			_, err := h.Under(context.Background(), hierarchy.System, hierarchy.Plan{Op: hierarchy.Depart, Node: f.studier}, func(hierarchy.Plan) error { return nil })
			must(t, err)
			return f.survive
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := strandedFork(t)
			child := act(t, f, hierarchy.New(f.b.HierarchyEngine(), hierarchytest.Open{}))
			if up, _ := f.b.store.tree.Parent(child); up == f.doomed || up == f.studier {
				t.Errorf("the child is drawn under %s, want it at the top", up)
			}
			if n := pass(f.b); n != 1 {
				t.Errorf("the pass collected %d, want the sealed figaro", n)
			}
			requireTakesWrites(t, f.b, child)
		})
	}
}

// A kill that keeps the children marks as going only who goes. A child that is
// lifted lives, and whoever wakes or casts it while the kill runs is not told
// that it is being deleted.
func TestAChildThatAKillLiftsIsNotBeingDeleted(t *testing.T) {
	f := strandedFork(t)
	stages := 0
	f.b.removeStage = func(id, stage string) {
		if id != f.doomed {
			return
		}
		stages++
		if !f.b.BeingDeleted(f.doomed) {
			t.Errorf("%s: the figaro that is killed is not being deleted", stage)
		}
		for _, lives := range []string{f.forkee, f.survive} {
			if f.b.BeingDeleted(lives) {
				t.Errorf("%s: %s lives and is being deleted", stage, lives)
			}
		}
	}
	h := hierarchy.New(f.b.HierarchyEngine(), hierarchytest.Open{})
	if _, err := h.Apply(context.Background(), hierarchy.Principal{Name: "test"}, hierarchy.Plan{Op: hierarchy.Kill, Node: f.doomed, Lift: true}); err != nil {
		t.Fatal(err)
	}
	f.b.removeStage = nil
	if stages == 0 {
		t.Fatal("no stage of the kill was seen")
	}
	requireTakesWrites(t, f.b, f.forkee)
}

// A form that is sealed and not yet buried belongs to whoever sealed it: the
// going mark, set before the first seal, says so. A pass that runs meanwhile
// takes nothing, and a study is told to come again. The engine is asked
// directly, for the hierarchy above it sets a mark of its own.
func TestAPassLeavesAFormToWhoeverSealedIt(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, b *XwalBackend, src string)
	}{
		{"a delete of two", func(t *testing.T, b *XwalBackend, src string) {
			if err := b.HierarchyEngine().Remove(src, true, nil, nil, 0); err != nil {
				t.Fatal(err)
			}
		}},
		{"a default form collected", func(t *testing.T, b *XwalBackend, src string) {
			v, err := b.FormVersion(src)
			if err != nil {
				t.Fatal(err)
			}
			if !b.collectUnstudiedAt(src, v) {
				t.Fatal("not collected")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, src, w := racingStudyDelete(t)
			ids := []string{src}
			if tc.name == "a delete of two" {
				child, _, err := b.CreateForm(src, setPatch(map[string]string{"brief": "child"}))
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, child)
			}
			passes := 0
			between := func(when string) {
				passes++
				if n := pass(b); n != 0 {
					t.Errorf("%s: the pass collected %d", when, n)
				}
				for _, id := range ids {
					if b.Buried(id) {
						t.Errorf("%s: the pass buried %s", when, id)
					}
				}
			}
			b.formSealing = func(id string) {
				if id == src && len(ids) > 1 {
					between("between the two seals")
				}
			}
			b.removeStage = func(id, stage string) {
				if id != src || stage != "decided" {
					return
				}
				between("after the last seal")
				if _, err := b.StudyForm(w, src, nil); !errors.Is(err, ErrSourceGoing) {
					t.Errorf("a study of a form that is going: %v, want ErrSourceGoing", err)
				}
			}
			tc.run(t, b, src)
			b.formSealing, b.removeStage = nil, nil
			if passes != len(ids) {
				t.Fatalf("%d passes ran, want %d", passes, len(ids))
			}
			for _, id := range ids {
				if _, here := b.store.trunks.Kind(id); here {
					t.Fatalf("%s is still here", id)
				}
			}
		})
	}
}

// A birth reads its parent, waits, and is validated later. If the parent is
// sealed in between and cannot be buried yet, the bar of the delete is long
// gone, and the newborn, which copied the seal, would go with the next pass. A
// sealed form is barred until it is unlinked, buried or not. The store under
// the backend is asked, for a birth that is past its look at the parent.
func TestASealedFormThatIsNotBuriedTakesNoBirthInFlight(t *testing.T) {
	f := strandedFork(t)
	f.b.removeStage = func(_, stage string) {
		if stage == "decided" {
			f.b.SetDetachCarry(func([]string) error { return errors.New("the scopes cannot be read") })
		}
	}
	var partly *hierarchy.PartlyGoneError
	if err := f.remove(true, 0); !errors.As(err, &partly) {
		t.Fatalf("the delete: %v, want it to fail after its seals", err)
	}
	f.b.removeStage = nil
	snap, err := f.b.FormState(f.doomed)
	if err != nil || !sealedToDelete(snap) || f.b.Buried(f.doomed) {
		t.Fatalf("the fixture's form is not sealed and unburied: %v", err)
	}
	if _, _, _, err := f.b.store.ForkWith(f.doomed, 0, birth("late")); !errors.Is(err, ErrBeingDeleted) {
		t.Fatalf("a birth past its look at the parent: %v, want ErrBeingDeleted", err)
	}
	f.b.SetDetachCarry(func([]string) error { return nil })
	pass(f.b)
	if _, here := f.b.store.trunks.Kind(f.doomed); here {
		t.Fatal("the sealed form is still here after a pass that could cut its survivor free")
	}
}
