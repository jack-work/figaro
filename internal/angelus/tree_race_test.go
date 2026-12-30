package angelus

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/hierarchy"
	"github.com/jack-work/figaro/internal/hierarchy/hierarchytest"
	"github.com/jack-work/figaro/internal/store"
)

type fleetRace struct {
	t      *testing.T
	hs     *Handlers
	be     *store.XwalBackend
	outfit string
	ids    map[string]string
	at     func(point, id string)
	first  error
	beside error
}

func newFleetRace(t *testing.T) *fleetRace {
	t.Helper()
	hs, be, outfit := fanoutHandlers(t)
	f := &fleetRace{t: t, hs: hs, be: be, outfit: outfit, ids: map[string]string{}, at: func(string, string) {}}
	at := func(point, id string) { f.at(point, id) }
	a := hs.h.angelus
	a.topology()
	a.Topology = hierarchy.New(hierarchytest.Engine{Engine: be.HierarchyEngine(), At: at}, hierarchytest.Guard{Guard: a.DefaultTopologyGuard(), At: at})
	return f
}

func (f *fleetRace) top(names ...string) {
	f.t.Helper()
	for _, n := range names {
		id, err := f.be.CreateConversation(f.outfit)
		if err != nil {
			f.t.Fatal(err)
		}
		f.ids[n] = id
	}
}

func (f *fleetRace) fork(parent, child string) {
	f.t.Helper()
	out, err := callFork(f.t, f.hs, rpc.ForkRequest{FigaroID: f.ids[parent]})
	if err != nil {
		f.t.Fatal(err)
	}
	f.ids[child] = out.Alternative
}

func (f *fleetRace) call(method string, req any) error {
	raw, err := json.Marshal(req)
	if err != nil {
		return err
	}
	_, err = f.hs.Map[method](inProcess(context.Background()), raw)
	return err
}

func (f *fleetRace) place(name, under string) error {
	return f.call(rpc.MethodPlace, rpc.PlaceRequest{FigaroID: f.ids[name], Under: f.ids[under]})
}

func (f *fleetRace) reap(name string) error {
	return f.call(rpc.MethodKill, rpc.KillRequest{FigaroID: f.ids[name], Recursive: true, GraceMS: time.Hour.Milliseconds()})
}

func (f *fleetRace) seat(successor, pred string) error {
	raw, _ := json.Marshal(rpc.SeatRequest{FigaroID: f.ids[pred], Successor: f.ids[successor]})
	out, err := f.hs.Map[rpc.MethodSeat](inProcess(context.Background()), raw)
	if err != nil {
		return err
	}
	if r := out.(rpc.SeatResponse); r.FailedAt != "" {
		return fmt.Errorf("%s: %s", r.FailedAt, r.Error)
	}
	return nil
}

func (f *fleetRace) drawn(name string) string {
	up, _ := f.hs.h.angelus.topology().Drawn(f.ids[name])
	return up
}

func (f *fleetRace) reapedWith(name string) string {
	meta, _ := f.be.Meta(f.ids[name])
	if meta == nil || meta.ReapedAtMS == 0 {
		return ""
	}
	return meta.ReapedRoot
}

func (f *fleetRace) requireCounted() {
	f.t.Helper()
	if d := f.hs.h.angelus.fanoutDrift(); len(d) != 0 {
		f.t.Fatalf("the counts are not the tree's (first call: %v, the one beside it: %v): %+v", f.first, f.beside, d)
	}
}

