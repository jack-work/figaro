package cli

import (
	"github.com/jack-work/figaro/sdk/aria"
)

const (
	seekForward  = 1
	seekBackward = -1
)

type transcriptPageRequest struct {
	at    aria.Anchor
	limit int
	seek  int
	jump  *transcriptJump
	fill  *aria.Gap
	gen   uint64
}

const (
	transcriptPageSize    = 30
	transcriptMinPageSize = 6
	transcriptPageLimit   = 3
	transcriptTailLimit   = 2 * transcriptPageSize
)

var transcriptWindowRows = 2400

func (t *transcript) heldWindow() (rows, messages int) {
	for k := range t.index.entries {
		e := &t.index.entries[k]
		if e.open {
			continue
		}
		rows += e.height()
		messages++
	}
	return rows, messages
}

func (t *transcript) avgRowsPerMessage() int {
	rows, n := t.heldWindow()
	if n == 0 {
		return 0
	}
	if avg := rows / n; avg > 0 {
		return avg
	}
	return 1
}

func pageRowBudget() int { return transcriptWindowRows / transcriptPageLimit }

func (t *transcript) pageMessages() int {
	avg := t.avgRowsPerMessage()
	if avg <= 0 {
		return transcriptPageSize
	}
	n := pageRowBudget() / avg
	if n > transcriptPageSize {
		n = transcriptPageSize
	}
	if n < transcriptMinPageSize {
		n = transcriptMinPageSize
	}
	return n
}

func (t *transcript) tailKeep() int {
	if t.tailWant > 0 {
		return t.tailWant
	}
	return transcriptMinPageSize
}

const transcriptPrefetchScreens = 2

func (t *transcript) wantOlder() bool { return t.wantOlderAt(t.offset) }

func (t *transcript) wantOlderAt(offset int) bool {
	if t.search != nil {
		return true
	}
	return offset < transcriptPrefetchScreens*t.h
}

func (t *transcript) restingOffset() int {
	if !t.follow {
		return t.offset
	}
	_, maxOff := t.layoutNow()
	return maxOff
}

func (t *transcript) atAriaFloor() bool {
	if t.client.Count() == 0 {
		return !t.client.MoreBefore()
	}
	if t.from.Turn <= 1 && t.from.Node == 0 {
		return true
	}
	if t.holdsBelowFloor() {
		return false
	}
	return !t.client.MoreBefore()
}

func (t *transcript) holdsBelowFloor() bool {
	_, held := t.client.Before(t.from, 1)
	return held > 0
}

func (t *transcript) growWindow(n int) []aria.Message {
	if n <= 0 {
		return nil
	}
	floor, held := t.client.Before(t.from, n)
	if held == 0 {
		return nil
	}
	gained := make([]aria.Message, 0, held)
	t.client.ForEachIn(floor, t.from.Prev(), func(m aria.Message) bool {
		gained = append(gained, m)
		return true
	})
	t.lowerFloor(floor)
	return gained
}

func (t *transcript) lowerFloor(a aria.Anchor) {
	if !a.Less(t.from) {
		return
	}
	t.from = a
	t.invalidateWindow()
}

func (t *transcript) reachedFloor() {
	t.wantTop, t.owed = false, 0
	t.finishSearch(false)
	t.jumpAdvance()
	t.render()
}

func (t *transcript) pageCursor() (transcriptPageRequest, bool) {
	req, ok := t.nextPage()
	req.gen = t.subjectGen
	return req, ok
}

func (t *transcript) pageIsStale(req transcriptPageRequest) bool { return req.gen != t.subjectGen }

func (t *transcript) nextPage() (transcriptPageRequest, bool) {
	if !t.active {
		return transcriptPageRequest{}, false
	}
	if t.jump != nil {
		if at, dir, ok := t.jumpSeek(); ok {
			return transcriptPageRequest{at: at, seek: dir, jump: t.jump}, true
		}
		return transcriptPageRequest{}, false
	}
	for t.wantOlder() {
		anchor, within := t.viewportAnchor()
		before := t.from
		gained := t.growWindow(t.pageMessages())
		if len(gained) == 0 {
			break
		}
		t.absorbOlder(gained, anchor, within)
		if !t.from.Less(before) {
			break
		}
	}
	if gap := t.gapNear(); gap != nil {
		hole := *gap
		return transcriptPageRequest{fill: &hole}, true
	}
	if !t.wantOlder() || t.holdsBelowFloor() {
		return transcriptPageRequest{}, false
	}
	if t.atAriaFloor() {
		t.reachedFloor()
		return transcriptPageRequest{}, false
	}
	return transcriptPageRequest{at: t.from, limit: t.pageMessages()}, true
}

