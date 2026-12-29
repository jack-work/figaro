package tree

import (
	"cmp"
	"slices"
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
}

type resident struct{ epoch, bytes int64 }

type owner interface {
	residents([]resident) []resident
	coldest() (int64, bool)
	evictColdest() int64
	evictOlderThan(cutoff int64) (dropped int, freed int64)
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
		if dropped == 1 {
			d, f := b.evictBelowExcess()
			dropped += d
			freed += f
		}
	}
}

func (b *Budget) evictBelowExcess() (dropped int, freed int64) {
	limit := b.limit.Load()
	excess := b.bytes.Load() - limit
	if limit <= 0 || excess <= 0 {
		return 0, 0
	}
	var held []resident
	for _, o := range *b.owners.Load() {
		held = o.residents(held)
	}
	slices.SortFunc(held, func(x, y resident) int { return cmp.Compare(x.epoch, y.epoch) })
	for _, r := range held {
		if excess -= r.bytes; excess <= 0 {
			return b.evictOlderThan(r.epoch)
		}
	}
	return 0, 0
}

func (b *Budget) evictOlderThan(cutoff int64) (dropped int, freed int64) {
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
	return b.evictOlderThan(b.epoch.Add(1) - 1 - keep)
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
