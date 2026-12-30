package store

import (
	"context"
	"testing"

	"github.com/jack-work/figaro/internal/hierarchy"
	"github.com/jack-work/figaro/internal/hierarchy/hierarchytest"
)

func TestAFigaroOfADefaultFormGoesHomeToTheTopNotUnderItsOwnChild(t *testing.T) {
	for _, row := range []struct {
		name    string
		through bool
		act     func(h *hierarchy.Hierarchy, d, y string) error
	}{
		{"its parent leaves for another host", false, func(h *hierarchy.Hierarchy, d, _ string) error {
			_, err := h.Under(context.Background(), hierarchy.System, hierarchy.Plan{Op: hierarchy.Depart, Node: d}, func(hierarchy.Plan) error { return nil })
			return err
		}},
		{"a kill takes the history between, and its place does not fit it", true, func(h *hierarchy.Hierarchy, _, y string) error {
			_, err := h.Apply(context.Background(), hierarchy.Principal{Name: "test"}, hierarchy.Plan{Op: hierarchy.Kill, Node: y, Recursive: true})
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := t.TempDir()
			be, err := NewXwalBackend(root, 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { be.Close() })
			tree, err := OpenTopologyTree(be.Store(), root)
			if err != nil {
				t.Fatal(err)
			}
			be.Store().SetTree(tree)
			be.SetDetachCarry(func([]string) error { return nil })
			born := func(parent string) string {
				t.Helper()
				id, _, err := be.ForkWith(parent, 0, setPatch(map[string]string{"name": "x"}))
				if err != nil {
					t.Fatal(err)
				}
				return id
			}
			f, _, err := be.CreateForm("", setPatch(map[string]string{"name": "default"}))
			if err != nil {
				t.Fatal(err)
			}
			top := born(f)
			y := born(top)
			from := top
			if row.through {
				from = y
			}
			z, d, q := born(from), born(f), born(f)
			if _, err := be.ApplyForm(d, setPatch(map[string]string{"system.sandbox": "judge"})); err != nil {
				t.Fatal(err)
			}
			eng := be.HierarchyEngine()
			if err := eng.WriteDrawn(map[string]string{z: d, top: z, y: q}, nil, nil, nil); err != nil {
				t.Fatal(err)
			}
			if n, _ := eng.Node(z); n.Stump != "" {
				t.Fatalf("z stands on the outfit %s, the test wants one born of a form", n.Stump)
			}
			if err := row.act(hierarchy.New(eng, hierarchytest.Open{}), d, y); err != nil {
				t.Fatal(err)
			}
			if up, _ := eng.Drawn(z); up != f {
				t.Errorf("z is drawn under %q, want at the top, under its form %s", up, f)
			}
			for _, id := range []string{top, z, q} {
				seen := map[string]bool{}
				for at := id; at != ""; at, _ = eng.Drawn(at) {
					if seen[at] {
						t.Fatalf("%s stands in a ring", id)
					}
					seen[at] = true
				}
			}
		})
	}
}
