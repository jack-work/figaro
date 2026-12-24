package store

import (
	"errors"
	"slices"
	"testing"
)

// A narrowing that the test keeps under one plain key: whoever has no value of
// its own holds the one of the nearest stored ancestor that has. Nothing of an
// ancestor that is hidden can be read, as in the policy.
type narrowings struct {
	b       *XwalBackend
	carried []string
}

const narrowedKey = "narrowed-to"

func (n *narrowings) of(id string) (string, error) {
	for id != "" {
		if _, ok := n.b.store.trunks.Kind(id); !ok {
			return "", nil
		}
		snap, err := n.b.FormState(id)
		if err != nil {
			return "", err
		}
		if v := snap.Lookup(narrowedKey); v != nil {
			return *v, nil
		}
		id, _ = n.b.store.TopologyAdjacency().From(id)
	}
	return "", nil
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
	f.narrowTo(t, "wide")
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