func (t *transcript) absorbOlder(gained []aria.Message, anchor sliceKey, within int) {
	if t.search != nil {
		if t.findPage(t.search.query, gained) {
			t.search = nil
			t.stepAgain()
		}
		return
	}
	t.buildIndex()
	if t.wantTop {
		t.offset = 0
		if t.atAriaFloor() {
			t.wantTop = false
		}
	} else {
		t.restoreViewportAnchor(anchor, within)
		t.payOwedScroll()
	}
	t.jumpAdvance()
}

func (t *transcript) applyPage(req transcriptPageRequest, page aria.Page) {
	if !t.active || t.pageIsStale(req) {
		return
	}
	anchor, within := sliceKey(0), 0
	if t.search == nil {
		anchor, within = t.viewportAnchor()
	}
	if req.seek != 0 {
		t.applySeek(req, page)
		return
	}
	t.client.SetMoreBefore(page.More.Before)
	msgs := t.client.Apply(page, aria.Quiet)
	if len(msgs) == 0 {
		t.client.SetMoreBefore(false)
		t.reachedFloor()
		return
	}
	before := t.from
	t.lowerFloor(anchorOf(msgs[0]))
	if t.from == before {
		t.client.SetMoreBefore(false)
		t.reachedFloor()
		return
	}
	t.absorbOlder(msgs, anchor, within)
	if t.search != nil {
		return
	}
	t.render()
}

func (t *transcript) applySeek(req transcriptPageRequest, page aria.Page) {
	if t.pageIsStale(req) {
		return
	}
	if req.jump != nil && req.jump.target.typed {
		if req.jump != t.jump {
			return
		}
		if !t.typedInPage(page) {
			t.render()
			return
		}
	}
	t.client.Apply(page, aria.Quiet)
	t.invalidateWindow()
	if t.jump == nil || req.jump != t.jump {
		return
	}
	if len(page.Parts) == 0 {
		if t.jump.target.start {
			t.client.SetMoreBefore(false)
			t.settle()
			t.jumpAdvance()
			if t.jump == nil {
				t.render()
				return
			}
		}
		t.abandonJump(t.jump.target.missing())
		t.render()
		return
	}
	from, _ := page.Span()
	if !page.More.Before && !t.from.Less(from) {
		t.client.SetMoreBefore(false)
	}
	t.lowerFloor(from)
	j := t.jump
	if j.target.travel != 0 || j.target.start {
		part := page.Parts[0]
		if j.target.travel < 0 {
			part = page.Parts[len(page.Parts)-1]
		}
		if j.target.travel > 0 && int(part.ID) <= j.target.turn ||
			j.target.travel < 0 && int(part.ID) >= j.target.turn {
			t.abandonJump(j.target.missing())
			t.render()
			return
		}
		j.target = jumpTarget{turn: int(part.ID)}
		j.asked = nil
	}
	t.settle()
	t.jumpAdvance()
	if t.jump != nil && t.jump.asked != nil {
		t.abandonJump(t.jump.target.missing())
	}
	t.render()
}

func anchorOf(m aria.Message) aria.Anchor {
	return aria.Anchor{Turn: uint64(m.Turn), Node: m.From}
}

func pageMessages(p aria.Page) []aria.Message {
	return aria.NewClient().Apply(p, aria.Quiet)
}

type sliceKey int64

const sliceKeyFromBits = 20

func keyOf(m aria.Message) sliceKey { return sliceKeyOf(m.Turn, m.From) }

func sliceKeyOf(turn int, from uint64) sliceKey {
	return sliceKey(int64(turn)<<sliceKeyFromBits | int64(from))
}

func (k sliceKey) turn() int { return int(k >> sliceKeyFromBits) }

func (k sliceKey) from() uint64 { return uint64(k) & (1<<sliceKeyFromBits - 1) }

func (t *transcript) resetToTail() {
	t.wantTop = false
	keep := t.tailKeep()
	n := t.client.Count()
	if keep > n {
		keep = n
	}
	from, held := t.client.TailFrom(keep)
	if !held {
		if open := t.openMessage(); open != nil {
			from = anchorOf(*open)
		}
	}
	if t.from == from {
		return
	}
	t.from = from
	t.invalidateWindow()
	t.tailTuned = false
	t.evictStale()
	t.pruneCaches()
}

