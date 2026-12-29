package segment

import (
	"sync"
	"sync/atomic"

	"github.com/jack-work/figaro/figwal/tree"
)

const chunkRecords = 32

type unit struct {
	idx uint64
	b   []byte
}

const sliceHeaderBytes = 24

const defaultCacheBudget = 32 << 20

var (
	payloadBudget = tree.NewBudget(defaultCacheBudget)
	payloadCache  = newPayloadCache()

	loads atomic.Int64

	regMu    sync.Mutex
	registry = map[string]*Segment{}
)

func segmentFor(path string) *Segment {
	regMu.Lock()
	defer regMu.Unlock()
	return registry[path]
}

func newPayloadCache() *tree.Cache[unit] {
	return tree.New[unit](
		func(coord tree.Coord) ([]unit, error) {
			s := segmentFor(coord.Node)
			if s == nil {
				return nil, nil
			}
			loads.Add(1)
			return s.readRange(coord.From, coord.To)
		},
		payloadBudget,
		func(u unit) int { return len(u.b) + sliceHeaderBytes },
		func(u unit) uint64 { return u.idx })
}

func SetCacheBudget(bytes int64) {
	if bytes < 0 {
		return
	}
	payloadBudget.SetLimit(bytes)
	if bytes == 0 {
		payloadBudget.TrimIdle(-1)
	}
}

func CacheBudget() int64 { _, limit, _ := payloadBudget.Stats(); return limit }

func CachedBytes() int64 { resident, _, _ := payloadBudget.Stats(); return resident }

func CacheLoads() int64 { return loads.Load() }

func (s *Segment) cachedPayload(i uint64) ([]byte, bool) {
	if CacheBudget() <= 0 {
		return nil, false
	}
	if u, ok := s.handle().At(i + 1); ok {
		return u.b, true
	}
	s.register()
	lo := (i / chunkRecords) * chunkRecords
	hi := lo + chunkRecords
	if hi > s.count {
		hi = s.count
	}
	if _, err := s.handle().Range(lo, hi); err != nil {
		return nil, false
	}
	if u, ok := s.handle().At(i + 1); ok {
		return u.b, true
	}
	return nil, false
}

func (s *Segment) handle() *tree.Handle[unit] {
	if h := s.h.Load(); h != nil {
		return h
	}
	h := payloadCache.Node(s.path)
	if !s.h.CompareAndSwap(nil, h) {
		return s.h.Load()
	}
	return h
}

func (s *Segment) register() {
	if s.registered.Load() {
		return
	}
	regMu.Lock()
	registry[s.path] = s
	regMu.Unlock()
	s.registered.Store(true)
}

func SweepBudget() (dropped int, freed int64) { return payloadBudget.Sweep() }

func SweepIdle(keep int64) (dropped int, freed int64) {
	if keep < 0 {
		return 0, 0
	}
	return payloadBudget.TrimIdle(keep)
}

func (s *Segment) readRange(from, to uint64) ([]unit, error) {
	if to > s.count {
		to = s.count
	}
	units := make([]unit, 0, to-from)
	for i := from; i < to; i++ {
		off := s.offsets[i]
		nextOff := s.size
		if int(i)+1 < len(s.offsets) {
			nextOff = s.offsets[i+1]
		}
		payload, _, err := s.codec.ReadFrame(s.f, off, nextOff)
		if err != nil {
			return nil, err
		}
		units = append(units, unit{idx: i + 1, b: payload})
	}
	return units, nil
}

func (s *Segment) extendTail(payload []byte) {
	if CacheBudget() <= 0 {
		return
	}
	last := s.count - 1
	if last%chunkRecords == 0 {
		return
	}
	if _, ok := s.handle().At(last); !ok {
		return
	}
	cp := make([]byte, len(payload))
	copy(cp, payload)
	s.handle().Put(last, last+1, []unit{{idx: last + 1, b: cp}}, false)
}

func (s *Segment) DropCache() {
	s.handle().Drop()
	regMu.Lock()
	if registry[s.path] == s {
		delete(registry, s.path)
	}
	regMu.Unlock()
	s.registered.Store(false)
}
