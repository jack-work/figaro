package aria

import (
	"sort"

	fwtree "github.com/jack-work/figaro/figwal/tree"
)

type Composer func(node string, fromLT, toLT uint64) []Turn

type ComposedCache struct {
	cache   *fwtree.Cache[Turn]
	compose Composer

	lineage func(node string) []fwtree.Ref
}

func NewComposedCache(budget *fwtree.Budget, compose Composer, lineage func(node string) []fwtree.Ref) *ComposedCache {
	cc := &ComposedCache{compose: compose, lineage: lineage}
	cc.cache = fwtree.New[Turn](cc.fetch, budget, turnBytes, coordOf)
	return cc
}

func (cc *ComposedCache) Budget() *fwtree.Budget {
	if cc == nil {
		return nil
	}
	return cc.cache.Budget()
}

func (cc *ComposedCache) Recomposes() int64 {
	if cc == nil {
		return 0
	}
	return cc.cache.Recomposes()
}

func (cc *ComposedCache) fetch(co fwtree.Coord) ([]Turn, error) {
	if cc.compose == nil {
		return nil, nil
	}
	got := cc.compose(co.Node, co.From+1, co.To)
	out := got[:0]
	for _, t := range got {
		if k := coordOf(t); k > co.From && k <= co.To {
			out = append(out, t)
		}
	}
	return out, nil
}

func coordOf(t Turn) uint64 {
	if len(t.LTs) > 0 && t.LTs[0] != 0 {
		return t.LTs[0]
	}
	return phantomCoord(t.ID)
}

const phantomBase = uint64(1) << 63

func phantomCoord(id uint64) uint64 { return phantomBase | id }

const DefaultUIWindowMB = 16

type TurnCache struct {
	keys []turnKey
	tail *Turn

	node   string
	shared *ComposedCache
	cache  *fwtree.Cache[Turn]
}

type turnKey struct {
	id      uint64
	lo, hi  uint64
	at      int64
	sealed  bool
	phantom bool
	bytes   int
}

func (k turnKey) coord() uint64 {
	if k.phantom {
		return phantomCoord(k.id)
	}
	return k.lo
}

func (k turnKey) lts() []uint64 {
	if k.phantom {
		return nil
	}
	return []uint64{k.lo, k.hi}
}

func keyOf(t Turn, prevHi uint64) turnKey {
	k := turnKey{id: t.ID, at: t.At, sealed: t.Sealed, bytes: turnBytes(t)}
	if len(t.LTs) > 0 && t.LTs[0] != 0 {
		k.lo, k.hi = t.LTs[0], t.LTs[0]
		if len(t.LTs) > 1 && t.LTs[1] > k.hi {
			k.hi = t.LTs[1]
		}
		return k
	}
	k.phantom = true
	k.lo, k.hi = prevHi, prevHi
	return k
}

func (c *TurnCache) prevHi() uint64 {
	if n := len(c.keys); n > 0 {
		return c.keys[n-1].hi
	}
	return 0
}

func NewTurnCache(shared *ComposedCache) *TurnCache {
	c := &TurnCache{node: "local"}
	c.attach(c.node, shared)
	return c
}

func (c *TurnCache) attach(node string, shared *ComposedCache) {
	c.node, c.shared = node, shared
	if shared != nil {
		c.cache = shared.cache
		return
	}
	c.cache = fwtree.New[Turn](nil, nil, turnBytes, coordOf)
}

func (c *TurnCache) bind(node string, shared *ComposedCache) {
	held := c.materialized()
	c.release()
	c.keys, c.tail = nil, nil
	c.attach(node, shared)
	c.seed(held)
}

func (c *TurnCache) Len() int { return len(c.keys) }

func (c *TurnCache) LastID() uint64 {
	if len(c.keys) == 0 {
		return 0
	}
	return c.keys[len(c.keys)-1].id
}

func (c *TurnCache) Tail() *Turn { return c.tail }

func (c *TurnCache) Append(t Turn) {
	c.flushTail()
	c.keys = append(c.keys, keyOf(t, c.prevHi()))
	tc := t
	c.tail = &tc
}

func (c *TurnCache) ReplaceAll(turns []Turn) {
	c.release()
	c.keys, c.tail = nil, nil
	c.attach(c.node, c.shared)
	c.seed(turns)
}

