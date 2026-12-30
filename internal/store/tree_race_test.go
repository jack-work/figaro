package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jack-work/figaro/internal/hierarchy"
	"github.com/jack-work/figaro/internal/hierarchy/hierarchytest"
	"github.com/jack-work/figaro/internal/store"
)

type treeRace struct {
	t      *testing.T
	be     *store.XwalBackend
	h      *hierarchy.Hierarchy
	outfit string
	ids    map[string]string
	at     func(point, id string)
	first  error
	beside error
}

type parkingAt struct{ f *treeRace }

func (g parkingAt) Check(_ context.Context, _ hierarchy.Principal, p hierarchy.Plan) (hierarchy.Verdict, error) {
	for _, m := range p.Moves {
		if shut := g.f.ids["shut"]; shut != "" && m.To == shut && p.Consent == nil {
			return hierarchy.Verdict{Park: shut}, nil
		}
	}
	return hierarchy.Verdict{}, nil
}

func (parkingAt) MayConsent(context.Context, hierarchy.Principal, string) error { return nil }

func (parkingAt) Readmit(_ context.Context, by hierarchy.Principal) (hierarchy.Principal, error) {
	return by, nil
}

func newTreeRace(t *testing.T) *treeRace {
	t.Helper()
	be, outfit := ttlPresentBackend(t)
	f := &treeRace{t: t, be: be, outfit: outfit, ids: map[string]string{}, at: func(string, string) {}}
	at := func(point, id string) { f.at(point, id) }
	be.SetDetachCarry(func([]string) error { f.at("carry", ""); return nil })
	f.h = hierarchy.New(hierarchytest.Engine{Engine: be.HierarchyEngine(), At: at}, hierarchytest.Guard{Guard: parkingAt{f}, At: at})
	return f
}

func (f *treeRace) top(names ...string) {
	f.t.Helper()
	for _, n := range names {
		id, err := f.be.CreateConversation(f.outfit)
		if err != nil {
			f.t.Fatal(err)
		}
		f.ids[n] = id
	}
}

func (f *treeRace) fork(parent, child string) {
	f.t.Helper()
	_, id, err := f.be.Fork(f.ids[parent])
	if err != nil {
		f.t.Fatal(err)
	}
	f.ids[child] = id
}

func (f *treeRace) apply(p hierarchy.Plan) error {
	_, err := f.h.Apply(context.Background(), hierarchy.Principal{Name: "test"}, p)
	return err
}

func (f *treeRace) place(name, under string) error {
	return f.apply(hierarchy.Plan{Op: hierarchy.Arrange, Parents: map[string]string{f.ids[name]: f.ids[under]}})
}

func (f *treeRace) moveHistory(name, under string) error {
	return f.apply(hierarchy.Plan{Op: hierarchy.Arrange, Parents: map[string]string{f.ids[name]: f.ids[under]}, Storage: true})
}

func (f *treeRace) kill(name string, recursive bool) error {
	return f.apply(hierarchy.Plan{Op: hierarchy.Kill, Node: f.ids[name], Recursive: recursive})
}

func (f *treeRace) killKeepingChildren(name string) error {
	return f.apply(hierarchy.Plan{Op: hierarchy.Kill, Node: f.ids[name], Lift: true})
}

func (f *treeRace) must(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *treeRace) lives(name string) bool {
	_, ok := f.be.Node(f.ids[name])
	return ok && !f.be.Buried(f.ids[name])
}

func (f *treeRace) drawnUnder(name string) string {
	up, _ := f.h.Drawn(f.ids[name])
	return up
}

func (f *treeRace) historyUnder(name string) string {
	n, _ := f.be.Node(f.ids[name])
	return n.Parent
}

func (f *treeRace) stands(name, under string) bool {
	return f.lives(name) && f.lives(under) && f.drawnUnder(name) == f.ids[under]
}

