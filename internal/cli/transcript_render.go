package cli

import (
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/mattn/go-runewidth"

	"github.com/jack-work/figaro/api/glyph"
	"github.com/jack-work/figaro/api/livedoc"
	ldrender "github.com/jack-work/figaro/internal/livelog/render"
	"github.com/jack-work/figaro/internal/term"
	"github.com/jack-work/figaro/sdk/aria"
)

func (t *transcript) invalidateRows() {
	t.rowRev++
	t.rowCache = map[sliceKey]cachedMessage{}
	t.resetLazy()
	t.dropWidthStash()
	t.openMemo = openMemo{}
}

func (t *transcript) screenMoved() { t.prev = nil }

func (t *transcript) resyncDue() bool {
	if transcriptResyncInterval <= 0 {
		return false
	}
	if t.now == nil {
		t.now = clk.Now
	}
	return t.now().Sub(t.lastFull) >= transcriptResyncInterval
}

func screensEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (t *transcript) lines() []string {
	t.buildIndex()
	t.lineBuf = t.window(0, t.index.total, t.lineBuf)
	return t.lineBuf
}

func (t *transcript) transRule() string {
	if t.ruleStr == "" || t.ruleW != t.w {
		t.ruleStr, t.ruleW = dimTransRule(t.w), t.w
	}
	return t.ruleStr
}

func (t *transcript) renderMsgBase(m aria.Message) cachedMessage {
	return t.renderMsg(m, nil)
}

func (t *transcript) renderOpenMsg(m aria.Message) cachedMessage {
	if t.openMemo.key != keyOf(m) || t.openMemo.w != t.w || t.openMemo.blocks == nil {
		t.openMemo = openMemo{key: keyOf(m), w: t.w, blocks: map[int]*memoBlock{}}
	}
	for _, b := range t.openMemo.blocks {
		b.reused = false
	}
	return t.renderMsg(m, &t.openMemo)
}

func (t *transcript) renderMsg(m aria.Message, memo *openMemo) cachedMessage {
	c := t.rowComposer(m)
	if memo != nil {
		c.Memo = memo.compose
	}
	composed := c.Message(m, t.w)
	rows := make([]transcriptRow, 0, len(composed))
	for i := 0; i < len(composed); {
		r := composed[i]
		if r.Block == ldrender.BlockChrome {
			row := transcriptRow{text: r.Text, more: r.More}
			if senderAria(r.Sender) != "" {
				row.ref, row.chrome, row.sender = blockRef(m, ldrender.BlockInquiry), true, r.Sender
			}
			if i == 0 && strings.TrimSpace(m.Inquiry) != "" {
				row.mark = term.Dim(coordLabel(m.Turn, inquiryNode, 0, t.coordFormat()))
				row.gutter = r.Gutter
			}
			rows = append(rows, row)
			i++
			continue
		}
		if memo != nil {
			if kept, ok := memo.kept(r.Block); ok {
				rows = append(rows, kept...)
				for i < len(composed) && composed[i].Block == r.Block {
					i++
				}
				continue
			}
		}
		block := r.Block
		start := len(rows)
		for ; i < len(composed) && composed[i].Block == block; i++ {
			rows = append(rows, t.pagerRow(m, composed[i]))
		}
		if memo != nil {
			memo.keep(block, rows[start:len(rows):len(rows)])
		}
	}
	return cachedMessage{rows: rows}
}

func (t *transcript) pagerRow(m aria.Message, r ldrender.Row) transcriptRow {
	ref := blockRef(m, r.Block)
	if r.Meta > 0 {
		ref = replyRefOf(metaRefOf(ref, r.Meta), r.Reply)
	}
	return transcriptRow{
		text:   sgrCollapse(plainNodeRow(r.Text, t.w)),
		ref:    ref,
		mark:   r.Mark,
		gutter: r.Gutter,
		spine:  r.Spine,
		chrome: r.Chrome,
		more:   r.More,
		sender: r.Sender,
	}
}

func (t *transcript) rowComposer(m aria.Message) ldrender.Composer {
	c := ldrender.Composer{
		View: pagerView(t.view), Header: messageHeader, Rule: t.transRule, InputHeader: inputHeader, HeadMore: headMore, Tick: t.tick,
		Expanded: func(block int) bool { return t.expanded[blockRef(m, block)] },
		Adorn: func(block int, n livedoc.Node, deltas map[string]livedoc.FormDelta, w int) ldrender.Adornment {
			return buildAdornment(adornerFor(block, n), t.section(m, block, n, deltas), w)
		},
		Quote: quoteRows,
	}
	layout := t.coordFormat()
	c.Mark = func(block int, n livedoc.Node) string {
		if block == ldrender.BlockInquiry {
			return ""
		}
		ref := blockRef(m, block)
		return term.Dim(coordLabel(ref.turn, ref.index, nodeCoordAt(n), layout))
	}
	return c
}

