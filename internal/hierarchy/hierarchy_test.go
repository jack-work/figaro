package hierarchy_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sort"
	"testing"

	"github.com/jack-work/figaro/internal/hierarchy"
	"github.com/jack-work/figaro/internal/hierarchy/hierarchytest"
)

type fakeEngine struct {
	stored    map[string]string
	over      map[string]string
	owner     map[string]string
	zone      map[string]string
	deadline  map[string]int64
	refuse    bool
	writes    int
	removed   []string
	pins      map[string]string
	removeErr error

	orphansErr error

	component map[string][]string
	tops      map[string]bool
}

func chain() *fakeEngine {
	return &fakeEngine{
		stored:   map[string]string{"stump": "", "P": "stump", "X": "P", "C": "X", "D": "X"},
		over:     map[string]string{},
		owner:    map[string]string{},
		zone:     map[string]string{},
		deadline: map[string]int64{},
	}
}

func (f *fakeEngine) Version() hierarchy.Version {
	return hierarchy.Version{Epoch: "e", Drawn: uint64(f.writes)}
}

func (f *fakeEngine) Node(id string) (hierarchy.Node, bool) {
	if _, ok := f.stored[id]; !ok {
		return hierarchy.Node{}, false
	}
	if f.tops[id] {
		return hierarchy.Node{ID: id, Form: id != "null"}, true
	}
	stump := "stump"
	if f.tops != nil {
		stump = ""
	}
	return hierarchy.Node{ID: id, Aria: id != "stump", Stump: stump, Owner: f.owner[id]}, true
}

func (f *fakeEngine) Drawn(id string) (string, bool) {
	if p, ok := f.over[id]; ok {
		return p, true
	}
	return f.Stored(id)
}

func (f *fakeEngine) Stored(id string) (string, bool) { p, ok := f.stored[id]; return p, ok }

