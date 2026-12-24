package store

import (
	"errors"
	"slices"
	"testing"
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
	b := drawnBackend(t, t.TempDir())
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
			if err := f.remove(true, 0); err != nil {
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
