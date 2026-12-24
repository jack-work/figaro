package store

import (
	"context"
	"errors"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/figwal/xwal"
	"github.com/jack-work/figaro/internal/hierarchy"
	"github.com/jack-work/figaro/internal/hierarchy/hierarchytest"
)

// A narrowing that the test keeps under one plain key. A figaro holds the
// narrowest of what its whole stored line says, and nothing at all if one of
// them cannot be read, as in the policy.
type narrowings struct {
	b       *XwalBackend
	carried []string
}

const (
	narrowedKey  = "narrowed-to"
	wide, narrow = "wide", "narrow"
)

func (n *narrowings) of(id string) (string, error) {
	held := ""
	for up := id; up != ""; up, _ = n.b.store.TopologyAdjacency().From(up) {
		if _, ok := n.b.store.trunks.Kind(up); !ok {
			break
		}
		snap, err := n.b.FormState(up)
		if err != nil {
			return "", err
		}
		if v := snap.Lookup(narrowedKey); v != nil && held != narrow {
			held = *v
		}
	}
	return held, nil
}

func (n *narrowings) carry(ids []string) error {
	for _, id := range ids {
		n.carried = append(n.carried, id)
		v, err := n.of(id)
		if err != nil {
			return err
		}
		if v == "" {
			continue
		}
		if _, err := n.b.ApplyForm(id, setPatch(map[string]string{narrowedKey: v})); err != nil {
			return err
		}
	}
	return nil
}

type strandedForks struct {
	b                      *XwalBackend
	narrow                 *narrowings
	doomed, forkee         string
	home, studier, survive string
}

