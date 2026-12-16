package modelcat

import (
	"testing"

	"github.com/jack-work/figaro/api/models"
)

type fencePublisher struct {
	generation uint64
	current    bool
	notify     func(uint64, []models.CatalogSource)
}

func (f *fencePublisher) SetCatalogInvalidation(fn func(uint64, []models.CatalogSource)) {
	f.notify = fn
}
func (f *fencePublisher) CatalogAuthority() (uint64, bool) { return f.generation, f.current }

type publisherProvider struct {
	*fakeProvider
	*fencePublisher
}

type fenceStep struct {
	kind       string
	generation uint64
	current    bool
}

func TestThePublisherFenceRefusesAWriteDecidedOnAMovedAuthority(t *testing.T) {
	cases := []struct {
		name           string
		setup          []fenceStep
		op             fenceStep
		between        []fenceStep
		wantCurrent    bool
		wantWithdrawal bool
		wantGeneration uint64
		wantTaken      int
	}{
		{name: "an accept decided before a rotation's withdrawal keeps the withdrawal and is not current",
			op: fenceStep{kind: "accept", generation: 1, current: true}, between: []fenceStep{{kind: "withdraw", generation: 2}},
			wantWithdrawal: true, wantGeneration: 2},
		{name: "a withdrawal decided before a newer accept is dropped",
			op: fenceStep{kind: "withdraw", generation: 2}, between: []fenceStep{{kind: "accept", generation: 3, current: true}},
			wantCurrent: true, wantGeneration: 3},
		{name: "taking a withdrawal decided before another took it takes nothing twice",
			setup: []fenceStep{{kind: "withdraw", generation: 2}},
			op:    fenceStep{kind: "take"}, between: []fenceStep{{kind: "take"}},
			wantGeneration: 2, wantTaken: 1},
		{name: "a withdrawal of an epoch a new bind replaced is dropped",
			op: fenceStep{kind: "withdraw", generation: 1}, between: []fenceStep{{kind: "bind"}}},
		{name: "an accept decided before a newer accept of the same epoch never moves the generation back",
			setup: []fenceStep{{kind: "accept", generation: 1, current: true}},
			op:    fenceStep{kind: "accept", generation: 2, current: true}, between: []fenceStep{{kind: "accept", generation: 3, current: true}},
			wantCurrent: true, wantGeneration: 3},
		{name: "a withdrawal decided while its generation was not current is dropped once it is",
			setup: []fenceStep{{kind: "accept", generation: 1, current: false}},
			op:    fenceStep{kind: "withdraw", generation: 1}, between: []fenceStep{{kind: "accept", generation: 1, current: true}},
			wantCurrent: true, wantGeneration: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := New(Config{})
			c.closed = true
			pub := &fencePublisher{}
			prov := &publisherProvider{fakeProvider: &fakeProvider{}, fencePublisher: pub}
			publisher, epoch := c.bindCatalogPublisher("p", prov)
			notify := pub.notify
			taken := 0
			do := func(s fenceStep) {
				switch s.kind {
				case "bind":
					publisher, epoch = c.bindCatalogPublisher("p", prov)
				case "accept":
					pub.generation, pub.current = s.generation, s.current
					c.acceptCatalogPublisher("p", publisher, epoch)
				case "withdraw":
					notify(s.generation, nil)
				case "take":
					if c.takeWithdrawal("p") != nil {
						taken++
					}
				}
			}
			for _, s := range tc.setup {
				do(s)
			}
			pending := tc.between
			c.beforeAuthority = func() {
				steps := pending
				pending = nil
				for _, s := range steps {
					do(s)
				}
			}
			do(tc.op)
			c.beforeAuthority = nil
			if pending != nil {
				t.Fatal("the operation never reached its write")
			}
			if taken != tc.wantTaken {
				t.Fatalf("withdrawal taken %d times, want %d", taken, tc.wantTaken)
			}
			a := c.publisherState("p")
			if a.current != tc.wantCurrent || (a.withdrawal != nil) != tc.wantWithdrawal || a.generation != tc.wantGeneration {
				t.Fatalf("current %v withdrawal %v generation %d, want %v %v %d", a.current, a.withdrawal != nil, a.generation, tc.wantCurrent, tc.wantWithdrawal, tc.wantGeneration)
			}
		})
	}
}