func (t *transcript) render() {
	if !t.active {
		return
	}
	if t.offset < 0 {
		t.offset = 0
	}
	if t.batch > 0 || t.held || (t.gate != nil && !t.gate()) {
		t.dirty = true
		t.keys.frameRefused()
		return
	}
	t.dirty = false
	t.keys.frameBegins(time.Now())
	t.renderFrame()
	t.keys.frameEnds(time.Now())
	if t.painted != nil {
		t.painted()
	}
}

func (t *transcript) holdFrames(d time.Duration) {
	if t.after == nil {
		return
	}
	t.held = true
	t.holdGen++
	gen := t.holdGen
	t.after(d, func() {
		if t.held && t.holdGen == gen {
			t.held = false
			t.render()
		}
	})
}

const gapGrace = progressDelay

func (t *transcript) graceForGap(body int) bool {
	if t.after == nil || !t.gapOnScreen(body) {
		t.gapSince = time.Time{}
		return false
	}
	now := t.clock()
	if t.gapSince.IsZero() {
		t.gapSince = now
	}
	wait := gapGrace - now.Sub(t.gapSince)
	if wait <= 0 {
		return false
	}
	t.dirty = true
	if !t.gapWaking {
		t.gapWaking = true
		t.after(wait, func() {
			t.gapWaking = false
			t.render()
		})
	}
	return true
}

func (t *transcript) gapOnScreen(body int) bool {
	for k := range t.index.entries {
		e := &t.index.entries[k]
		if e.isGap() && e.start >= t.offset && e.start < t.offset+body {
			return true
		}
	}
	return false
}

func (t *transcript) beginBatch() { t.batch++ }

func (t *transcript) endBatch() {
	if t.batch > 0 {
		t.batch--
	}
	if t.batch == 0 && t.dirty {
		t.dirty = false
		t.render()
	}
}

func (t *transcript) flush() {
	if !t.active || !t.dirty || t.batch > 0 || t.held {
		return
	}
	t.dirty = false
	t.renderFrame()
	if t.painted != nil {
		t.painted()
	}
}

func (t *transcript) renderNow() {
	t.held = false
	if !t.active || t.batch > 0 {
		t.render()
		return
	}
	if t.offset < 0 {
		t.offset = 0
	}
	t.dirty = false
	t.renderFrame()
	if t.painted != nil {
		t.painted()
	}
}

func (t *transcript) renderFrame() {
	if t.h < 4 {
		return
	}
	t.settle()
	foot := t.footLines()
	body, maxOff := t.layout(len(foot))
	t.frameBody = body
	defer func() { t.frameBody = 0 }()
	total := t.index.total
	if t.follow {
		t.offset = maxOff
	}
	if t.offset > maxOff {
		t.offset = maxOff
	}
	if t.offset < 0 {
		t.offset = 0
	}
	if len(foot) > 0 && !t.fullPit() {
		foot[0] = t.transcriptRuleFor(body)
	}
	if t.graceForGap(body) {
		return
	}
	screen := t.nextScreen()
	push := t.headPush()
	t.rowBuf = t.window(t.offset, t.offset+body, t.rowBuf)
	t.frameRefs = t.frameRefs[:0]
	for range push {
		t.frameRefs = append(t.frameRefs, nodeRef{})
	}
	t.frameRefs = t.rowRefs(t.offset, t.offset+body, t.frameRefs)
	copy(screen[min(push, len(screen)):], t.rowBuf)
	if t.landing() {
		copy(screen[min(push, len(screen)):], landingPage(t.w, body, landingVersion(), landingSendKey()))
	}
	t.noteHandoff()
	t.releasedRule(screen, push, body)
	head := t.headLines(t.activeHighlight(), t.selectionSpan())
	copy(screen, head)
	for i := range min(len(head), len(t.frameRefs)) {
		t.frameRefs[i] = nodeRef{}
	}
	if t.fullHead() {
		for r := len(head); r < t.h-2; r++ {
			screen[r] = ""
		}
	}
	if t.fullPit() {
		for r := range screen {
			if r < t.h-2 {
				screen[r] = ""
			}
		}
	}
	rule, bar := t.footerRows(total, body)
	start := t.h - 1 - len(bar) - len(foot)
	clipped := false
	if start < 0 {
		foot = foot[-start:]
		start = 0
		clipped = true
	}
	floor := t.lineCut(t.offset+body-1, t.offset+body)
	if len(foot) > 0 && !clipped && !t.fullPit() && !t.fullHead() && start > 0 {
		foot[0] = joinRule(foot[0], floor, gutterCut{})
	}
	for k, l := range foot {
		if r := start + k; r >= 0 && r < t.h-len(bar) {
			screen[r] = l
		}
	}
	if t.pit.open() || t.inSearch || t.boxOpen() {
		rule = ""
	}
	if top := t.h - 1 - len(bar); top >= 0 {
		if rule != "" && len(foot) == 0 && top > 0 && !t.fullHead() {
			rule = joinRule(rule, floor, gutterCut{})
		}
		screen[top] = rule
		for i, row := range bar {
			if r := top + 1 + i; r >= 0 && r < t.h {
				screen[r] = row
			}
		}
	}
	t.paint(screen)
	t.wakeForHandoff()
}

