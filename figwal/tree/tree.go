package tree

import (
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

type Ref struct {
	Node string
	Base uint64
}

type Coord struct {
	Node     string
	From, To uint64
}

type Source[U any] func(Coord) ([]U, error)

type Sizer[U any] func(U) int

type Keyer[U any] func(U) uint64

type Budget struct {
	limit atomic.Int64
	bytes atomic.Int64
	epoch atomic.Int64

	pressure atomic.Bool

	ownersMu sync.Mutex
	owners   atomic.Pointer[[]owner]

	evictions atomic.Int64

	// batchMu guards batch, the ranking buffer sweepBatch reuses across beats.
	batchMu sync.Mutex
	batch   []resident
}

type resident struct{ epoch, bytes int64 }

type owner interface {
	coldest() (int64, bool)
	evictColdest() int64
	evictOlderThan(cutoff int64) (dropped int, freed int64)
	// residents calls fn once per run sweepBatch may evict: its recency and size.
	residents(fn func(epoch, bytes int64))
}

func NewBudget(limit int64) *Budget {
	b := &Budget{}
	b.owners.Store(&[]owner{})
	b.limit.Store(limit)
	return b
}

func (b *Budget) SetLimit(limit int64) { b.limit.Store(limit) }

func (b *Budget) Stats() (resident, limit, evictions int64) {
	if b == nil {
		return 0, 0, 0
	}
	return b.bytes.Load(), b.limit.Load(), b.evictions.Load()
}

func (b *Budget) charge(delta int64) {
	if b == nil {
		return
	}
	b.bytes.Add(delta)
	if b.limit.Load() <= 0 {
		return
	}
	if b.bytes.Load() > b.limit.Load() {
		b.pressure.Store(true)
	}
}

func (b *Budget) Sweep() (dropped int, freed int64) {
	if b == nil || !b.pressure.Load() {
		return 0, 0
	}
	dropped, freed = b.sweepBatch()
	for {
		limit := b.limit.Load()
		if limit <= 0 || b.bytes.Load() <= limit {
			b.pressure.Store(false)
			return dropped, freed
		}
		var victim owner
		var coldestEpoch int64
		for _, o := range *b.owners.Load() {
			if e, ok := o.coldest(); ok && (victim == nil || e < coldestEpoch) {
				victim, coldestEpoch = o, e
			}
		}
		if victim == nil {
			b.pressure.Store(false)
			return dropped, freed
		}
		n := victim.evictColdest()
		if n <= 0 {
			return dropped, freed
		}
		b.bytes.Add(-n)
		b.evictions.Add(1)
		dropped++
		freed += n
	}
}

// sweepBatch brings the budget back under its limit in one pass: rank every
// resident run by recency once, find the run whose colder runs cover the
// excess, and drop every run strictly colder than it with one evictOlderThan
// per owner. Evicting run by run rescans every owner per victim and holds each
// owner's lock for a full scan per victim, which on a large cache was most of
// the daemon's CPU. Runs that share the boundary's epoch (one read stamps a
// whole range at once) are left to the run-by-run loop in Sweep, so a batch
// never frees more than the run-by-run order would.
func (b *Budget) sweepBatch() (dropped int, freed int64) {
	limit := b.limit.Load()
	excess := b.bytes.Load() - limit
	if limit <= 0 || excess <= 0 || !b.batchMu.TryLock() {
		return 0, 0
	}
	defer b.batchMu.Unlock()
	rs := b.batch[:0]
	owners := *b.owners.Load()
	for _, o := range owners {
		o.residents(func(epoch, bytes int64) { rs = append(rs, resident{epoch, bytes}) })
	}
	b.batch = rs[:0]
	if len(rs) < 2 {
		return 0, 0
	}
	// One victim covers it: the run-by-run loop is the cheaper path.
	lo := 0
	for i := range rs {
		if rs[i].epoch < rs[lo].epoch {
			lo = i
		}
	}
	if rs[lo].bytes >= excess {
		return 0, 0
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i].epoch < rs[j].epoch })
	cutoff := rs[len(rs)-1].epoch + 1
	var acc int64
	for _, r := range rs {
		acc += r.bytes
		if acc >= excess {
			cutoff = r.epoch
			break
		}
	}
	if cutoff <= rs[0].epoch {
		return 0, 0
	}
	// A run pinned at ranking and unpinned before this pass may go too: a small overshoot in a race, never a loss.
	for _, o := range owners {
		d, f := o.evictOlderThan(cutoff)
		if d == 0 {
			continue
		}
		b.bytes.Add(-f)
		b.evictions.Add(int64(d))
		dropped += d
		freed += f
	}
	return dropped, freed
}

func (b *Budget) Settle(within time.Duration) bool {
	if b == nil {
		return true
	}
	deadline := time.Now().Add(within)
	for {
		b.Sweep()
		if limit := b.limit.Load(); limit <= 0 || b.bytes.Load() <= limit {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(time.Millisecond)
	}
}

func (b *Budget) EpochNow() int64 {
	if b == nil {
		return 0
	}
	return b.epoch.Load()
}

func (b *Budget) TrimIdle(keep int64) (dropped int, freed int64) {
	if b == nil {
		return 0, 0
	}
	cutoff := b.epoch.Add(1) - 1 - keep
	for _, o := range *b.owners.Load() {
		d, f := o.evictOlderThan(cutoff)
		if d == 0 {
			continue
		}
		b.bytes.Add(-f)
		b.evictions.Add(int64(d))
		dropped += d
		freed += f
	}
	return dropped, freed
}

func (b *Budget) adopt(o owner) {
	if b == nil {
		return
	}
	b.ownersMu.Lock()
	cur := *b.owners.Load()
	next := make([]owner, len(cur), len(cur)+1)
	copy(next, cur)
	next = append(next, o)
	b.owners.Store(&next)
	b.ownersMu.Unlock()
}

func (b *Budget) disown(o owner) {
	if b == nil {
		return
	}
	b.ownersMu.Lock()
	cur := *b.owners.Load()
	next := make([]owner, 0, len(cur))
	for _, x := range cur {
		if x != o {
			next = append(next, x)
		}
	}
	b.owners.Store(&next)
	b.ownersMu.Unlock()
}
