package cli

import (
	"strings"
	"unicode/utf8"

	"github.com/jack-work/figaro/api/glyph"
	ldrender "github.com/jack-work/figaro/internal/livelog/render"
	"github.com/jack-work/figaro/internal/term"
	"github.com/jack-work/figaro/sdk/aria"
)

type lineEntry struct {
	turn    int
	key     sliceKey
	start   int
	seam    entrySeam
	open    bool
	rows    []transcriptRow
	pending bool
	gap     *aria.Gap
}

func (e *lineEntry) isGap() bool { return e.gap != nil }

type entrySeam uint8

const (
	seamNone entrySeam = iota
	seamSlice
	seamTurn
)

func (s entrySeam) rows() int {
	switch s {
	case seamSlice:
		return 1
	case seamTurn:
		return 2
	}
	return 0
}

func (e *lineEntry) sepHeight() int { return e.seam.rows() }

func (e *lineEntry) height() int {
	if e.isGap() {
		return e.sepHeight() + 1
	}
	return e.sepHeight() + len(e.rows)
}

func (e *lineEntry) refAt(rel int) nodeRef {
	rel -= e.sepHeight()
	if rel < 0 || e.isGap() || rel >= len(e.rows) {
		return nodeRef{}
	}
	return e.rows[rel].ref
}

type lineIndex struct {
	entries []lineEntry
	scratch []lineEntry
	total   int
	rev     uint64
	stamp   indexStamp
	built   bool
}

type indexShape struct {
	rev       uint64
	windowRev uint64
	rowRev    uint64
	w, h      int
	from      aria.Anchor
	tailWant  int
	tailTuned bool
	resetting bool
	openKey   sliceKey
}

type indexStamp struct {
	shape    indexShape
	animTick int
}

func (t *transcript) indexStamp() indexStamp {
	st := indexStamp{shape: indexShape{
		rev:       t.client.Revision(),
		windowRev: t.windowRev,
		rowRev:    t.rowRev,
		w:         t.w,
		h:         t.h,
		from:      t.from,
		tailWant:  t.tailWant,
		tailTuned: t.tailTuned,
		resetting: t.follow && t.search == nil && t.jump == nil,
	}}
	if turn, from, ok := t.client.OpenKey(); ok {
		st.shape.openKey = sliceKeyOf(turn, from)
		if t.client.OpenAnimating() {
			st.animTick = t.tick
		}
	}
	return st
}

