package cli

import (
	"sort"
	"time"

	"github.com/jack-work/figaro/sdk/aria"
)

const (
	otherWidthsKept   = 2
	otherWidthsMaxAge = 5 * time.Minute
	backfillSlice     = 6 * time.Millisecond
	lazyScreens       = 2
)

type widthRows struct {
	w      int
	rows   map[sliceKey]cachedMessage
	sticky map[sliceKey]stickyQuestion
	at     time.Time
}

type pendingRow struct {
	idx   int
	m     aria.Message
	epoch uint64
}

type lazyRows struct {
	on      bool
	pending []pendingRow
	epoch   uint64
	sorted  bool
	sortMid int
}

func (t *transcript) resetLazy() {
	t.lazy = lazyRows{epoch: t.lazy.epoch + 1, pending: t.lazy.pending[:0]}
}

func (t *transcript) dropPendingWhere(drop func(turn int) bool) {
	kept := t.lazy.pending[:0]
	for _, p := range t.lazy.pending {
		if !drop(keyOf(p.m).turn()) {
			kept = append(kept, p)
		}
	}
	t.lazy.pending = kept
	if len(kept) == 0 {
		t.lazy.on = false
	}
}

func (t *transcript) pendingStillHolds(p pendingRow) bool {
	if p.epoch != t.lazy.epoch || p.idx < 0 || p.idx >= len(t.index.entries) {
		return false
	}
	e := &t.index.entries[p.idx]
	return e.pending && e.key == keyOf(p.m)
}

func (t *transcript) clockNow() time.Time {
	if t.now == nil {
		t.now = clk.Now
	}
	return t.now()
}

func (t *transcript) swapWidthCaches() {
	if t.cacheW == t.w {
		return
	}
	now := t.clockNow()
	kept := make([]widthRows, 0, otherWidthsKept)
	if len(t.rowCache) > 0 && t.cacheW > 0 {
		kept = append(kept, widthRows{w: t.cacheW, rows: t.rowCache, sticky: t.stickyCache, at: now})
	}
	var found *widthRows
	for _, o := range t.otherWidths {
		if now.Sub(o.at) > otherWidthsMaxAge {
			continue
		}
		if o.w == t.w {
			found = &o
			continue
		}
		if len(kept) < otherWidthsKept {
			kept = append(kept, o)
		}
	}
	if found != nil {
		t.rowCache, t.stickyCache = found.rows, found.sticky
	} else {
		t.rowCache, t.stickyCache = map[sliceKey]cachedMessage{}, map[sliceKey]stickyQuestion{}
	}
	t.otherWidths = kept
	t.cacheW = t.w
	t.rowRev++
}

func (t *transcript) dropWidthStash() {
	t.otherWidths = nil
}

func (t *transcript) stashedWidths() []int {
	out := make([]int, 0, len(t.otherWidths))
	for _, o := range t.otherWidths {
		out = append(out, o.w)
	}
	return out
}

func (t *transcript) stashedRows() int {
	n := 0
	for _, o := range t.otherWidths {
		for _, c := range o.rows {
			n += len(c.rows)
		}
	}
	return n
}

func (t *transcript) lazyBounds(was map[sliceKey]int, oldW int) (lo, hi int, ok bool) {
	anchor, _ := t.viewportAnchor()
	var keys []sliceKey
	at := -1
	t.client.ForEachSegment(t.from, windowEnd, func(m aria.Message) bool {
		if anchor != 0 && keyOf(m) == anchor {
			at = len(keys)
		}
		keys = append(keys, keyOf(m))
		return true
	}, func(aria.Gap) bool { return true })
	if len(keys) == 0 {
		return 0, 0, false
	}
	if t.follow || anchor == 0 {
		at = len(keys) - 1
	}
	if at < 0 {
		return 0, 0, false
	}
	reach := lazyScreens * t.h
	lo, hi = at, at
	for rows := 0; lo > 0 && rows < reach; lo-- {
		rows += t.estimatedRows(keys[lo-1], was, oldW)
	}
	for rows := 0; hi < len(keys)-1 && rows < reach; hi++ {
		rows += t.estimatedRows(keys[hi+1], was, oldW)
	}
	return lo, hi, true
}

func (t *transcript) estimatedRows(key sliceKey, was map[sliceKey]int, oldW int) int {
	n, ok := was[key]
	if !ok || oldW <= 0 || t.w <= 0 {
		return 3
	}
	return max(1, (n*oldW+t.w-1)/t.w)
}

func (t *transcript) heightsByKey() map[sliceKey]int {
	out := make(map[sliceKey]int, len(t.index.entries))
	for i := range t.index.entries {
		e := &t.index.entries[i]
		if !e.isGap() && !e.open {
			out[e.key] = len(e.rows)
		}
	}
	return out
}

func (t *transcript) rowsPending() int { return len(t.lazy.pending) }

func (t *transcript) completeRows() {
	for t.rowsPending() > 0 {
		t.fillRows(time.Hour)
	}
	t.lazy.on = false
}

func (t *transcript) fillRows(budget time.Duration) (done bool) {
	start := time.Now()
	defer func() { t.keys.filled(time.Since(start)) }()
	if len(t.lazy.pending) == 0 {
		t.lazy.on = false
		return true
	}
	var anchor sliceKey
	var within int
	if !t.follow {
		anchor, within = t.viewportAnchor()
	}
	mid := len(t.index.entries) - 1
	if !t.follow {
		if k := t.index.entryAt(t.offset); k >= 0 {
			mid = k
		}
	}
	dist := func(i int) int {
		if d := i - mid; d < 0 {
			return -d
		} else {
			return d
		}
	}
	if !t.lazy.sorted || t.lazy.sortMid != mid {
		sort.SliceStable(t.lazy.pending, func(a, b int) bool {
			return dist(t.lazy.pending[a].idx) < dist(t.lazy.pending[b].idx)
		})
		t.lazy.sorted, t.lazy.sortMid = true, mid
	}
	deadline := time.Now().Add(budget)
	n := 0
	for n < len(t.lazy.pending) {
		p := t.lazy.pending[n]
		n++
		if !t.pendingStillHolds(p) {
			continue
		}
		rows := t.renderMsgBase(p.m)
		t.rowCache[keyOf(p.m)] = rows
		e := &t.index.entries[p.idx]
		e.rows, e.pending = rows.rows, false
		if time.Now().After(deadline) {
			break
		}
	}
	t.lazy.pending = t.lazy.pending[n:]
	total := 0
	for i := range t.index.entries {
		e := &t.index.entries[i]
		e.start = total
		total += e.height()
	}
	t.index.total = total
	t.rebuildLineLT()
	if !t.follow {
		t.restoreViewportAnchor(anchor, within)
	}
	if len(t.lazy.pending) == 0 {
		t.lazy.on = false
		return true
	}
	return false
}