var transcriptRetainRows = 4 * transcriptWindowRows

func (t *transcript) retainMessages() int {
	avg := t.avgRowsPerMessage()
	if avg <= 0 {
		return transcriptTailLimit
	}
	n := transcriptRetainRows / avg
	if n < transcriptTailLimit {
		n = transcriptTailLimit
	}
	if max := transcriptPageSize * transcriptPageLimit * 4; n > max {
		n = max
	}
	return n
}

func (t *transcript) evictStale() {
	floor, ok := t.client.TailFrom(t.retainMessages())
	if !ok {
		return
	}
	if t.from.Less(floor) {
		floor = t.from
	}
	t.client.EvictBefore(floor)
}

func (t *transcript) tuneTail() bool {
	if t.tailTuned || !t.follow {
		return false
	}
	_, have := t.heldWindow()
	if have == 0 {
		return false
	}
	budget := pageRowBudget()
	fits, rows := t.tailFit(budget)

	if fits < have {
		t.tailWant = fits
		t.tailTuned = true
		before := t.from
		t.resetToTail()
		t.tailTuned = true
		return t.from != before
	}

	full := rows >= budget || have >= transcriptPageSize
	if full && t.index.total >= t.h {
		t.tailWant = have
		t.tailTuned = true
		return false
	}
	want := have + max(t.pageMessages(), 1)
	before := t.from
	t.tailWant = want
	t.resetToTail()
	if t.from == before {
		t.tailTuned = true
		return false
	}
	return true
}

func (t *transcript) tailFit(budget int) (messages, rows int) {
	for k := len(t.index.entries) - 1; k >= 0; k-- {
		e := &t.index.entries[k]
		if e.open {
			continue
		}
		h := max(e.height(), 1)
		if messages > 0 && rows+h > budget {
			break
		}
		rows += h
		messages++
	}
	return messages, rows
}

func (t *transcript) invalidateWindow() { t.windowRev++ }

func (t *transcript) pruneCaches() {
	keep := t.keepBuf
	if keep == nil {
		keep = make(map[int]bool, transcriptPageSize*transcriptPageLimit)
		t.keepBuf = keep
	} else {
		clear(keep)
	}
	t.client.ForEachIn(aria.Anchor{}, windowEnd, func(m aria.Message) bool {
		keep[m.Turn] = true
		return true
	})
	if open := t.openMessage(); open != nil {
		keep[open.Turn] = true
	}
	for k := range t.rowCache {
		if !keep[k.turn()] {
			delete(t.rowCache, k)
		}
	}
	t.dropWidthStash()
	t.dropPendingWhere(func(turn int) bool { return !keep[turn] })
	for _, state := range []map[nodeRef]bool{t.expanded, t.metaOpen} {
		for ref := range state {
			if !keep[ref.turn] {
				delete(state, ref)
			}
		}
	}
	t.rowRev++
}

func (t *transcript) forEachMessage(fn func(aria.Message)) {
	t.client.ForEachIn(t.from, windowEnd, func(m aria.Message) bool {
		fn(m)
		return true
	})
}

var windowEnd = aria.Anchor{Turn: ^uint64(0), Node: ^uint64(0)}

func (t *transcript) retained() (msgs, rows int) {
	if t.client != nil {
		msgs = t.client.Count()
	}
	for _, c := range t.rowCache {
		rows += len(c.rows)
	}
	return msgs, rows
}

func (t *transcript) settle() {
	t.buildIndex()
	for range 3 {
		if !t.tuneTail() {
			break
		}
		t.buildIndex()
	}
}

func (t *transcript) gapNear() *aria.Gap {
	t.buildIndex()
	body, _ := t.layout(len(t.footLines()))
	lo := t.offset - transcriptPrefetchScreens*t.h
	hi := t.offset + body + transcriptPrefetchScreens*t.h
	for k := range t.index.entries {
		e := &t.index.entries[k]
		if !e.isGap() {
			continue
		}
		if e.start >= lo && e.start <= hi {
			return e.gap
		}
	}
	return nil
}

func (t *transcript) whole() bool {
	for k := range t.index.entries {
		if t.index.entries[k].isGap() {
			return false
		}
	}
	return t.atAriaFloor()
}
