package tree

import "testing"

// A sweep far over the limit frees what run by run would: the coldest, no
// more than the excess needs.
func TestASweepFarOverTheLimitFreesTheExcessAndNoMore(t *testing.T) {
	bud := NewBudget(0)
	c := buildCache(t, bud, 64)
	full, _, _ := bud.Stats()
	runs := int64(len(c.runs("p")))
	bud.SetLimit(full - full/4)
	bud.pressure.Store(true)
	_, freed := bud.Sweep()
	if now, limit, _ := bud.Stats(); now > limit || freed > full/4+2*full/runs {
		t.Fatalf("resident %d against %d, freed %d for an excess of %d", now, limit, freed, full/4)
	}
}

// One read stamps a whole range with one epoch: runs that share the boundary's
// go one by one, never all at once.
func TestASweepKeepsRunsThatShareOneEpoch(t *testing.T) {
	bud := NewBudget(0)
	c := buildCache(t, bud, 32)
	if _, err := c.Range([]Ref{{Node: "p"}}, 0, uint64(32*runChunk)); err != nil {
		t.Fatal(err)
	}
	full, _, _ := bud.Stats()
	bud.SetLimit(full / 2)
	bud.pressure.Store(true)
	bud.Sweep()
	if now, limit, _ := bud.Stats(); now > limit || now < limit/2 {
		t.Fatalf("resident %d against limit %d", now, limit)
	}
}

func BenchmarkSweepAQuarter(b *testing.B) {
	for b.Loop() {
		b.StopTimer()
		bud := NewBudget(0)
		buildCache(b, bud, 2000)
		full, _, _ := bud.Stats()
		bud.SetLimit(full - full/4)
		bud.pressure.Store(true)
		b.StartTimer()
		bud.Sweep()
	}
}