func drawnBackend(t *testing.T, dir string) *XwalBackend {
	t.Helper()
	b, err := NewXwalBackend(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	tree, err := OpenTopologyTree(b.store, dir)
	if err != nil {
		t.Fatal(err)
	}
	b.store.SetTree(tree)
	return b
}

// survive is a fork of doomed, drawn under home. forkee is a fork of doomed
// drawn under it.
func strandedFork(t *testing.T) strandedForks {
	t.Helper()
	return strandedForkIn(t, t.TempDir())
}

func strandedForkIn(t *testing.T, dir string) strandedForks {
	t.Helper()
	b := drawnBackend(t, dir)
	f := strandedForks{b: b, narrow: &narrowings{b: b}}
	b.SetDetachCarry(f.narrow.carry)
	ws := newWatchers(t, b, 3)
	f.doomed, f.home, f.studier = ws[0], ws[1], ws[2]
	at := talk(t, b, f.doomed, 1, "alpha")
	fork := func(name string) string {
		id, _, err := b.ForkWith(f.doomed, at, birth(name))
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	f.forkee, f.survive = fork("forkee"), fork("survivor")
	if err := b.Arrange(map[string]string{f.survive: f.home}, nil, nil); err != nil {
		t.Fatal(err)
	}
	f.narrowTo(t, wide)
	return f
}

func (f strandedForks) narrowTo(t *testing.T, to string) {
	t.Helper()
	if _, err := f.b.ApplyForm(f.doomed, setPatch(map[string]string{narrowedKey: to})); err != nil {
		t.Fatal(err)
	}
}

func (f strandedForks) study(t *testing.T, id string) {
	t.Helper()
	if _, err := f.b.StudyForm(f.studier, id, nil); err != nil {
		t.Fatal(err)
	}
}

func (f strandedForks) remove(recursive bool, at uint64) error {
	return f.b.HierarchyEngine().Remove(f.doomed, recursive, nil, map[string]string{f.survive: f.home}, at)
}

// A delete refused on its version has written nothing: the survivor would
// stay narrowed by an ancestor that lives and may be widened later.
func TestADeleteRefusedOnItsVersionCarriesNothing(t *testing.T) {
	f := strandedFork(t)
	if err := f.b.Remove(f.forkee, false); err != nil {
		t.Fatal(err)
	}
	v, err := f.b.FormVersion(f.doomed)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.remove(false, v-1); !errors.Is(err, ErrFormMoved) {
		t.Fatalf("a delete at an old version: %v, want ErrFormMoved", err)
	}
	if len(f.narrow.carried) != 0 {
		t.Fatalf("the refused delete carried %v", f.narrow.carried)
	}
	if err := f.remove(false, v); err != nil {
		t.Fatalf("a delete at the version it stands at: %v", err)
	}
	if !slices.Contains(f.narrow.carried, f.survive) {
		t.Fatalf("carried %v, want %s", f.narrow.carried, f.survive)
	}
}

// form rm --if-version goes through the hierarchy, whose lock it may wait for.
// A write that is answered meanwhile moves the form, and the rm must see that
// where it seals, not only where it was asked.
func TestAConditionalDeleteThroughTheHierarchySeesALaterWrite(t *testing.T) {
	b := drawnBackend(t, t.TempDir())
	id, _, err := b.CreateForm("", setPatch(map[string]string{"brief": "a form"}))
	if err != nil {
		t.Fatal(err)
	}
	asked, err := b.FormVersion(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.ApplyForm(id, setPatch(map[string]string{"written": "after it was asked"})); err != nil {
		t.Fatal(err)
	}
	h := hierarchy.New(b.HierarchyEngine(), hierarchytest.Open{})
	remove := func(at uint64) error {
		_, err := h.Apply(context.Background(), hierarchy.Principal{Name: "test"}, hierarchy.Plan{Op: hierarchy.Kill, Node: id, FormAt: at})
		return err
	}
	if err := remove(asked); !errors.Is(err, ErrFormMoved) {
		t.Fatalf("a delete at a version the form has left: %v, want ErrFormMoved", err)
	}
	snap, err := b.FormState(id)
	if err != nil {
		t.Fatal(err)
	}
	if v := snap.Lookup("written"); v == nil || *v != "after it was asked" {
		t.Fatal("an answered write is gone")
	}
	now, err := b.FormVersion(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := remove(now); err != nil {
		t.Fatalf("a delete at the version it stands at: %v", err)
	}
	if _, here := b.store.trunks.Kind(id); here {
		t.Fatal("the form is still here")
	}
}

// A husk stays drawn under the form it was born of. It is not a child that
// anybody has to name, it is not held to the version of its parent, and the
// parent does not take it along while somebody studies it.
func TestTheDeadUnderAFormAreNotItsChildren(t *testing.T) {
	withHusk := func(t *testing.T) (b *XwalBackend, parent, husk string) {
		b, parent, w := racingStudyDelete(t)
		husk, _, err := b.CreateForm(parent, setPatch(map[string]string{"brief": "a child"}))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.StudyForm(w, husk, nil); err != nil {
			t.Fatal(err)
		}
		if err := b.Remove(husk, false); err != nil {
			t.Fatal(err)
		}
		if !b.IsHusk(husk) {
			t.Fatal("the fixture has no husk")
		}
		return b, parent, husk
	}
	readable := func(t *testing.T, b *XwalBackend, husk string) {
		t.Helper()
		if _, err := b.Studied(husk); err != nil {
			t.Fatalf("the studier lost the husk: %v", err)
		}
	}
	t.Run("a delete at a version", func(t *testing.T) {
		b, parent, husk := withHusk(t)
		at, err := b.FormVersion(parent)
		if err != nil {
			t.Fatal(err)
		}
		h := hierarchy.New(b.HierarchyEngine(), hierarchytest.Open{})
		if _, err := h.Apply(context.Background(), hierarchy.Principal{Name: "test"}, hierarchy.Plan{Op: hierarchy.Kill, Node: parent, FormAt: at}); err != nil {
			t.Fatalf("a delete of a form with a husk under it: %v", err)
		}
		if !b.IsHusk(parent) {
			t.Fatal("the parent of a husk is not a husk")
		}
		readable(t, b, husk)
	})
	t.Run("the collector of default forms", func(t *testing.T) {
		b, parent, husk := withHusk(t)
		at, err := b.FormVersion(parent)
		if err != nil {
			t.Fatal(err)
		}
		if b.collectUnstudiedAt(parent, at) {
			t.Fatal("a default form was collected from above a husk")
		}
		readable(t, b, husk)
		requireTakesWrites(t, b, parent)
	})
}

func (f strandedForks) requireFree(t *testing.T, id, want string) {
	t.Helper()
	for up, _ := f.b.store.TopologyAdjacency().From(id); up != ""; up, _ = f.b.store.TopologyAdjacency().From(up) {
		if up == f.doomed || up == f.forkee {
			t.Fatalf("the history of %s still runs through %s", id, up)
		}
	}
	if up, _ := f.b.store.tree.Parent(id); up != f.home {
		t.Fatalf("%s is drawn under %q, want it where it was, %s", id, up, f.home)
	}
	snap, err := f.b.FormState(id)
	if err != nil {
		t.Fatal(err)
	}
	if v := snap.Lookup(narrowedKey); v == nil || *v != want {
		t.Fatalf("%s holds %v of its own, want %q", id, v, want)
	}
	if _, err := f.b.ApplyForm(id, setPatch(map[string]string{"written": "after"})); err != nil {
		t.Fatalf("%s lives and takes no write: %v", id, err)
	}
}

// Whoever survives a delete is cut free of it between the seals and the first
// burial. After the seals: a narrowing that a doomed ancestor took between the
// first carry and its seal is carried too. Before a burial, whether the
// ancestor goes or stays as a husk: what is hidden cannot be read, and a
// figaro whose history runs through it would hold nothing.
func TestASurvivorIsCutFreeWithWhatItsAncestorsHeldAtTheirSeal(t *testing.T) {
	for _, tc := range []struct {
		name    string
		studied func(f strandedForks) []string
	}{
		{"every member goes", func(strandedForks) []string { return nil }},
		{"the root stays as a husk", func(f strandedForks) []string { return []string{f.doomed} }},
		{"every member stays as a husk", func(f strandedForks) []string { return []string{f.doomed, f.forkee} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := strandedFork(t)
			_, deep, err := f.b.Fork(f.forkee)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.b.Arrange(map[string]string{deep: f.home}, nil, nil); err != nil {
				t.Fatal(err)
			}
			for _, id := range tc.studied(f) {
				f.study(t, id)
			}
			f.b.removeStage = func(_, stage string) {
				if stage == "carried" {
					f.narrowTo(t, narrow)
				}
			}
			pins := map[string]string{f.survive: f.home, deep: f.home}
			if err := f.b.HierarchyEngine().Remove(f.doomed, true, nil, pins, 0); err != nil {
				t.Fatal(err)
			}
			f.b.removeStage = nil
			for _, id := range []string{f.doomed, f.forkee} {
				if kept := slices.Contains(tc.studied(f), id); f.b.IsHusk(id) != kept {
					t.Fatalf("%s is a husk: %v, want %v", id, !kept, kept)
				}
			}
			f.requireFree(t, f.survive, narrow)
			f.requireFree(t, deep, narrow)
		})
	}
}

// A husk whose history runs through a figaro that is killed takes no scopes
// along: it is dead, and nothing of it can be read. It is cut free, and it may
// be collected while the delete that counted on it runs.
func TestADeleteWithAHuskAmongItsSurvivorsGoesThrough(t *testing.T) {
	for _, collectedAt := range []string{"", "marked", "carried", "decided"} {
		t.Run("collected at "+collectedAt, func(t *testing.T) {
			f := strandedFork(t)
			f.study(t, f.survive)
			if err := f.b.Remove(f.survive, false); err != nil {
				t.Fatal(err)
			}
			if !f.b.IsHusk(f.survive) {
				t.Fatal("the fixture has no husk")
			}
			f.b.removeStage = func(id, stage string) {
				if id != f.doomed || stage != collectedAt {
					return
				}
				f.b.removeStage = nil
				if _, err := f.b.DropForm(f.studier, f.survive); err != nil {
					t.Error(err)
				}
				if err := f.b.SettleDroppedStudy(f.studier, f.survive); err != nil {
					t.Error(err)
				}
				if n := f.b.CollectHusks(); n != 1 {
					t.Errorf("collected %d husks, want 1", n)
				}
			}
			if err := f.b.Remove(f.doomed, true); err != nil {
				t.Fatalf("the delete: %v", err)
			}
			for _, id := range []string{f.doomed, f.forkee} {
				if _, here := f.b.store.trunks.Kind(id); here {
					t.Fatalf("%s is still here", id)
				}
			}
			if _, here := f.b.store.trunks.Kind(f.survive); here != (collectedAt == "") {
				t.Fatalf("the husk is here: %v", here)
			}
		})
	}
}

// What a store holds in memory by the name of its directory is not there for
// the next process. A copy under another name stands for that process.
func elsewhere(t *testing.T, dir string) string {
	t.Helper()
	copied := t.TempDir()
	if err := os.CopyFS(copied, os.DirFS(dir)); err != nil {
		t.Fatal(err)
	}
	return copied
}

// A birth that read its parent before the delete and is validated after it
// would be stored under a husk: it could never be collected again, and the
// newborn would hold nothing.
func TestAHuskTakesNoForkUntilItIsUnlinked(t *testing.T) {
	dir := t.TempDir()
	b := drawnBackend(t, dir)
	ws := newWatchers(t, b, 2)
	husk, studier := ws[0], ws[1]
	talk(t, b, husk, 1, "alpha")
	if _, err := b.StudyForm(studier, husk, nil); err != nil {
		t.Fatal(err)
	}
	if err := b.Remove(husk, false); err != nil {
		t.Fatal(err)
	}
	refused := func(when string) {
		t.Helper()
		if !b.IsHusk(husk) {
			t.Fatalf("%s: the fixture has no husk", when)
		}
		if _, err := b.store.trunks.ForkTail(husk); !errors.Is(err, xwal.ErrBeingDeleted) {
			t.Fatalf("%s: a fork of a husk: %v, want ErrBeingDeleted", when, err)
		}
		for what, bear := range map[string]func() error{
			"ForkWith":        func() error { _, _, err := b.ForkWith(husk, 0, birth("late")); return err },
			"ForkWith before": func() error { _, _, err := b.ForkWith(husk, 1, birth("late")); return err },
			"Fork":            func() error { _, _, err := b.Fork(husk); return err },
			"ForkAt":          func() error { _, _, err := b.ForkAt(husk, 1); return err },
			"CreateForm":      func() error { _, _, err := b.CreateForm(husk, birth("late")); return err },
		} {
			if err := bear(); !errors.Is(err, ErrBeingDeleted) || errors.Is(err, ErrParentUnreadable) {
				t.Errorf("%s: %s of a husk: %v, want ErrBeingDeleted", when, what, err)
			}
		}
	}
	refused("after the delete")
	b.Close()
	b = drawnBackend(t, elsewhere(t, dir))
	refused("after a new open")
}

// A husk travels with the tree it is stored in, and is as dead where it lands.
func TestAHuskThatArrivesByAMoveTakesNoForkEither(t *testing.T) {
	src, dst := drawnBackend(t, t.TempDir()), drawnBackend(t, t.TempDir())
	ws := newWatchers(t, src, 2)
	root, studier := ws[0], ws[1]
	talk(t, src, root, 1, "alpha")
	_, husk, err := src.Fork(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.StudyForm(studier, husk, nil); err != nil {
		t.Fatal(err)
	}
	if err := src.Remove(husk, false); err != nil {
		t.Fatal(err)
	}
	out, err := src.ExportComponent(root, "feedf00d")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	digest, err := out.Digest()
	if err != nil {
		t.Fatal(err)
	}
	g, err := dst.BeginImport("feedf00d", out.Component)
	if err != nil {
		t.Fatal(err)
	}
	shipOutbound(t, out, g)
	if err := dst.CommitImport(g, digest, out.Metas); err != nil {
		t.Fatal(err)
	}
	if !dst.IsHusk(husk) {
		t.Fatal("the husk did not arrive as one")
	}
	if dst.inDoubt("a form that did not travel") {
		t.Fatal("a husk studies nobody, and its arrival puts every source in doubt")
	}
	if _, err := dst.store.trunks.ForkTail(husk); !errors.Is(err, xwal.ErrBeingDeleted) {
		t.Fatalf("a fork of the husk that arrived: %v, want ErrBeingDeleted", err)
	}
	if _, err := dst.store.trunks.ForkTail(root); err != nil {
		t.Fatalf("a fork of the figaro that arrived with it: %v", err)
	}
}

// A move seals the old home only after the new one has its copy, so nobody
// arrives with a tombstone, and a figaro that comes home still takes writes and
// forks. Its old home may have opened the sealed form once more just before it
// was unlinked: what returns must not meet that one.
func TestAFigaroThatMovedAndCameBackTakesForks(t *testing.T) {
	here, there := drawnBackend(t, t.TempDir()), drawnBackend(t, t.TempDir())
	id := newWatchers(t, here, 1)[0]
	talk(t, here, id, 1, "alpha")
	for i, leg := range [][2]*XwalBackend{{here, there}, {there, here}} {
		from, to := leg[0], leg[1]
		token := []string{"feedf00d", "beeff00d"}[i]
		out, err := from.ExportComponent(id, token)
		if err != nil {
			t.Fatal(err)
		}
		defer out.Close()
		digest, err := out.Digest()
		if err != nil {
			t.Fatal(err)
		}
		g, err := to.BeginImport(token, out.Component)
		if err != nil {
			t.Fatal(err)
		}
		shipOutbound(t, out, g)
		to.removeStage = func(arriving, stage string) {
			to.mu.Lock()
			defer to.mu.Unlock()
			if _, resident := to.forms[id]; resident && arriving == id && stage == "arriving" {
				t.Errorf("leg %d: the form it left is still in memory as it arrives, and dropping it later may close a new one", i+1)
			}
		}
		if err := to.CommitImport(g, digest, out.Metas); err != nil {
			t.Fatal(err)
		}
		to.removeStage = nil
		opened := false
		from.removeStage = func(moved, stage string) {
			if moved == id && stage == "buried" {
				_, err := from.FormState(id)
				opened = err == nil
			}
		}
		if err := from.RemoveMoved(out.Component, token, nil); err != nil {
			t.Fatal(err)
		}
		from.removeStage = nil
		if !opened {
			t.Fatal("nobody opened the old form between its burial and its removal")
		}
		snap, err := to.FormState(id)
		if err != nil {
			t.Fatal(err)
		}
		if form.RuntimeHas(snap, TombstoneKey) {
			t.Fatalf("leg %d: it arrived with a tombstone", i+1)
		}
		requireTakesWrites(t, to, id)
		fork, _, err := to.ForkWith(id, 0, birth("a fork"))
		if err != nil {
			t.Fatalf("leg %d: a fork after the arrival: %v", i+1, err)
		}
		if err := to.Remove(fork, false); err != nil {
			t.Fatal(err)
		}
	}
}

// A figaro that moves away can be drawn under one that stays. While the old home
// still holds it, no delete takes it along: the departure counts its whole tree,
// finds one missing and never ends. An answered move ends by itself, and one that
// nobody answers does not hold the parent, for the child can be lifted.
func TestADeleteLeavesWhoIsMovingBelowIt(t *testing.T) {
	type fixture struct {
		b               *XwalBackend
		x, child, token string
		c               xwal.Component
	}
	departed := func(t *testing.T) fixture {
		t.Helper()
		b := drawnBackend(t, t.TempDir())
		a, child, _ := movingPair(t, b)
		x := newWatchers(t, b, 1)[0]
		if err := b.Arrange(map[string]string{child: x}, nil, nil); err != nil {
			t.Fatal(err)
		}
		c, token := exportedForMove(t, b, a)
		if err := b.moves.Depart(Departure{Token: token, To: "elsewhere", Component: c}); err != nil {
			t.Fatal(err)
		}
		return fixture{b: b, x: x, child: child, token: token, c: c}
	}
	settles := func(t *testing.T, f fixture) {
		t.Helper()
		if err := f.b.RemoveMoved(f.c, f.token, f.b.StudiersOfEach(f.c.TrunkIDs())); err != nil {
			t.Fatalf("the settle: %v", err)
		}
	}
	gone := func(t *testing.T, f fixture) {
		t.Helper()
		if _, here := f.b.store.trunks.Kind(f.x); here {
			t.Fatal("the figaro that was killed is still here")
		}
	}
	t.Run("buried and not yet unlinked", func(t *testing.T) {
		f := departed(t)
		if err := f.b.moves.Settle(f.token); err != nil {
			t.Fatal(err)
		}
		ids := f.c.TrunkIDs()
		told := f.b.StudiersOfEach(ids)
		for _, id := range ids {
			if err := f.b.sealMoved(id, told[id]); err != nil {
				t.Fatal(err)
			}
		}
		f.b.buryAs(movedAway, ids, false)
		for _, recursive := range []bool{false, true} {
			if err := f.b.Remove(f.x, recursive); !errors.Is(err, ErrIsMoving) {
				t.Fatalf("recursive %v: %v, want ErrIsMoving", recursive, err)
			}
			requireTakesWrites(t, f.b, f.x)
		}
		settles(t, f)
		if err := f.b.Remove(f.x, false); err != nil {
			t.Fatalf("a delete after the move settled: %v", err)
		}
		gone(t, f)
	})
	t.Run("not answered yet", func(t *testing.T) {
		f := departed(t)
		if err := f.b.Remove(f.x, true); !errors.Is(err, ErrIsMoving) {
			t.Fatalf("a delete that takes it along: %v, want ErrIsMoving", err)
		}
		requireTakesWrites(t, f.b, f.x)
		h := hierarchy.New(f.b.HierarchyEngine(), hierarchytest.Open{})
		if _, err := h.Apply(context.Background(), hierarchy.Principal{Name: "test"}, hierarchy.Plan{Op: hierarchy.Kill, Node: f.x, Lift: true}); err != nil {
			t.Fatalf("a delete that keeps the children: %v", err)
		}
		gone(t, f)
		if _, here := f.b.store.trunks.Kind(f.child); !here {
			t.Fatal("the child that moves went with it")
		}
		settles(t, f)
	})
}

// A form write is answered while its sync is still pending on a slow disk; the
// detach and the unlink are durable at once. A power cut between the two would
// leave the survivor detached with the wider scopes it had before.
func TestNobodyIsDetachedBeforeItsScopesAreDurable(t *testing.T) {
	budget := syncWaitBudget
	syncWaitBudget = 50 * time.Millisecond
	t.Cleanup(func() { syncWaitBudget = budget })
	f := strandedFork(t)
	gate := make(chan struct{})
	landed := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(landed)
	f.b.store.syncs.before = func(aria string) {
		if aria == f.survive {
			<-gate
		}
	}
	err := f.remove(true, 0)
	var partly *hierarchy.PartlyGoneError
	if !errors.As(err, &partly) || !errors.Is(err, errSyncPending) {
		t.Fatalf("the delete: %v, want it held back by the pending sync", err)
	}
	if up, _ := f.b.store.TopologyAdjacency().From(f.survive); up != f.doomed {
		t.Fatalf("the survivor is stored under %q already", up)
	}
	if f.b.Buried(f.doomed) {
		t.Fatal("a form was hidden under a survivor who still reads through it")
	}
	landed()
	f.b.store.FlushSyncs()
	pass(f.b)
	if _, here := f.b.store.trunks.Kind(f.doomed); here {
		t.Fatal("the sealed root is still here after the disk caught up")
	}
	f.requireFree(t, f.survive, wide)
}

// A cut that stops half-way has detached some already. They stay where they
// were drawn, also those that nobody had drawn by hand: without a home of
// their own they would stand at the top, away from the figaro they belong to.
func TestWhoIsCutFreeKeepsItsPlaceWhenTheNextCannotBe(t *testing.T) {
	f := strandedFork(t)
	_, deep, err := f.b.Fork(f.survive)
	if err != nil {
		t.Fatal(err)
	}
	drawnUnder := func(when, want string) {
		t.Helper()
		if up, _ := f.b.store.tree.Parent(deep); up != want {
			t.Fatalf("%s: %s is drawn under %q, want %s", when, deep, up, want)
		}
	}
	drawnUnder("control", f.survive)
	f.b.SetDetachCarry(func(ids []string) error {
		if slices.Equal(ids, []string{f.survive}) {
			return errors.New("the scopes cannot be read")
		}
		return f.narrow.carry(ids)
	})
	pins := map[string]string{f.survive: f.home, deep: f.survive}
	var partly *hierarchy.PartlyGoneError
	if err := f.b.HierarchyEngine().Remove(f.doomed, true, nil, pins, 0); !errors.As(err, &partly) {
		t.Fatalf("the delete: %v, want it to stop between its two survivors", err)
	}
	if up, _ := f.b.store.TopologyAdjacency().From(deep); up == f.survive {
		t.Fatal("control: the first survivor was not cut free")
	}
	drawnUnder("after a cut that stopped", f.survive)
	f.b.SetDetachCarry(f.narrow.carry)
	pass(f.b)
	if _, here := f.b.store.trunks.Kind(f.doomed); here {
		t.Fatal("the sealed root is still here after a pass that could cut its survivor free")
	}
	f.requireFree(t, f.survive, wide)
	drawnUnder("after the pass", f.survive)
}

// Normalize copies the history of everybody it detaches, one after the other.
// What an ancestor is narrowed to meanwhile was answered, and it holds for each
// of them who still reads through that ancestor.
func TestNormalizeTakesAlongWhatAnAncestorWasNarrowedToMeanwhile(t *testing.T) {
	f := strandedFork(t)
	_, second, err := f.b.Fork(f.doomed)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.b.Arrange(map[string]string{second: f.home}, nil, nil); err != nil {
		t.Fatal(err)
	}
	carries := 0
	f.b.SetDetachCarry(func(ids []string) error {
		if err := f.narrow.carry(ids); err != nil {
			return err
		}
		if carries++; carries == 1 {
			f.narrowTo(t, narrow)
		}
		return nil
	})
	r, err := f.b.Normalize(false)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{f.survive, second} {
		if !slices.Contains(r.Detached, id) {
			t.Fatalf("detached %v, want %s among them", r.Detached, id)
		}
		f.requireFree(t, id, narrow)
	}
}

// A sync that failed after its write was answered is owed again. To take it for
// done would detach the survivor on the strength of scopes that a power cut
// takes away.
func TestNobodyIsDetachedOnAFailedSync(t *testing.T) {
	budget := syncWaitBudget
	syncWaitBudget = 50 * time.Millisecond
	t.Cleanup(func() { syncWaitBudget = budget })
	f := strandedFork(t)
	f.b.store.FlushSyncs()
	gate := make(chan struct{})
	answered := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(answered)
	var broken atomic.Bool
	broken.Store(true)
	cs := f.b.store.syncs.get(syncKey{aria: f.survive, channel: chanForm}, nil)
	cs.mu.Lock()
	whole := cs.sync
	cs.sync = func(through uint64) error {
		<-gate
		if broken.Load() {
			return syscall.EIO
		}
		return whole(through)
	}
	cs.mu.Unlock()
	f.b.SetDetachCarry(func(ids []string) error {
		err := f.narrow.carry(ids)
		answered()
		f.b.store.FlushSyncs()
		return err
	})
	err := f.remove(true, 0)
	var partly *hierarchy.PartlyGoneError
	if !errors.As(err, &partly) || !errors.Is(err, syscall.EIO) {
		t.Fatalf("the delete: %v, want it held back by the sync that failed", err)
	}
	if up, _ := f.b.store.TopologyAdjacency().From(f.survive); up != f.doomed {
		t.Fatalf("the survivor is stored under %q already", up)
	}
	broken.Store(false)
	pass(f.b)
	if _, here := f.b.store.trunks.Kind(f.doomed); here {
		t.Fatal("the sealed root is still here though the disk writes again")
	}
	f.requireFree(t, f.survive, wide)
}

// A channel that does not open has no last index to tell, and 0 would mean that
// nothing is owed.
func TestTheLastIndexOfAChannelThatDoesNotOpenIsAnError(t *testing.T) {
	f := strandedFork(t)
	if last, err := f.b.store.lastIndexOf(f.survive, chanForm); err != nil || last == 0 {
		t.Fatalf("control: the last index is %d, %v", last, err)
	}
	if last, err := f.b.store.lastIndexOf(f.survive, "no-such-channel"); err == nil {
		t.Fatalf("a channel that does not open ends at %d", last)
	}
}
