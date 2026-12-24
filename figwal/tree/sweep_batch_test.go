package tree

import "testing"

// The batched sweep frees what the run-by-run order would: the coldest runs,
// no more than the excess needs, and never the hottest.
func TestSweepBatchSheds(t *testing.T) {
	bud := NewBudget(0)
	c := buildCache(t, bud, 64)
	resident, _, _ := bud.Stats()
	runs := len(c.runs("p"))
	bud.SetLimit(resident - resident/4)
	bud.pressure.Store(true)

	dropped, freed := bud.Sweep()

	now, limit, _ := bud.Stats()
	if now > limit {
		t.Fatalf("still over the limit: %d > %d", now, limit)
	}
	if dropped == 0 || dropped >= runs {
		t.Fatalf("dropped %d of %d runs: want some, not all", dropped, runs)
	}
	if freed > resident/4+resident/int64(runs)*2 {
		t.Fatalf("freed %d against an excess of %d: shed far more than needed", freed, resident/4)
	}
}

// One read stamps a whole range with one epoch: a batch must not take every
// run that shares the boundary's epoch (the run-by-run loop finishes it).
func TestSweepBatchSharedEpochKeepsResidents(t *testing.T) {
	bud := NewBudget(0)
	c := buildCache(t, bud, 32)
	if _, err := c.Range([]Ref{{Node: "p"}}, 0, uint64(32*runChunk)); err != nil {
		t.Fatal(err)
	}
	resident, _, _ := bud.Stats()
	bud.SetLimit(resident / 2)
	bud.pressure.Store(true)

	bud.Sweep()

	now, limit, _ := bud.Stats()
	if now > limit || now == 0 {
		t.Fatalf("resident %d against limit %d: want under the limit and not empty", now, limit)
	}
}