func (f *fakeEngine) DrawnChildren(id string) []string {
	var out []string
	for n := range f.stored {
		if p, _ := f.Drawn(n); p == id && n != id {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

func (f *fakeEngine) Overrides() map[string]string { return maps.Clone(f.over) }

func (f *fakeEngine) DeleteSet(id string) []string {
	out := []string{id}
	for _, k := range f.DrawnChildren(id) {
		out = append(out, f.DeleteSet(k)...)
	}
	return out
}

func (f *fakeEngine) StorageOrphans(id string) ([]string, error) {
	if f.orphansErr != nil {
		return nil, f.orphansErr
	}
	doomed := map[string]bool{}
	for _, d := range f.DeleteSet(id) {
		doomed[d] = true
	}
	var out []string
	for n, up := range f.stored {
		if !doomed[n] && doomed[up] {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (f *fakeEngine) Component(id string) ([]string, error) {
	if f.component != nil {
		return f.component[id], nil
	}
	return []string{id}, nil
}

func (f *fakeEngine) Placement(id string) (string, int64) {
	z := f.zone[id]
	if z == "" {
		z = "local"
	}
	return z, f.deadline[id]
}

func (f *fakeEngine) Survivors(ids []string) ([]string, error) {
	if f.orphansErr != nil {
		return nil, f.orphansErr
	}
	var out []string
	for n := range f.stored {
		if slices.Contains(ids, n) {
			continue
		}
		for up := f.stored[n]; up != ""; up = f.stored[up] {
			if slices.Contains(ids, up) {
				out = append(out, n)
				break
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

func (f *fakeEngine) WriteDrawn(set map[string]string, remove []string, on *hierarchy.Version, ask func() error) error {
	if on != nil && on.Drawn != f.Version().Drawn {
		return hierarchy.ErrOvertaken
	}
	if ask != nil {
		if err := ask(); err != nil {
			return err
		}
	}
	if len(set)+len(remove) == 0 {
		return nil
	}
	f.writes++
	maps.Copy(f.over, set)
	for _, id := range remove {
		delete(f.over, id)
	}
	return nil
}

func (f *fakeEngine) MoveStorage(id, under string) error {
	if f.refuse {
		return hierarchy.ErrStorageRefused
	}
	f.stored[id] = under
	return nil
}

func (f *fakeEngine) Remove(id string, _ bool, expect []string, pins map[string]string, _ uint64) error {
	if f.removeErr != nil {
		return f.removeErr
	}
	f.removed = expect
	f.pins = pins
	for _, gone := range expect {
		for id, up := range f.stored {
			if up == gone && !slices.Contains(expect, id) {
				f.stored[id] = ""
				if pins[id] != "" {
					f.over[id] = pins[id]
				}
			}
		}
	}
	for _, gone := range expect {
		for id, up := range f.over {
			if home, pinned := pins[id]; up == gone && pinned && home != "" {
				f.over[id] = home
			}
		}
		delete(f.over, gone)
		delete(f.stored, gone)
	}
	return nil
}

func (f *fakeEngine) requireNoRing(t *testing.T) {
	t.Helper()
	for id := range f.stored {
		seen := map[string]bool{}
		for at := id; at != ""; at, _ = f.Drawn(at) {
			if seen[at] {
				t.Fatalf("%s stands in a ring: drawn %v, history %v", id, f.over, f.stored)
			}
			seen[at] = true
		}
	}
}

type guardFunc func(hierarchy.Principal, hierarchy.Plan) error

func (g guardFunc) Check(_ context.Context, by hierarchy.Principal, p hierarchy.Plan) (hierarchy.Verdict, error) {
	return hierarchy.Verdict{}, g(by, p)
}

func (g guardFunc) MayConsent(context.Context, hierarchy.Principal, string) error { return nil }

func (guardFunc) Readmit(_ context.Context, by hierarchy.Principal) (hierarchy.Principal, error) {
	return by, nil
}

var anyone = hierarchy.Principal{Name: "user:test"}

func TestANilGuardRefusesEveryPlan(t *testing.T) {
	f := chain()
	h := hierarchy.New(f, nil)
	_, err := h.Apply(context.Background(), anyone, hierarchy.Plan{Op: hierarchy.Promote, Node: "X", Levels: 1})
	if !errors.Is(err, hierarchy.ErrNoGuard) {
		t.Fatalf("apply with no guard = %v, want ErrNoGuard", err)
	}
	if f.writes != 0 {
		t.Fatal("a plan with no guard wrote an edge")
	}
}

func TestPromoteNamesEveryNodeItMoves(t *testing.T) {
	f := chain()
	var seen hierarchy.Plan
	h := hierarchy.New(f, guardFunc(func(_ hierarchy.Principal, p hierarchy.Plan) error { seen = p; return nil }))
	if _, err := h.Apply(context.Background(), anyone, hierarchy.Plan{Op: hierarchy.Promote, Node: "C", Levels: 2}); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, m := range seen.Moves {
		got[m.Node] = m.From + ">" + m.To
	}
	want := map[string]string{"C": "X>stump", "X": "P>C", "P": "stump>C"}
	if !maps.Equal(got, want) {
		t.Fatalf("promote C two levels moved %v, want %v", got, want)
	}
}

// G2: a hand-built plan that leaves out the climbed parent is refused.
func TestAHandBuiltPlanThatHidesTheClimbedParentIsRefused(t *testing.T) {
	f := chain()
	h := hierarchy.New(f, hierarchytest.Open{})
	p := hierarchy.Plan{Op: hierarchy.Promote, Node: "X", Levels: 1,
		Moves: []hierarchy.Move{{Node: "X", From: "P", To: "stump", Tree: hierarchy.Drawn}}}
	if _, err := h.Apply(context.Background(), anyone, p); !errors.Is(err, hierarchy.ErrPlanMismatch) {
		t.Fatalf("apply of a plan missing P = %v, want ErrPlanMismatch", err)
	}
	if f.writes != 0 {
		t.Fatal("a mismatched plan wrote an edge")
	}
}

func TestAStalePlanIsRefused(t *testing.T) {
	f := chain()
	h := hierarchy.New(f, hierarchytest.Open{})
	at := h.Version()
	if _, err := h.Apply(context.Background(), anyone, hierarchy.Plan{Op: hierarchy.Promote, Node: "C", Levels: 1}); err != nil {
		t.Fatal(err)
	}
	_, err := h.Apply(context.Background(), anyone, hierarchy.Plan{Op: hierarchy.Promote, Node: "C", Levels: 1, IfVersion: at})
	if !errors.Is(err, hierarchy.ErrStale) {
		t.Fatalf("apply at an old version = %v, want ErrStale", err)
	}
}

func TestDrawnOnlyRewritesStorageMovesAndChecksAgain(t *testing.T) {
	f := chain()
	calls := 0
	h := hierarchy.New(f, guardFunc(func(_ hierarchy.Principal, p hierarchy.Plan) error {
		calls++
		for _, m := range p.Moves {
			if m.Tree == hierarchy.Storage {
				return hierarchy.ErrDrawnOnly
			}
		}
		return nil
	}))
	p, err := h.Apply(context.Background(), anyone, hierarchy.Plan{Op: hierarchy.Arrange, Parents: map[string]string{"C": "P"}, Storage: true})
	if err != nil {
		t.Fatal(err)
	}
	if judgedBeforeTheClaimAndUnderIt := 2; calls != 2*judgedBeforeTheClaimAndUnderIt || p.Moves[0].Tree != hierarchy.Drawn {
		t.Fatalf("calls %d, moves %+v: want a second check of the drawn plan", calls, p.Moves)
	}
	if f.stored["C"] != "X" || f.over["C"] != "P" {
		t.Fatalf("stored %q, drawn %q: want history under X, drawn under P", f.stored["C"], f.over["C"])
	}
}

func TestAStorageMoveTheStoreRefusesIsDrawn(t *testing.T) {
	f := chain()
	f.refuse = true
	h := hierarchy.New(f, hierarchytest.Open{})
	p, err := h.Apply(context.Background(), anyone, hierarchy.Plan{Op: hierarchy.Arrange, Parents: map[string]string{"C": "P"}, Storage: true})
	if err != nil {
		t.Fatal(err)
	}
	if p.Moves[0].Tree != hierarchy.Drawn || f.over["C"] != "P" {
		t.Fatalf("moves %+v, override %q: want the refused storage move drawn", p.Moves, f.over["C"])
	}
}

// G5: an orphan drawn under a node in another sandbox, or one with a
// nearer deadline, goes to the nearest storage ancestor that is neither.
func TestAnOrphanIsRehomedPastAnotherSandboxAndANearerDeadline(t *testing.T) {
	f := chain()
	f.stored["Y"] = "P"
	f.stored["Z"] = "Y"
	f.stored["O"] = "Z"
	f.over["O"] = "boxy"
	f.stored["boxy"] = "stump"
	f.zone["boxy"] = "judge"
	f.deadline["Y"] = 5
	f.deadline["O"] = 10
	var seen hierarchy.Plan
	h := hierarchy.New(f, guardFunc(func(_ hierarchy.Principal, p hierarchy.Plan) error { seen = p; return nil }))
	if _, err := h.Apply(context.Background(), hierarchy.System, hierarchy.Plan{Op: hierarchy.Purge, Node: "Z"}); err != nil {
		t.Fatal(err)
	}
	if len(seen.Moves) != 1 || seen.Moves[0].Node != "O" || seen.Moves[0].To != "P" || !seen.Moves[0].Rehome {
		t.Fatalf("re-homes %+v, want O under P (past boxy's sandbox and Y's nearer deadline)", seen.Moves)
	}
	if f.pins["O"] != "P" {
		t.Fatalf("the store was told to pin O under %q, want P", f.pins["O"])
	}
}

// Who reads its history through what a delete takes cannot be said while a
// marker is unread. Then no delete is planned, so none begins.
var errUnread = errors.New("unread marker")

func TestNoDeleteIsPlannedWhileItsOrphansAreNotKnown(t *testing.T) {
	for name, p := range map[string]hierarchy.Plan{
		"kill -r":              {Op: hierarchy.Kill, Node: "X", Recursive: true},
		"kill --keep-children": {Op: hierarchy.Kill, Node: "X", Lift: true},
		"reap":                 {Op: hierarchy.Reap, Node: "X"},
		"sweep":                {Op: hierarchy.Sweep, Node: "X"},
		"purge":                {Op: hierarchy.Purge, Node: "X"},
		"discard":              {Op: hierarchy.Discard, Node: "C"},
	} {
		t.Run(name, func(t *testing.T) {
			f := chain()
			f.orphansErr = errUnread
			h := hierarchy.New(f, hierarchytest.Open{})
			if _, err := h.Check(context.Background(), anyone, p); !errors.Is(err, errUnread) {
				t.Errorf("check = %v, want the unread marker", err)
			}
			if p.Op != hierarchy.Reap {
				if _, err := h.Apply(context.Background(), anyone, p); !errors.Is(err, errUnread) {
					t.Errorf("apply = %v, want the unread marker", err)
				}
			}
			if f.removed != nil || f.writes != 0 {
				t.Errorf("removed %v, wrote %d times", f.removed, f.writes)
			}
		})
	}
}

func TestAKillTakesExactlyTheDecidedSet(t *testing.T) {
	f := chain()
	h := hierarchy.New(f, hierarchytest.Open{})
	_, err := h.Apply(context.Background(), anyone, hierarchy.Plan{Op: hierarchy.Kill, Node: "X", Recursive: true, Delete: []string{"X", "C"}})
	if !errors.Is(err, hierarchy.ErrPlanMismatch) {
		t.Fatalf("kill -r with a stale decided set = %v, want ErrPlanMismatch", err)
	}
	if f.removed != nil {
		t.Fatal("a mismatched delete reached the store")
	}
	if _, err := h.Apply(context.Background(), anyone, hierarchy.Plan{Op: hierarchy.Kill, Node: "X", Recursive: true, Delete: []string{"X", "C", "D"}}); err != nil {
		t.Fatal(err)
	}
	if len(f.removed) != 3 {
		t.Fatalf("removed %v, want X C D", f.removed)
	}
}

// C3: a node drawn under a departing one is re-homed under G5, and every
// override naming a departed node goes.
func TestADepartureRehomesWhatWasDrawnUnderIt(t *testing.T) {
	f := chain()
	f.stored["Y"] = "P"
	f.stored["boxy"] = "stump"
	f.zone["boxy"] = "judge"
	f.over["Y"] = "C"
	f.over["C"] = "boxy"
	h := hierarchy.New(f, hierarchytest.Open{})
	committed := false
	p, err := h.Under(context.Background(), hierarchy.System, hierarchy.Plan{Op: hierarchy.Depart, Node: "C", Delete: []string{"C"}},
		func(hierarchy.Plan) error { committed = true; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if !committed || len(p.Moves) != 1 || p.Moves[0].Node != "Y" || p.Moves[0].To != "P" {
		t.Fatalf("committed %v, moves %+v: want Y re-homed under P", committed, p.Moves)
	}
	if _, ok := f.over["C"]; ok {
		t.Fatal("the departed node's own override was kept")
	}
	if _, ok := f.over["Y"]; ok {
		t.Fatal("Y should fall back to its history parent P, with no override")
	}
}

func TestNoHomeClosesARingInTheTreeThatIsWritten(t *testing.T) {
	kill := func(id string, lift bool) func(h *hierarchy.Hierarchy) error {
		return func(h *hierarchy.Hierarchy) error {
			_, err := h.Apply(context.Background(), anyone, hierarchy.Plan{Op: hierarchy.Kill, Node: id, Recursive: !lift, Lift: lift})
			return err
		}
	}
	leaves := func(h *hierarchy.Hierarchy) error {
		_, err := h.Under(context.Background(), hierarchy.System, hierarchy.Plan{Op: hierarchy.Depart, Node: "D"}, func(hierarchy.Plan) error { return nil })
		return err
	}
	for _, row := range []struct {
		name          string
		stored, drawn map[string]string
		zones         map[string]string
		ends          map[string]int64
		act           func(h *hierarchy.Hierarchy) error
		want          map[string]string
	}{
		{
			name:   "one leaves, its history parent stands below it",
			stored: map[string]string{"G": "F", "H": "G", "Z": "H", "D": "F"},
			drawn:  map[string]string{"Z": "D", "H": "Z"},
			act:    leaves,
			want:   map[string]string{"Z": "G", "H": "Z"},
		},
		{
			name:   "the same, by a kill that takes the history between",
			stored: map[string]string{"G": "F", "H": "G", "Y": "H", "Z": "Y", "D": "F"},
			drawn:  map[string]string{"Z": "D", "H": "Z", "Y": "G"},
			zones:  map[string]string{"D": "judge"},
			act:    kill("Y", false),
			want:   map[string]string{"Z": "G", "H": "Z"},
		},
		{
			name:   "the same, by a kill that lifts",
			stored: map[string]string{"G": "F", "H": "G", "Y": "H", "Z": "Y", "D": "F"},
			drawn:  map[string]string{"Z": "D", "H": "Z", "Y": "G"},
			zones:  map[string]string{"D": "judge"},
			act:    kill("Y", true),
			want:   map[string]string{"Z": "G", "H": "Z"},
		},
		{
			name:   "two leave one parent",
			stored: map[string]string{"G": "F", "b": "G", "a": "b", "Z1": "a", "Z2": "a", "D": "F"},
			drawn:  map[string]string{"Z1": "D", "Z2": "D", "a": "Z2", "b": "Z1"},
			act:    leaves,
			want:   map[string]string{"Z1": "a", "Z2": "G"},
		},
		{
			name:   "two misfits in one kill",
			stored: map[string]string{"G": "F", "b": "G", "a": "b", "Y": "a", "Z1": "Y", "Z2": "Y", "D": "F"},
			drawn:  map[string]string{"Z1": "D", "Z2": "D", "a": "Z2", "b": "Z1", "Y": "G"},
			zones:  map[string]string{"D": "judge"},
			act:    kill("Y", false),
			want:   map[string]string{"Z1": "a", "Z2": "G"},
		},
		{
			name:   "two misfits in one kill that lifts",
			stored: map[string]string{"G": "F", "b": "G", "a": "b", "Y": "a", "Z1": "Y", "Z2": "Y", "D": "F"},
			drawn:  map[string]string{"Z1": "D", "Z2": "D", "a": "Z2", "b": "Z1", "Y": "G"},
			zones:  map[string]string{"D": "judge"},
			act:    kill("Y", true),
			want:   map[string]string{"Z1": "a", "Z2": "G"},
		},
		{
			name:   "one is an orphan only after the lift",
			stored: map[string]string{"G": "F", "b": "G", "a": "b", "X": "a", "K": "G", "Z1": "X", "Z2": "X", "D": "F"},
			drawn:  map[string]string{"X": "G", "K": "X", "Z1": "K", "Z2": "D", "a": "Z1", "b": "Z2"},
			zones:  map[string]string{"D": "judge", "K": "judge"},
			act:    kill("X", true),
			want:   map[string]string{"K": "G"},
		},
		{
			name:   "one leaves, nobody stands above its history parent",
			stored: map[string]string{"H": "F", "Z": "H", "D": "F"},
			drawn:  map[string]string{"Z": "D", "H": "Z"},
			act:    leaves,
			want:   map[string]string{"Z": "F", "H": "Z"},
		},
		{
			name:   "the same, and the form it was born of is drawn under it",
			stored: map[string]string{"H": "F", "Z": "H", "D": "null"},
			drawn:  map[string]string{"Z": "D", "H": "Z", "F": "Z"},
			act:    leaves,
			want:   map[string]string{"Z": "null", "H": "Z", "F": "Z"},
		},
		{
			name:   "the form it was born of ends before it",
			stored: map[string]string{"H": "F", "Z": "H", "D": "F"},
			drawn:  map[string]string{"Z": "D", "H": "Z"},
			ends:   map[string]int64{"F": 5},
			act:    leaves,
			want:   map[string]string{"Z": "null", "H": "Z"},
		},
		{
			name:   "the form goes with all it holds, one stands elsewhere and does not fit there",
			stored: map[string]string{"H": "F", "Z": "H", "D": "null"},
			drawn:  map[string]string{"Z": "D"},
			zones:  map[string]string{"D": "judge"},
			act:    kill("F", false),
			want:   map[string]string{"Z": "null"},
		},
		{
			name:   "one somebody put under a form that ends before it stays there",
			stored: map[string]string{"H": "F", "Y": "H", "Z": "Y"},
			drawn:  map[string]string{"Z": "L", "Y": "F"},
			ends:   map[string]int64{"L": 5},
			act:    kill("Y", false),
			want:   map[string]string{"Z": "L"},
		},
		{
			name:   "a kill with two misfits, one of them at the top",
			stored: map[string]string{"u": "F", "Y": "u", "Z1": "Y", "Z2": "Y", "E": "F", "D": "F", "Q": "F"},
			drawn:  map[string]string{"Y": "Q", "Z2": "E", "D": "Z2", "Z1": "D", "u": "Z1"},
			zones:  map[string]string{"E": "judge", "D": "judge"},
			act:    kill("Y", false),
			want:   map[string]string{"Z1": "F"},
		},
		{
			name:   "a lift, and one whose history runs through the lifted child",
			stored: map[string]string{"u": "F", "X": "u", "Z": "X", "K": "F", "W": "K", "E": "F", "D": "F", "Q": "F"},
			drawn:  map[string]string{"X": "Q", "K": "X", "Z": "E", "D": "Z", "W": "D", "u": "W"},
			zones:  map[string]string{"E": "judge", "D": "judge"},
			act:    kill("X", true),
			want:   map[string]string{"W": "D", "Z": "F"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := chain()
			f.stored, f.over = maps.Clone(row.stored), maps.Clone(row.drawn)
			f.stored["null"], f.stored["F"], f.stored["L"], f.stored["stump"] = "", "null", "null", "null"
			f.tops = map[string]bool{"null": true, "F": true, "L": true}
			maps.Copy(f.zone, row.zones)
			maps.Copy(f.deadline, row.ends)
			if err := row.act(hierarchy.New(f, hierarchytest.Open{})); err != nil {
				t.Fatal(err)
			}
			f.requireNoRing(t)
			for id, want := range row.want {
				if up, _ := f.Drawn(id); up != want {
					t.Errorf("%s is drawn under %q, want %q", id, up, want)
				}
			}
		})
	}
}

type engineWithDead struct {
	*fakeEngine
	dead, sealed map[string]bool
}

func (e engineWithDead) Buried(id string) bool { return e.dead[id] }

func (e engineWithDead) Doomed(id string) bool { return e.dead[id] || e.sealed[id] }

// A deleted form stays in the tree while somebody studies it, and nobody is
// shown it; before that it is sealed, and still shown. Whoever goes home
// passes over both, to the next one above.
func TestNobodyGoesHomeUnderADeletedForm(t *testing.T) {
	for _, row := range []struct {
		name         string
		dead, sealed map[string]bool
		want         string
	}{
		{"its form lives", nil, nil, "F"},
		{"its form is deleted", map[string]bool{"F": true}, nil, "null"},
		{"its form is sealed", nil, map[string]bool{"F": true}, "null"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := chain()
			f.stored = map[string]string{"null": "", "F": "null", "H": "F", "Y": "H", "Z": "Y", "D": "null"}
			f.over = map[string]string{"Z": "D", "Y": "F", "H": "Z"}
			f.zone["D"] = "judge"
			f.tops = map[string]bool{"null": true, "F": true}
			h := hierarchy.New(engineWithDead{f, row.dead, row.sealed}, hierarchytest.Open{})
			if _, err := h.Apply(context.Background(), anyone, hierarchy.Plan{Op: hierarchy.Kill, Node: "Y"}); err != nil {
				t.Fatal(err)
			}
			f.requireNoRing(t)
			if up, _ := f.Drawn("Z"); up != row.want {
				t.Errorf("Z is drawn under %q, want %q", up, row.want)
			}
		})
	}
}

func TestApplyAndUnderKeepTheirOps(t *testing.T) {
	h := hierarchy.New(chain(), hierarchytest.Open{})
	if _, err := h.Apply(context.Background(), anyone, hierarchy.Plan{Op: hierarchy.Reap, Node: "X"}); !errors.Is(err, hierarchy.ErrNotApply) {
		t.Fatalf("Apply(Reap) = %v, want ErrNotApply", err)
	}
	if _, err := h.Under(context.Background(), anyone, hierarchy.Plan{Op: hierarchy.Kill, Node: "X"}, func(hierarchy.Plan) error { return nil }); !errors.Is(err, hierarchy.ErrNotUnder) {
		t.Fatalf("Under(Kill) = %v, want ErrNotUnder", err)
	}
}

func TestAReapRunsItsCommitOnTheDerivedSet(t *testing.T) {
	f := chain()
	h := hierarchy.New(f, hierarchytest.Open{})
	_, err := h.Under(context.Background(), anyone, hierarchy.Plan{Op: hierarchy.Reap, Node: "X", Delete: []string{"X", "C"}},
		func(hierarchy.Plan) error { t.Fatal("a reap of a stale set ran its commit"); return nil })
	if !errors.Is(err, hierarchy.ErrPlanMismatch) {
		t.Fatalf("reap of a stale set = %v, want ErrPlanMismatch", err)
	}
}

// n3: a departure takes the component the store holds for its root, not the
// list its caller names; a list that disagrees is refused.
func TestADepartureTakesTheComponentTheStoreHolds(t *testing.T) {
	f := chain()
	f.component = map[string][]string{"X": {"X", "C", "D"}}
	h := hierarchy.New(f, hierarchytest.Open{})
	commit := func(hierarchy.Plan) error { return nil }
	_, err := h.Under(context.Background(), hierarchy.System, hierarchy.Plan{Op: hierarchy.Depart, Node: "X", Delete: []string{"X", "C"}}, commit)
	if !errors.Is(err, hierarchy.ErrPlanMismatch) {
		t.Fatalf("a departure naming less than its component = %v, want ErrPlanMismatch", err)
	}
	p, err := h.Under(context.Background(), hierarchy.System, hierarchy.Plan{Op: hierarchy.Depart, Node: "X"}, commit)
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(p.Delete)
	if len(p.Delete) != 3 || p.Delete[0] != "C" || p.Delete[1] != "D" || p.Delete[2] != "X" {
		t.Fatalf("departure took %v, want C D X", p.Delete)
	}
}