func (f *treeRace) requireWhole() {
	f.t.Helper()
	for name, id := range f.ids {
		if !f.lives(name) {
			continue
		}
		seen := map[string]bool{}
		for at := id; at != ""; at, _ = f.h.Drawn(at) {
			if seen[at] {
				f.t.Fatalf("%s is drawn under itself (first call: %v, the one beside it: %v)", name, f.first, f.beside)
			}
			seen[at] = true
			if _, here := f.be.Node(at); at != "null" && (!here || f.be.Buried(at)) {
				f.t.Fatalf("%s lives below %s, which is gone (first call: %v, the one beside it: %v)", name, at, f.first, f.beside)
			}
		}
	}
}

// Two changes of the tree at once: the second runs at the named point inside
// the first. Whatever each of them said is true afterwards.
func TestTwoTreeChangesAtOnce(t *testing.T) {
	const token = "feedf00d"
	oneOf := func(t *testing.T, f *treeRace) {
		if (f.first == nil) == (f.beside == nil) {
			t.Fatalf("the first = %v, the second = %v; want exactly one to land", f.first, f.beside)
		}
	}
	withSurvivor := func(f *treeRace) {
		f.top("d", "q", "n")
		f.fork("d", "m")
		f.fork("m", "o")
		f.must(f.place("o", "q"))
	}
	survivorStands := func(t *testing.T, f *treeRace) {
		if f.lives("d") != (f.first != nil) || !f.lives("n") || !f.stands("o", "q") {
			t.Fatalf("the kill = %v, d lives %t, n lives %t, the survivor is drawn under %q, want %q", f.first, f.lives("d"), f.lives("n"), f.drawnUnder("o"), f.ids["q"])
		}
	}
	for _, row := range []struct {
		name   string
		tree   func(f *treeRace)
		point  string
		on     string
		first  func(f *treeRace) error
		beside func(f *treeRace) error
		want   func(t *testing.T, f *treeRace)
	}{
		{
			name:   "two moves that would close a cycle",
			tree:   func(f *treeRace) { f.top("x", "y") },
			point:  "judged",
			first:  func(f *treeRace) error { return f.place("x", "y") },
			beside: func(f *treeRace) error { return f.place("y", "x") },
			want:   oneOf,
		},
		{
			name:   "a history move and a drawn move that would close a cycle",
			tree:   func(f *treeRace) { f.top("x", "y") },
			point:  "history",
			first:  func(f *treeRace) error { return f.moveHistory("x", "y") },
			beside: func(f *treeRace) error { return f.place("y", "x") },
			want:   oneOf,
		},
		{
			name:   "two history moves that would close a cycle",
			tree:   func(f *treeRace) { f.top("x", "y") },
			point:  "history",
			first:  func(f *treeRace) error { return f.moveHistory("x", "y") },
			beside: func(f *treeRace) error { return f.moveHistory("y", "x") },
			want:   oneOf,
		},
		{
			name:   "two history moves of one figaro",
			tree:   func(f *treeRace) { f.top("x", "a", "b") },
			point:  "history",
			first:  func(f *treeRace) error { return f.moveHistory("x", "a") },
			beside: func(f *treeRace) error { return f.moveHistory("x", "b") },
			want: func(t *testing.T, f *treeRace) {
				if f.first != nil || f.beside != nil || !f.stands("x", "b") || f.historyUnder("x") != f.ids["b"] {
					t.Fatalf("x to a = %v, to b = %v; drawn under %q, its history under %q; want both under b", f.first, f.beside, f.drawnUnder("x"), f.historyUnder("x"))
				}
			},
		},
		{
			name:  "a move of the figaro whose history moves, to where its history was",
			tree:  func(f *treeRace) { f.top("x", "a") },
			point: "history",
			first: func(f *treeRace) error { return f.moveHistory("x", "a") },
			beside: func(f *treeRace) error {
				return f.apply(hierarchy.Plan{Op: hierarchy.Arrange, Parents: map[string]string{f.ids["x"]: ""}})
			},
			want: func(t *testing.T, f *treeRace) {
				if f.first != nil || f.beside != nil || f.drawnUnder("x") != f.outfit {
					t.Fatalf("x to a = %v, then home = %v; x is drawn under %q", f.first, f.beside, f.drawnUnder("x"))
				}
			},
		},
		{
			name: "a move judged while the parents above it change",
			tree: func(f *treeRace) {
				f.top("root", "m", "y", "x")
				f.must(f.place("m", "root"))
				f.must(f.place("y", "m"))
			},
			point:  "read",
			on:     "y",
			first:  func(f *treeRace) error { return f.place("x", "y") },
			beside: func(f *treeRace) error { return errors.Join(f.place("y", "root"), f.place("m", "x")) },
			want: func(t *testing.T, f *treeRace) {
				if f.first != nil || f.beside != nil || !f.stands("x", "y") || !f.stands("y", "root") || !f.stands("m", "x") {
					t.Fatalf("x under y = %v, y to the root and m under x = %v; x was never below itself, want all to stand", f.first, f.beside)
				}
			},
		},
		{
			name: "a kill that keeps the children, one of whom moves away",
			tree: func(f *treeRace) {
				f.top("p", "q")
				f.fork("p", "x")
				f.fork("x", "k")
				f.fork("k", "below")
			},
			point:  "write",
			first:  func(f *treeRace) error { return f.killKeepingChildren("x") },
			beside: func(f *treeRace) error { return f.place("k", "q") },
			want: func(t *testing.T, f *treeRace) {
				if f.first != nil || f.beside != nil || f.lives("x") || !f.stands("k", "q") || !f.stands("below", "k") {
					t.Fatalf("the kill = %v, the move = %v; x lives %t, k is drawn under %q, below under %q", f.first, f.beside, f.lives("x"), f.drawnUnder("k"), f.drawnUnder("below"))
				}
			},
		},
		{
			name: "a kill that keeps the children, beside one of the parent they go to",
			tree: func(f *treeRace) {
				f.top("g", "other")
				f.fork("g", "p")
				f.fork("p", "k")
			},
			point:  "write",
			first:  func(f *treeRace) error { return f.killKeepingChildren("p") },
			beside: func(f *treeRace) error { return f.killKeepingChildren("g") },
			want: func(t *testing.T, f *treeRace) {
				if f.first != nil || f.beside != nil || f.lives("p") || f.lives("g") || !f.lives("k") || f.drawnUnder("k") != f.outfit {
					t.Fatalf("the kill of p = %v, of g = %v; k lives %t, drawn under %q", f.first, f.beside, f.lives("k"), f.drawnUnder("k"))
				}
			},
		},
		{
			name:   "a move onto a figaro that is being deleted",
			tree:   withSurvivor,
			point:  "carry",
			first:  func(f *treeRace) error { return f.kill("d", true) },
			beside: func(f *treeRace) error { return f.place("n", "m") },
			want: func(t *testing.T, f *treeRace) {
				survivorStands(t, f)
				if f.beside == nil {
					t.Fatal("the move said yes, under a figaro that is gone")
				}
			},
		},
		{
			name:   "a move out of a figaro that is being deleted",
			tree:   withSurvivor,
			point:  "carry",
			first:  func(f *treeRace) error { return f.kill("d", true) },
			beside: func(f *treeRace) error { return f.place("m", "q") },
			want: func(t *testing.T, f *treeRace) {
				survivorStands(t, f)
				if f.lives("m") != (f.beside == nil) {
					t.Fatalf("the move out = %v and m lives %t", f.beside, f.lives("m"))
				}
			},
		},
		{
			name:   "a move judged before a delete of its new place",
			tree:   func(f *treeRace) { f.top("p", "n") },
			point:  "write",
			first:  func(f *treeRace) error { return f.place("n", "p") },
			beside: func(f *treeRace) error { return f.kill("p", false) },
			want: func(t *testing.T, f *treeRace) {
				if f.beside != nil || f.lives("p") || f.first == nil || f.drawnUnder("n") != f.outfit {
					t.Fatalf("the kill = %v, the move = %v, n is drawn under %q", f.beside, f.first, f.drawnUnder("n"))
				}
			},
		},
		{
			name:   "a history move of a survivor",
			tree:   withSurvivor,
			point:  "carry",
			first:  func(f *treeRace) error { return f.kill("d", true) },
			beside: func(f *treeRace) error { return f.moveHistory("o", "n") },
			want: func(t *testing.T, f *treeRace) {
				if f.first != nil || f.beside != nil || f.lives("d") || !f.stands("o", "n") || f.historyUnder("o") != f.ids["n"] {
					t.Fatalf("the kill = %v, the move = %v; o is drawn under %q, its history under %q", f.first, f.beside, f.drawnUnder("o"), f.historyUnder("o"))
				}
			},
		},
		{
			name: "a delete of the place a survivor stands at",
			tree: func(f *treeRace) {
				f.top("d", "q")
				f.fork("q", "in")
				f.fork("d", "x")
				f.must(f.place("x", "in"))
			},
			point:  "carry",
			first:  func(f *treeRace) error { return f.kill("d", true) },
			beside: func(f *treeRace) error { return f.kill("q", true) },
			want: func(t *testing.T, f *treeRace) {
				if f.first != nil || f.beside != nil || f.lives("q") || f.lives("x") {
					t.Fatalf("the kill of d = %v, of q = %v; q lives %t, x lives %t", f.first, f.beside, f.lives("q"), f.lives("x"))
				}
			},
		},
		{
			name: "a delete of a figaro and one of the figaro above it",
			tree: func(f *treeRace) {
				f.top("p")
				f.fork("p", "c")
				f.fork("c", "below")
			},
			point:  "remove",
			first:  func(f *treeRace) error { return f.kill("c", true) },
			beside: func(f *treeRace) error { return f.kill("p", true) },
			want: func(t *testing.T, f *treeRace) {
				if f.first != nil || f.beside != nil || f.lives("p") || f.lives("c") || f.lives("below") {
					t.Fatalf("the kill of c = %v, of p = %v", f.first, f.beside)
				}
			},
		},
		{
			name:  "a move under a figaro that leaves for another host",
			tree:  func(f *treeRace) { f.top("d", "n") },
			point: "leaving",
			first: func(f *treeRace) error {
				out, err := f.be.ExportComponent(f.ids["d"], token)
				if err != nil {
					return err
				}
				defer out.Close()
				defer f.be.HoldGoing([]string{f.ids["d"]})()
				_, err = f.h.Under(context.Background(), hierarchy.System, hierarchy.Plan{Op: hierarchy.Depart, Node: f.ids["d"]}, func(hierarchy.Plan) error {
					f.at("leaving", f.ids["d"])
					return f.be.RemoveMoved(out.Component, token, nil)
				})
				return err
			},
			beside: func(f *treeRace) error { return f.place("n", "d") },
			want: func(t *testing.T, f *treeRace) {
				if f.first != nil || f.lives("d") || !f.lives("n") || f.beside == nil {
					t.Fatalf("the departure = %v, the move under it = %v; d lives %t, n lives %t", f.first, f.beside, f.lives("d"), f.lives("n"))
				}
			},
		},
		{
			name: "two accepts of one proposal",
			tree: func(f *treeRace) {
				f.top("shut", "x")
				var parked *hierarchy.ParkedError
				if err := f.place("x", "shut"); !errors.As(err, &parked) {
					f.t.Fatalf("x under shut = %v, want it parked", err)
				}
				f.ids["proposal"] = parked.Proposal.ID
			},
			point:  "consent",
			first:  func(f *treeRace) error { return f.accept() },
			beside: func(f *treeRace) error { return f.accept() },
			want: func(t *testing.T, f *treeRace) {
				oneOf(t, f)
				if !errors.Is(errors.Join(f.first, f.beside), hierarchy.ErrNoProposal) || !f.stands("x", "shut") {
					t.Fatalf("two accepts = %v and %v; x is drawn under %q", f.first, f.beside, f.drawnUnder("x"))
				}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newTreeRace(t)
			row.tree(f)
			meet := hierarchytest.Meet(func() { f.beside = row.beside(f) })
			f.at = func(point, id string) {
				if point == row.point && (row.on == "" || id == f.ids[row.on]) {
					meet.Now()
				}
			}
			f.first = row.first(f)
			if !meet.Begun() {
				t.Fatalf("the first call never reached %q: %v", row.point, f.first)
			}
			meet.Wait()
			f.requireWhole()
			row.want(t, f)
		})
	}
}

func (f *treeRace) accept() error {
	_, err := f.h.Accept(context.Background(), hierarchy.Principal{Name: "holder"}, f.ids["shut"], f.ids["proposal"])
	return err
}