// The same for what the daemon keeps beside the tree: limits, counts, marks.
func TestTwoFleetChangesAtOnce(t *testing.T) {
	for _, row := range []struct {
		name   string
		tree   func(f *fleetRace)
		point  string
		first  func(f *fleetRace) error
		beside func(f *fleetRace) error
		want   func(t *testing.T, f *fleetRace)
	}{
		{
			name: "two moves into the last place of a parent",
			tree: func(f *fleetRace) {
				f.top("p", "x", "y")
				f.fork("p", "kid")
				setMaxChildren(f.t, f.be, f.ids["p"], 2)
			},
			point:  "judged",
			first:  func(f *fleetRace) error { return f.place("x", "p") },
			beside: func(f *fleetRace) error { return f.place("y", "p") },
			want: func(t *testing.T, f *fleetRace) {
				if (f.first == nil) == (f.beside == nil) || len(drawnChildren(t, f.hs, f.ids["p"])) != 2 {
					t.Fatalf("x under p = %v, y under p = %v; p holds %v, want exactly one to land", f.first, f.beside, drawnChildren(t, f.hs, f.ids["p"]))
				}
			},
		},
		{
			name:   "two moves of one figaro and their counts",
			tree:   func(f *fleetRace) { f.top("p", "q", "x") },
			point:  "landed",
			first:  func(f *fleetRace) error { return f.place("x", "p") },
			beside: func(f *fleetRace) error { return f.place("x", "q") },
			want: func(t *testing.T, f *fleetRace) {
				a := f.hs.h.angelus
				if f.first != nil || f.beside != nil || f.drawn("x") != f.ids["q"] || a.liveChildCount(f.ids["p"]) != 0 || a.liveChildCount(f.ids["q"]) != 1 {
					t.Fatalf("x under p = %v, then q = %v; drawn under %q, p counts %d, q %d", f.first, f.beside, f.drawn("x"), a.liveChildCount(f.ids["p"]), a.liveChildCount(f.ids["q"]))
				}
			},
		},
		{
			name: "a move out of a figaro that is killed",
			tree: func(f *fleetRace) {
				f.top("p", "q")
				f.fork("p", "x")
			},
			point:  "write",
			first:  func(f *fleetRace) error { return f.place("x", "q") },
			beside: func(f *fleetRace) error { return f.reap("p") },
			want: func(t *testing.T, f *fleetRace) {
				if f.reapedWith("p") == "" && f.beside == nil {
					t.Fatal("the kill said yes and p is not killed")
				}
				if f.drawn("x") == f.ids["q"] && f.reapedWith("x") != "" && f.first == nil && f.beside == nil && f.reapedWith("x") != f.ids["p"] {
					t.Fatalf("x stands under q, killed with %q", f.reapedWith("x"))
				}
			},
		},
		{
			name: "a kill of a figaro and of the one above it",
			tree: func(f *fleetRace) {
				f.top("p")
				f.fork("p", "c")
				f.fork("c", "below")
			},
			point:  "judged",
			first:  func(f *fleetRace) error { return f.reap("c") },
			beside: func(f *fleetRace) error { return f.reap("p") },
			want: func(t *testing.T, f *fleetRace) {
				if f.first != nil || f.beside != nil {
					t.Fatalf("the kill of c = %v, of p = %v; want both to land", f.first, f.beside)
				}
				for name := range f.ids {
					if f.reapedWith(name) != f.ids["p"] {
						t.Fatalf("%s is killed with %q, want p", name, f.reapedWith(name))
					}
				}
			},
		},
		{
			name: "two successors for one seat",
			tree: func(f *fleetRace) {
				f.top("top")
				f.fork("top", "pred")
				f.fork("pred", "kid")
				f.fork("pred", "s1")
				f.fork("pred", "s2")
				setMaxChildren(f.t, f.be, f.ids["pred"], 7)
			},
			point:  "landed",
			first:  func(f *fleetRace) error { return f.seat("s1", "pred") },
			beside: func(f *fleetRace) error { return f.seat("s2", "pred") },
			want: func(t *testing.T, f *fleetRace) {
				if f.first != nil || f.beside != nil || f.drawn("s1") != f.ids["top"] || f.drawn("s2") != f.ids["s1"] || f.drawn("pred") != f.ids["s2"] {
					t.Fatalf("s1 = %v, s2 = %v; s1 under %q, s2 under %q, pred under %q", f.first, f.beside, f.drawn("s1"), f.drawn("s2"), f.drawn("pred"))
				}
				if max, _, _ := f.hs.h.angelus.fanoutLimit(f.ids["s1"]); max != 7 {
					t.Fatalf("the limit of the seat did not go to the first successor, who holds %d", max)
				}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newFleetRace(t)
			row.tree(f)
			meet := hierarchytest.Meet(func() { f.beside = row.beside(f) })
			f.at = func(point, _ string) {
				if point == row.point {
					meet.Now()
				}
			}
			f.first = row.first(f)
			if !meet.Begun() {
				t.Fatalf("the first call never reached %q: %v", row.point, f.first)
			}
			meet.Wait()
			row.want(t, f)
			f.requireCounted()
		})
	}
}