func (t *transcript) nextScreen() []string {
	screen := t.screenSpare
	if cap(screen) < t.h {
		screen = make([]string, t.h)
	} else {
		screen = screen[:t.h]
		clear(screen)
	}
	t.screenSpare = nil
	return screen
}

func dimTransRule(w int) string {
	if w < 3 {
		w = 3
	}
	return "\x1b[2m" + strings.Repeat(glyph.RuleSingle, w) + "\x1b[0m"
}

func (t *transcript) gapRow(g *aria.Gap) string {
	label := " the rest of this turn is not loaded "
	switch n := g.Turns(); {
	case n == 1:
		label = " 1 turn not loaded "
	case n > 1:
		label = fmt.Sprintf(" %d turns not loaded ", n)
	}
	w := t.w
	if w < 3 {
		w = 3
	}
	if lw := runewidth.StringWidth(label); lw+4 > w {
		return "\x1b[2m" + clipToWidth(label, w) + "\x1b[0m"
	}
	lead := (w - runewidth.StringWidth(label)) / 2
	return "\x1b[2m" + strings.Repeat(glyph.RuleSingle, lead) + label +
		strings.Repeat(glyph.RuleSingle, w-lead-runewidth.StringWidth(label)) + "\x1b[0m"
}

func (t *transcript) dropTurnRows(lt int) {
	t.dropTurnsRows(map[int]struct{}{lt: {}})
}

func (t *transcript) dropTurnsRows(lts map[int]struct{}) {
	if len(lts) == 0 {
		return
	}
	t.rowRev++
	t.openMemo = openMemo{}
	t.dropWidthStash()
	t.dropPendingWhere(func(turn int) bool { _, ok := lts[turn]; return ok })
	for k := range t.rowCache {
		if _, ok := lts[k.turn()]; ok {
			delete(t.rowCache, k)
		}
	}
	for k := range t.stickyCache {
		if _, ok := lts[k.turn()]; ok {
			delete(t.stickyCache, k)
		}
	}
}

type openMemo struct {
	key    sliceKey
	w      int
	blocks map[int]*memoBlock
}

type memoBlock struct {
	node   livedoc.Node
	state  ldrender.BlockState
	rows   []ldrender.Row
	out    []transcriptRow
	reused bool
}

func (mo *openMemo) compose(block int, n livedoc.Node, state ldrender.BlockState, draw func() []ldrender.Row) []ldrender.Row {
	animating := n.Type == livedoc.NodeTool && n.Status != livedoc.StatusOK && n.Status != livedoc.StatusError
	if b, ok := mo.blocks[block]; ok {
		if !animating && b.state == state && reflect.DeepEqual(b.node, n) {
			b.reused = true
			return b.rows
		}
	}
	rows := draw()
	mo.blocks[block] = &memoBlock{node: n, state: state, rows: rows}
	return rows
}

func (mo *openMemo) kept(block int) ([]transcriptRow, bool) {
	b, ok := mo.blocks[block]
	if !ok || !b.reused || b.out == nil {
		return nil, false
	}
	return b.out, true
}

func (mo *openMemo) keep(block int, out []transcriptRow) {
	if b, ok := mo.blocks[block]; ok {
		b.out = out
	}
}