func (c *TurnCache) seed(turns []Turn) {
	if len(turns) == 0 {
		return
	}
	first := len(c.keys)
	for _, t := range turns {
		c.keys = append(c.keys, keyOf(t, c.prevHi()))
	}
	tail := turns[len(turns)-1]
	c.tail = &tail

	base := c.ownBase()
	target := c.cache.RunTargetBytes()
	var batch []Turn
	bytes := 0
	var from uint64
	open := false
	flush := func(to uint64) {
		if len(batch) == 0 {
			return
		}
		c.put(base, from, to, batch)
		batch, bytes, from, open = nil, 0, to, false
	}
	for i, t := range turns[:len(turns)-1] {
		k := coordOf(t)
		if k >= phantomBase {
			c.putPinned(t)
			continue
		}
		if !open {
			if from == 0 {
				from = k - 1
			}
			open = true
		}
		batch = append(batch, t)
		bytes += c.keys[first+i].bytes
		if bytes >= target {
			flush(k)
		}
	}
	if len(batch) > 0 {
		flush(coordOf(batch[len(batch)-1]))
	}
}

func (c *TurnCache) put(base, from, to uint64, turns []Turn) {
	for len(turns) > 0 && coordOf(turns[0]) < base {
		turns = turns[1:]
		if len(turns) > 0 {
			from = coordOf(turns[0]) - 1
		}
	}
	if len(turns) == 0 {
		return
	}
	c.cache.Put(fwtree.Coord{Node: c.node, From: from, To: to}, turns, false)
}

func (c *TurnCache) putPinned(t Turn) {
	k := phantomCoord(t.ID)
	c.cache.Put(fwtree.Coord{Node: c.node, From: k - 1, To: k}, []Turn{t}, true)
}

func (c *TurnCache) flushTail() {
	if c.tail == nil {
		return
	}
	t := *c.tail
	c.tail = nil
	i := len(c.keys) - 1
	if i < 0 {
		return
	}
	prev := uint64(0)
	if i > 0 {
		prev = c.keys[i-1].hi
	}
	c.keys[i] = keyOf(t, prev)
	if c.keys[i].phantom {
		c.putPinned(t)
		return
	}
	c.put(c.ownBase(), c.keys[i].lo-1, c.keys[i].lo, []Turn{t})
}

func (c *TurnCache) Slice(lo, hi int) []Turn {
	if lo < 0 {
		lo = 0
	}
	if hi > len(c.keys)-1 {
		hi = len(c.keys) - 1
	}
	if lo > hi {
		return nil
	}
	last := len(c.keys) - 1
	top := hi
	if c.tail != nil && top == last {
		top--
	}
	got := c.rangeTurns(lo, top)
	out := make([]Turn, 0, hi-lo+1)
	for i := lo; i <= hi; i++ {
		if c.tail != nil && i == last {
			out = append(out, *c.tail)
			continue
		}
		if t := got[i-lo]; t.ID != 0 {
			out = append(out, t)
			continue
		}
		k := c.keys[i]
		out = append(out, Turn{ID: k.id, At: k.at, Sealed: k.sealed, LTs: k.lts()})
	}
	return out
}

func (c *TurnCache) rangeTurns(lo, hi int) []Turn {
	if hi < lo {
		return nil
	}
	out := make([]Turn, hi-lo+1)
	first, last := -1, -1
	for i := lo; i <= hi; i++ {
		if c.keys[i].phantom {
			continue
		}
		if first < 0 {
			first = i
		}
		last = i
	}
	if first >= 0 {
		got, _ := c.cache.Range(c.lineage(), c.keys[first].coord()-1, c.keys[last].coord())
		j := 0
		for i := first; i <= last; i++ {
			if c.keys[i].phantom {
				continue
			}
			co := c.keys[i].coord()
			for j < len(got) && coordOf(got[j]) < co {
				j++
			}
			if j < len(got) && coordOf(got[j]) == co {
				out[i-lo] = got[j]
				out[i-lo].ID = c.keys[i].id
				j++
			}
		}
	}
	for i := lo; i <= hi; i++ {
		if !c.keys[i].phantom {
			continue
		}
		if t, ok := c.cache.At(c.node, c.keys[i].coord()); ok {
			out[i-lo] = t
			out[i-lo].ID = c.keys[i].id
		}
	}
	return out
}

func (c *TurnCache) lineage() []fwtree.Ref {
	if c.shared == nil || c.shared.lineage == nil {
		return []fwtree.Ref{{Node: c.node}}
	}
	refs := c.shared.lineage(c.node)
	if len(refs) == 0 {
		return []fwtree.Ref{{Node: c.node}}
	}
	out := make([]fwtree.Ref, len(refs))
	copy(out, refs)
	for i := range out {
		out[i].Base = c.snapBase(out[i].Base)
	}
	return out
}