// Forks, moves, kills of both kinds, restores and seats at once, on one fleet.
// Afterwards nobody stands below himself or below one who is gone, no edge
// names one who is gone, and the counts are the tree's.
func TestManyFleetChangesAtOnce(t *testing.T) {
	rounds := 40
	if n, err := strconv.Atoi(os.Getenv("TREE_STORM_ROUNDS")); err == nil {
		rounds = n
	}
	hs, be, outfit := fanoutHandlers(t)
	a := hs.h.angelus
	call := func(method string, req any) (any, error) {
		raw, _ := json.Marshal(req)
		return hs.Map[method](inProcess(context.Background()), raw)
	}
	var mu sync.Mutex
	var fleet []string
	add := func(id string) { mu.Lock(); fleet = append(fleet, id); mu.Unlock() }
	pick := func(r *rand.Rand) string { mu.Lock(); defer mu.Unlock(); return fleet[r.IntN(len(fleet))] }
	for range 12 {
		id, err := be.CreateConversation(outfit)
		if err != nil {
			t.Fatal(err)
		}
		add(id)
	}
	var landed [8]atomic.Int64
	var storm sync.WaitGroup
	for w := range 8 {
		storm.Add(1)
		go func() {
			defer storm.Done()
			r := rand.New(rand.NewPCG(uint64(w), 20261230))
			for range rounds {
				var err error
				kind := r.IntN(10)
				switch kind {
				case 0, 1, 2:
					var out any
					if out, err = call(rpc.MethodFork, rpc.ForkRequest{FigaroID: pick(r)}); err == nil {
						add(out.(rpc.ForkResponse).Alternative)
					}
					kind = 0
				case 3, 4, 5:
					_, err = call(rpc.MethodPlace, rpc.PlaceRequest{FigaroID: pick(r), Under: pick(r)})
					kind = 1
				case 6:
					_, err = call(rpc.MethodKill, rpc.KillRequest{FigaroID: pick(r), Recursive: r.IntN(2) == 0, GraceMS: time.Hour.Milliseconds()})
					kind = 2
				case 7:
					req := rpc.KillRequest{FigaroID: pick(r), Now: true, KeepChildren: r.IntN(2) == 0}
					_, err = call(rpc.MethodKill, req)
					kind = 3
				case 8:
					_, err = call(rpc.MethodReapedRestore, rpc.ReapedRestoreRequest{FigaroID: pick(r)})
					kind = 4
				case 9:
					_, err = call(rpc.MethodSeat, rpc.SeatRequest{FigaroID: pick(r), Successor: pick(r)})
					kind = 5
				}
				if err == nil {
					landed[kind].Add(1)
				}
			}
		}()
	}
	storm.Wait()
	t.Logf("landed: %d forks, %d moves, %d kills, %d kills at once, %d restores, %d seats", landed[0].Load(), landed[1].Load(), landed[2].Load(), landed[3].Load(), landed[4].Load(), landed[5].Load())
	h := a.topology()
	here := func(id string) bool {
		_, ok := be.Node(id)
		return ok && !be.Buried(id)
	}
	for _, id := range be.ConversationIDs() {
		if !here(id) {
			continue
		}
		seen := map[string]bool{}
		for at := id; at != "" && at != "null"; at, _ = h.Drawn(at) {
			if seen[at] {
				t.Fatalf("%s stands below itself, at %s", id, at)
			}
			seen[at] = true
			if !here(at) {
				t.Fatalf("%s lives below %s, who is gone", id, at)
			}
		}
	}
	for child, up := range be.HierarchyEngine().Overrides() {
		if _, ok := be.Node(child); !ok {
			t.Errorf("an edge of %s stays, who is gone", child)
		}
		if _, ok := be.Node(up); !ok {
			t.Errorf("%s has an edge to %s, who is gone", child, up)
		}
	}
	if d := a.fanoutDrift(); len(d) != 0 {
		for _, x := range d {
			t.Logf("%s\n  counted: %s\n  is:      %s", x.ID, x.Cached, x.Tree)
		}
		t.Fatalf("the counts of %d are not the tree's", len(d))
	}
}
