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

func TestThePublisherFenceRefusesAWriteDecidedOnAMovedAuthority(t *testing.T) {
	cases := []struct {
		name           string
		op             string
		between        string
		wantCurrent    bool
		wantWithdrawal bool
		wantGeneration uint64
		wantTaken      int
	}{
		{name: "an accept decided before a rotation's withdrawal keeps the withdrawal and is not current",
			op: "accept", between: "withdraw", wantCurrent: false, wantWithdrawal: true, wantGeneration: 2},
		{name: "a withdrawal decided before a newer accept is dropped",
			op: "withdraw", between: "acceptNewer", wantCurrent: true, wantWithdrawal: false, wantGeneration: 3},
		{name: "taking a withdrawal decided before another took it takes nothing twice",
			op: "take", between: "take", wantCurrent: false, wantWithdrawal: false, wantGeneration: 2, wantTaken: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := New(Config{})
			c.closed = true
			pub := &fencePublisher{generation: 1, current: true}
			publisher, epoch := c.bindCatalogPublisher("p", &publisherProvider{fakeProvider: &fakeProvider{}, fencePublisher: pub})
			taken := 0
			do := func(step string) {
				switch step {
				case "accept":
					c.acceptCatalogPublisher("p", publisher, epoch)
				case "acceptNewer":
					pub.generation = 3
					c.acceptCatalogPublisher("p", publisher, epoch)
				case "withdraw":
					pub.notify(2, nil)
				case "take":
					if c.takeWithdrawal("p") != nil {
						taken++
					}
				}
			}
			if tc.op == "take" {
				pub.notify(2, nil)
			}
			pending := tc.between
			c.beforeAuthority = func() {
				if step := pending; step != "" {
					pending = ""
					do(step)
				}
			}
			do(tc.op)
			c.beforeAuthority = nil
			if pending != "" {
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

type publisherProvider struct {
	*fakeProvider
	*fencePublisher
}