func (x *lineIndex) entryAt(i int) int {
	if i < 0 || i >= x.total || len(x.entries) == 0 {
		return -1
	}
	lo, hi := 0, len(x.entries)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if x.entries[mid].start <= i {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo - 1
}

func (t *transcript) buildIndex() {
	st := t.indexStamp()
	if t.index.built && st == t.index.stamp {
		return
	}
	if t.index.built && st.shape == t.index.stamp.shape {
		if t.refreshOpenEntry(t.openMessage()) {
			t.index.stamp = st
			return
		}
	}
	t.rebuildIndex(t.openMessage())
}

func (t *transcript) refreshOpenEntry(open *aria.Message) bool {
	if open == nil || len(t.index.entries) == 0 {
		return false
	}
	e := &t.index.entries[len(t.index.entries)-1]
	if !e.open || e.key != keyOf(*open) {
		return false
	}
	was := e.height()
	e.rows = t.renderOpenMsg(*open).rows
	if now := e.height(); now != was {
		t.index.total += now - was
		t.rebuildLineLT()
	}
	return true
}

func (t *transcript) rebuildIndex(live *aria.Message) {
	if t.follow && t.search == nil && t.jump == nil {
		t.resetToTail()
		live = t.openMessage()
	}
	t.swapWidthCaches()
	var lo, hi int
	lazy := t.lazy.on
	var was map[sliceKey]int
	oldW := t.index.stamp.shape.w
	if lazy {
		was = t.heightsByKey()
		var ok bool
		if lo, hi, ok = t.lazyBounds(was, oldW); !ok {
			lazy = false
		}
	}
	t.lazy.pending = t.lazy.pending[:0]
	t.lazy.sorted = false
	ord := 0
	entries, total := t.index.scratch[:0], 0
	prevTurn, turnDrawn := -1, false
	add := func(turn int, key sliceKey, rows []transcriptRow, open bool, gap *aria.Gap, pend *aria.Message) {
		seam := seamNone
		switch {
		case total > 0 && turn != prevTurn:
			seam, turnDrawn = seamTurn, false
		case turnDrawn && (len(rows) > 0 || open):
			seam = seamSlice
		}
		prevTurn = turn
		turnDrawn = turnDrawn || len(rows) > 0
		e := lineEntry{
			turn: turn, key: key, start: total, seam: seam,
			open: open, rows: rows, gap: gap, pending: pend != nil,
		}
		if pend != nil {
			t.lazy.pending = append(t.lazy.pending, pendingRow{idx: len(entries), m: *pend, epoch: t.lazy.epoch})
		}
		entries = append(entries, e)
		total += e.height()
	}
	t.client.ForEachSegment(t.from, windowEnd, func(m aria.Message) bool {
		rows, ok := t.rowCache[keyOf(m)]
		var pend *aria.Message
		switch {
		case ok:
		case lazy && (ord < lo || ord > hi):
			rows = cachedMessage{rows: make([]transcriptRow, t.estimatedRows(keyOf(m), was, oldW))}
			held := m
			pend = &held
		default:
			rows = t.renderMsgBase(m)
			t.rowCache[keyOf(m)] = rows
		}
		ord++
		add(m.Turn, keyOf(m), rows.rows, false, nil, pend)
		return true
	}, func(g aria.Gap) bool {
		hole := g
		add(0, gapKey(g), nil, false, &hole, nil)
		return true
	})
	if live != nil {
		add(live.Turn, keyOf(*live), t.renderOpenMsg(*live).rows, true, nil, nil)
	}
	if len(t.lazy.pending) == 0 {
		t.lazy.on = false
	}
	changed := t.index.rev != t.windowRev
	if !changed {
		changed = len(entries) != len(t.index.entries) || total != t.index.total
	}
	if !changed {
		for i := range entries {
			if entries[i].key != t.index.entries[i].key ||
				entries[i].start != t.index.entries[i].start ||
				len(entries[i].rows) != len(t.index.entries[i].rows) {
				changed = true
				break
			}
		}
	}
	t.index.scratch, t.index.entries, t.index.total = t.index.entries, entries, total
	t.index.rev = t.windowRev
	t.index.stamp, t.index.built = t.indexStamp(), true
	if changed {
		t.rebuildLineLT()
	}
}

func (t *transcript) rebuildLineLT() {
	if cap(t.lineKey) < t.index.total {
		t.lineKey = make([]sliceKey, t.index.total)
	}
	t.lineKey = t.lineKey[:t.index.total]
	for k := range t.index.entries {
		e := &t.index.entries[k]
		for i := e.start; i < e.start+e.height(); i++ {
			t.lineKey[i] = e.key
		}
	}
}

func gapKey(g aria.Gap) sliceKey {
	return sliceKey(int64(g.From.Turn)<<sliceKeyFromBits | int64(g.From.Node&(1<<sliceKeyFromBits-1)))
}

func (t *transcript) forEachWindowRow(a, b int, fn func(e *lineEntry, rel int)) {
	if a < 0 {
		a = 0
	}
	if b > t.index.total {
		b = t.index.total
	}
	if a >= b {
		return
	}
	for k := t.index.entryAt(a); k >= 0 && k < len(t.index.entries); k++ {
		e := &t.index.entries[k]
		n := e.height()
		for rel := a - e.start; rel < n; rel++ {
			fn(e, rel)
			a++
			if a >= b {
				return
			}
		}
	}
}

func (t *transcript) window(a, b int, dst []string) []string {
	dst = dst[:0]
	hl := t.activeHighlight()
	sel := t.selectionSpan()
	vis := t.visualSpan()
	cur, curCol, hasCur := -1, 0, false
	if t.visual.active() {
		if line, ok := t.visualCursorLine(); ok {
			cur, curCol, hasCur = line, t.visual.cursor.col, true
		}
	}
	band := t.selectionBand(sel, a, b)
	notes := t.annotations(a, b)
	focusNote := t.focusedAnnotation(a, b)
	t.forEachWindowRow(a, b, func(e *lineEntry, rel int) {
		line := e.start + rel
		row := t.entryLine(e, rel, hl, sel)
		if !e.refAt(rel).valid() && band.covers(line) {
			row = washRow(row, t.w, term.NodeWash(false))
		}
		row = t.washNotes(line, row, notes)
		row = t.underlineNotes(line, row, focusNote)
		row = t.washVisual(line, row, vis)
		if hasCur && line == cur {
			restore, washTo := "", 0
			if from, to, ok := vis.cols(line, t.w); ok && curCol >= from && curCol < to {
				restore, washTo = term.SelectWash(), to
			}
			row = cursorCell(row, curCol, restore, washTo)
		}
		dst = append(dst, row)
	})
	return dst
}

type lineBand struct{ lo, hi int }

func (b lineBand) covers(line int) bool { return line >= b.lo && line <= b.hi }

func (t *transcript) selectionBand(sel selectionSpan, a, b int) lineBand {
	band := lineBand{lo: 1, hi: 0}
	if !sel.active {
		return band
	}
	t.forEachWindowRow(a, b, func(e *lineEntry, rel int) {
		if ref := e.refAt(rel); ref.valid() && sel.mark(ref).selected {
			if band.hi < band.lo {
				band.lo = e.start + rel
			}
			band.hi = e.start + rel
		}
	})
	if band.hi < band.lo {
		return band
	}
	band.lo = t.bandEdge(band.lo, -1)
	band.hi = t.bandEdge(band.hi, +1)
	return band
}

func (t *transcript) bandEdge(from, step int) int {
	edge := from
	for line := from + step; line >= 0 && line < t.index.total; line += step {
		k := t.index.entryAt(line)
		if k < 0 {
			break
		}
		e := &t.index.entries[k]
		if e.refAt(line - e.start).valid() {
			break
		}
		rule := isRuleRow(t.entryLine(e, line-e.start, "", selectionSpan{}))
		if rule && step < 0 {
			break
		}
		edge = line
		if rule {
			break
		}
	}
	return edge
}

func isRuleRow(row string) bool {
	rest, _ := firstVisible(row)
	if strings.HasPrefix(rest, glyph.RuleSingle) {
		return true
	}
	_, n := utf8.DecodeRuneInString(rest)
	return n > 0 && strings.HasPrefix(rest[n:], glyph.RuleSingle)
}

func (t *transcript) washVisual(line int, row string, vis visualSpan) string {
	from, to, ok := vis.cols(line, t.w)
	if !ok {
		return row
	}
	return washColumns(row, from, to)
}

func (t *transcript) rowRefs(a, b int, dst []nodeRef) []nodeRef {
	t.forEachWindowRow(a, b, func(e *lineEntry, rel int) {
		dst = append(dst, e.refAt(rel))
	})
	return dst
}

func (t *transcript) lineAt(i int) string {
	k := t.index.entryAt(i)
	if k < 0 {
		return ""
	}
	e := &t.index.entries[k]
	return t.entryLine(e, i-e.start, t.activeHighlight(), t.selectionSpan())
}

func (t *transcript) entryLine(e *lineEntry, rel int, hl string, sel selectionSpan) string {
	if rel < e.sepHeight() {
		if rel == 1 {
			return t.transRule()
		}
		return ""
	}
	rel -= e.sepHeight()
	if e.isGap() {
		return t.gapRow(e.gap)
	}
	cur := -1
	if h := t.matchAt; h.query != "" && h.query == hl && h.line == e.start+rel+e.sepHeight() {
		cur = h.col
	}
	return t.rowLine(e.rows[rel], hl, sel, cur)
}

func (t *transcript) rowLine(r transcriptRow, hl string, sel selectionSpan, cur int) string {
	line := r.text
	if t.more() && (r.mark != "" || len(r.more) > 0) {
		line = ldrender.Annotate(line, r.more, r.mark, r.gutter, t.w)
	}
	if r.mark != "" && (!r.ref.valid() || r.chrome) {
		line = ldrender.OverlayRight(line, r.mark+" ", t.w-ldrender.GutterCols)
		line = ldrender.OverlayGutter(line, r.gutter, t.w)
	}
	if r.spine.Kind != ldrender.SpineNone {
		if c := spineCursor(r.ref, sel); c != 0 {
			line = ldrender.OverlayColumn(line, r.spine.Col, spineGlyph(r.spine, r.ref.meta, c))
		}
	}
	if r.ref.valid() {
		line = decorateNodeRow(line, sel.mark(r.ref), t.w)
	}
	if hl != "" {
		line = highlightMatches(line, hl, cur)
	}
	return line
}

func spineCursor(ref nodeRef, sel selectionSpan) int {
	if !sel.active {
		return 0
	}
	if sel.focus.turn != ref.turn || sel.focus.index != ref.index {
		return 0
	}
	return sel.focus.meta
}

type selectionSpan struct {
	active bool
	lo, hi selectionPoint
	focus  nodeRef
}

func (t *transcript) selectionSpan() selectionSpan {
	if !t.selection.active {
		return selectionSpan{}
	}
	lo, hi := t.selection.anchor, t.selection.focus
	if pointLess(hi, lo) {
		lo, hi = hi, lo
	}
	return selectionSpan{active: true, lo: lo, hi: hi, focus: t.selection.focus.nodeRef}
}

func (s selectionSpan) mark(ref nodeRef) selectionMark {
	if !s.active {
		return selectionMark{}
	}
	block := blockOf(ref)
	p := selectionPoint{nodeRef: block}
	if pointLess(p, selectionPoint{nodeRef: blockOf(s.lo.nodeRef)}) ||
		pointLess(selectionPoint{nodeRef: blockOf(s.hi.nodeRef)}, p) {
		return selectionMark{}
	}
	active := block == blockOf(s.focus)
	if ref.meta > 0 || s.focus.meta > 0 {
		active = ref == s.focus
	}
	return selectionMark{selected: true, active: active}
}

func (t *transcript) nodeSpanOf(ref nodeRef) (nodeSpan, bool) {
	return t.spanWhere(ref.turn, func(r nodeRef) bool { return r == ref })
}

func (t *transcript) blockSpanOf(ref nodeRef) (nodeSpan, bool) {
	block := blockOf(ref)
	return t.spanWhere(ref.turn, func(r nodeRef) bool { return blockOf(r) == block })
}

func (t *transcript) spanWhere(turn int, match func(nodeRef) bool) (nodeSpan, bool) {
	span, found := nodeSpan{}, false
	for k := range t.index.entries {
		e := &t.index.entries[k]
		if e.turn != turn {
			continue
		}
		base := e.start + e.sepHeight()
		for i := range e.rows {
			if !match(e.rows[i].ref) {
				continue
			}
			if !found {
				span.first, found = base+i, true
			}
			span.last = base + i
		}
	}
	return span, found
}
