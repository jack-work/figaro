package store

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jack-work/figaro/figwal/xwal"
)

// A birth takes no lock, so a fork can come at any moment of a delete. Before
// the bar it is born, and the delete, decided without it, refuses with nothing
// sealed. After the bar it is refused and says why. Either way no living
// figaro is left sealed and no fork that was answered is lost. The two late
// moments ask the store under the backend: the backend refuses a fork of a
// sealed figaro by itself, and a birth past that look meets the bar alone.
func TestAForkAtAnyMomentOfADeleteIsBornWholeOrRefused(t *testing.T) {
	moments := []struct {
		name string
		born bool
	}{
		{name: "before the going marks", born: true},
		{name: "after the going marks, before the bar", born: true},
		{name: "published before the bar, its records not yet written", born: true},
		{name: "after the seals"},
		{name: "after the set is compared for the last time, before the unlink"},
	}
	shapes := []struct {
		name  string
		child bool
		from  int
		study bool
	}{
		{name: "of a figaro alone"},
		{name: "of the root of a tree", child: true},
		{name: "of a child in a tree", child: true, from: 1},
		{name: "of a studied figaro", study: true},
	}
	for m, moment := range moments {
		for _, shape := range shapes {
			if shape.study && m == 4 {
				continue
			}
			t.Run(moment.name+", "+shape.name, func(t *testing.T) {
				b := moveBackend(t)
				ws := newWatchers(t, b, 2)
				root, other := ws[0], ws[1]
				at := talk(t, b, root, 1, "alpha")
				ids := []string{root}
				if shape.child {
					c, _, err := b.ForkWith(root, at, birth("child"))
					if err != nil {
						t.Fatal(err)
					}
					ids = append(ids, c)
				}
				if shape.study {
					if _, err := b.StudyForm(other, root, nil); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := b.StudyForm(root, other, nil); err != nil {
					t.Fatal(err)
				}
				decidedOn := slices.Clone(ids)

				late, asked, answered := "", false, make(chan struct{})
				var forkErr error
				fork := func() {
					if asked {
						return
					}
					asked = true
					defer close(answered)
					if m >= 3 {
						late, _, _, forkErr = b.store.ForkWith(ids[shape.from], 0, birth("late"))
						return
					}
					late, _, forkErr = b.ForkWith(ids[shape.from], 0, birth("late"))
				}
				written := make(chan struct{})
				b.removeStage = func(_, stage string) {
					switch {
					case m == 1 && stage == "marked", m == 3 && stage == "decided":
						fork()
					case m == 2 && stage == "marked":
						published := make(chan struct{})
						b.store.testBorn = func(string) { close(published); <-written }
						go fork()
						<-published
					}
				}
				if m == 4 {
					b.entryRemoving = func(source, studier string) {
						if source == other && bare(studier) == bare(root) {
							fork()
						}
					}
				}
				if m == 0 {
					fork()
				}
				err := b.HierarchyEngine().Remove(root, shape.child, decidedOn, nil, 0)
				close(written)
				<-answered
				b.removeStage, b.entryRemoving, b.store.testBorn = nil, nil, nil

				if moment.born {
					if forkErr != nil {
						t.Fatalf("the fork: %v, want it born", forkErr)
					}
					if err == nil {
						t.Fatal("the delete took a set it was not decided on")
					}
				} else {
					if want := ids[shape.from] + " is being deleted"; !errors.Is(forkErr, xwal.ErrBeingDeleted) || !strings.Contains(forkErr.Error(), want) {
						t.Fatalf("the fork: %v, want %q", forkErr, want)
					}
					if err != nil {
						t.Fatalf("the delete: %v", err)
					}
				}
				for _, id := range ids {
					_, here := b.store.trunks.Kind(id)
					if want := moment.born || shape.study; here != want || b.IsHusk(id) != (shape.study && !moment.born) {
						t.Fatalf("%s is here %v, a husk %v", id, here, b.IsHusk(id))
					}
				}
				living := []string{other}
				if moment.born {
					living = append(living, late)
					living = append(living, ids...)
				}
				requireOnlyTheseLive(t, b, living)
				if _, _, err := b.ForkWith(other, 0, birth("after")); err != nil {
					t.Fatalf("a fork after the delete: %v", err)
				}
			})
		}
	}
}

func requireOnlyTheseLive(t *testing.T, b *XwalBackend, living []string) {
	t.Helper()
	var here []string
	for _, n := range b.store.Conversations() {
		if !b.IsHusk(n.ID) {
			here = append(here, n.ID)
		}
	}
	if !sameIDs(here, living) {
		t.Fatalf("%v live, want %v", here, living)
	}
	for _, id := range living {
		if _, err := b.ApplyForm(id, setPatch(map[string]string{"written": "after"})); err != nil {
			t.Fatalf("%s lives and takes no write: %v", id, err)
		}
	}
}

// The bar goes on every way out of a delete.
func TestABarredFigaroForksAgainAfterADeleteThatDidNotHappen(t *testing.T) {
	for _, how := range []string{"refused on its set", "panicked"} {
		t.Run(how, func(t *testing.T) {
			b := moveBackend(t)
			root := newWatchers(t, b, 1)[0]
			talk(t, b, root, 1, "alpha")
			expect := []string{root}
			switch how {
			case "refused on its set":
				expect = append(expect, "somebody-else")
			case "panicked":
				b.removeStage = func(_, stage string) {
					if stage == "decided" {
						panic("cut")
					}
				}
			}
			err := func() (err error) {
				defer func() {
					if r := recover(); r != nil {
						err = fmt.Errorf("panic: %v", r)
					}
				}()
				return b.HierarchyEngine().Remove(root, false, expect, nil, 0)
			}()
			if err == nil {
				t.Fatal("the delete went through")
			}
			if _, err := b.store.trunks.ForkTail(root); err != nil {
				t.Fatalf("a fork after a delete that %s (%v): %v", how, err, err)
			}
		})
	}
}