func (c *TurnCache) snapBase(base uint64) uint64 {
	if base == 0 || len(c.keys) == 0 {
		return base
	}
	i := sort.Search(len(c.keys), func(i int) bool { return c.keys[i].hi >= base })
	if i == len(c.keys) || c.keys[i].phantom {
		return base
	}
	if k := c.keys[i]; k.lo < base && base <= k.hi {
		return k.lo
	}
	return base
}

func (c *TurnCache) ownBase() uint64 {
	refs := c.lineage()
	if len(refs) < 2 {
		return 0
	}
	return refs[len(refs)-1].Base
}

func (c *TurnCache) materialized() []Turn {
	if len(c.keys) == 0 {
		return nil
	}
	return c.Slice(0, len(c.keys)-1)
}

func (c *TurnCache) IndexOf(id uint64) (int, bool) {
	lo, hi := 0, len(c.keys)-1
	for lo <= hi {
		mid := (lo + hi) / 2
		switch {
		case c.keys[mid].id == id:
			return mid, true
		case c.keys[mid].id < id:
			lo = mid + 1
		default:
			hi = mid - 1
		}
	}
	return 0, false
}

func (c *TurnCache) FloorIndex(floor Anchor) int {
	return sort.Search(len(c.keys), func(i int) bool { return c.keys[i].id >= floor.Turn })
}

func (c *TurnCache) ChunkFor(at Anchor, dir Direction, budget int) (lo, hi int) {
	n := len(c.keys)
	if n == 0 {
		return 0, -1
	}
	start := n - 1
	if !at.Zero() {
		if i, ok := c.IndexOf(at.Turn); ok {
			start = i
		} else if at.Turn < c.keys[0].id {
			start = 0
		}
	} else if dir == Forward {
		start = 0
	}
	lo, hi = start, start
	remaining := budget
	if dir == Forward {
		for hi+1 < n && remaining > 0 {
			hi++
			remaining -= c.keys[hi].bytes
		}
	} else {
		for lo > 0 && remaining > 0 {
			lo--
			remaining -= c.keys[lo].bytes
		}
	}
	if lo > 0 {
		lo--
	}
	if hi+1 < n {
		hi++
	}
	return lo, hi
}

func (c *TurnCache) Recomposes() int { return int(c.cache.Recomposes()) }

func (c *TurnCache) TailMutated() {
	i := len(c.keys) - 1
	if i < 0 || c.tail == nil {
		return
	}
	prev := uint64(0)
	if i > 0 {
		prev = c.keys[i-1].hi
	}
	c.keys[i] = keyOf(*c.tail, prev)
}

func (c *TurnCache) Release() { c.release() }

func (c *TurnCache) release() {
	if c.shared != nil {
		c.cache.DropNode(c.node)
		return
	}
	if c.cache != nil {
		c.cache.Close()
	}
}

func turnBytes(t Turn) int {
	n := len(t.Inquiry)
	for _, s := range t.InquirySegments {
		n += len(s.Text) + len(s.Sender) + len(s.Name)
	}
	for k, d := range t.FormDeltas {
		n += len(k) + len(d.Value) + len(d.Form)
	}
	for _, nd := range t.Nodes {
		n += nodeSize(nd)
		for k, d := range nd.FormDeltas {
			n += len(k) + len(d.Value) + len(d.Form)
		}
	}
	return n
}

func (c *TurnCache) prefixBelow(base uint64) (keys []turnKey, pinned []Turn, from uint64, ok bool) {
	n := sort.Search(len(c.keys), func(i int) bool { return c.keys[i].hi > base })
	if n == 0 || n == len(c.keys) && c.keys[n-1].hi != base {
		return nil, nil, 0, false
	}
	last := c.keys[n-1]
	if last.phantom || last.lo == 0 {
		return nil, nil, 0, false
	}
	keys = append([]turnKey(nil), c.keys[:n-1]...)
	for _, k := range keys {
		if !k.phantom {
			continue
		}
		t, found := c.cache.At(c.node, k.coord())
		if !found {
			return nil, nil, 0, false
		}
		pinned = append(pinned, t)
	}
	return keys, pinned, last.lo, true
}

func (c *TurnCache) adopt(keys []turnKey, pinned []Turn) bool {
	if len(c.keys) > 0 || c.tail != nil {
		return false
	}
	for _, t := range pinned {
		c.putPinned(t)
	}
	c.keys = keys
	return true
}

func (c *TurnCache) reopenTail() (from uint64, ok bool) {
	n := len(c.keys)
	if n == 0 {
		return 0, false
	}
	last := c.keys[n-1]
	if last.phantom || last.lo == 0 {
		return 0, false
	}
	c.keys = c.keys[:n-1]
	c.tail = nil
	return last.lo, true
}

func (c *TurnCache) appendSealed(turns []Turn) {
	c.seed(turns)
}
