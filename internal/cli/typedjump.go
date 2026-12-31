package cli

import (
	"slices"
	"strings"

	"github.com/jack-work/figaro/api/handle"
	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/sdk/aria"
)

func typedStep(dir int, by string) string {
	if by != "" && dir > 0 {
		return "the next message from " + by
	}
	if by != "" {
		return "the previous message from " + by
	}
	if dir > 0 {
		return "the next message you typed"
	}
	return "the previous message you typed"
}

func noTypedStep(dir int, by string) string {
	if by != "" && dir > 0 {
		return "nothing from " + by + " below"
	}
	if by != "" {
		return "nothing from " + by + " above"
	}
	if dir > 0 {
		return "you typed nothing below"
	}
	return "you typed nothing above"
}

func (t *transcript) jumpStopsAt(sender string) bool {
	if t.typedBy == "" {
		return t.typedByTheDuke(sender)
	}
	id := senderAria(sender)
	return strings.EqualFold(sender, t.typedBy) || id != "" && strings.EqualFold(handle.Words(id, handle.MinWords), t.typedBy)
}

func (t *transcript) typedByTheDuke(sender string) bool {
	if t.dukeTitle == "" {
		return typedByAPerson(sender)
	}
	return strings.EqualFold(sender, t.dukeTitle) || strings.EqualFold(sender, rpc.DefaultDukeTitle)
}

func typedByAPerson(sender string) bool {
	return sender != "" && senderAria(sender) == "" && !strings.HasPrefix(sender, rpc.AriaLabelPrefix) &&
		!strings.EqualFold(sender, message.ResumeSender) && !strings.EqualFold(sender, message.SuccessionSender)
}

func (t *transcript) typedRefs(turn int, from uint64, segments []aria.InquirySegment, nodes []livedoc.Node) []nodeRef {
	var out []nodeRef
	if from == 0 && slices.ContainsFunc(segments, func(s aria.InquirySegment) bool { return t.jumpStopsAt(s.Sender) }) {
		out = append(out, nodeRef{turn: turn, index: inquiryNode})
	}
	for i, n := range nodes {
		if n.Type == livedoc.NodeSteering && t.jumpStopsAt(n.Sender) {
			out = append(out, nodeRef{turn: turn, index: int(from) + i})
		}
	}
	return out
}

func nearestRef(refs []nodeRef, origin nodeRef, dir int) (nodeRef, bool) {
	best, found := nodeRef{}, false
	for _, r := range refs {
		if r.before(origin) == (dir < 0) && r != origin && (!found || r.before(best) == (dir > 0)) {
			best, found = r, true
		}
	}
	return best, found
}

func (r nodeRef) before(o nodeRef) bool {
	if r.turn != o.turn {
		return r.turn < o.turn
	}
	return r.index < o.index
}

type typedPress struct {
	dir int
	by  string
}

func (t *transcript) jumpTypedAfterThis(dir int) bool {
	press := typedPress{dir, t.typedBy}
	if t.jump == nil || t.jump.press != press {
		return false
	}
	more := t.dropped
	if more == nil {
		more = &repeatedStep{step: func() { t.jumpTyped(dir) }}
	}
	more.left += max(t.keyCount, 1)
	t.again, t.dropped = more, nil
	return true
}

func (t *transcript) jumpTyped(dir int) {
	t.search = nil
	t.abandonJump("")
	t.settle()
	origin, ok := t.typedOrigin(dir)
	if !ok {
		return
	}
	var refs []nodeRef
	take := func(m aria.Message) { refs = append(refs, t.typedRefs(m.Turn, m.From, m.InquirySegments, m.Nodes)...) }
	t.forEachMessage(take)
	if m := t.openMessage(); m != nil {
		take(*m)
	}
	hit, found := nearestRef(refs, origin, dir)
	target := jumpTarget{travel: dir, typed: true, typedBy: t.typedBy}
	if gap := t.holeBetween(origin, hit, found, dir); gap != nil {
		target.at = gap.From
		if dir < 0 {
			target.at = gap.To
		}
	} else if found {
		if span, shown := t.nodeSpanOf(hit); shown {
			t.landJump(span.first, hit)
			return
		}
		t.startJump(jumpTarget{turn: hit.turn, node: hit.index, hasNode: true})
		if t.jump != nil {
			t.jump.press = typedPress{dir, t.typedBy}
		}
		return
	} else if dir > 0 || t.atAriaFloor() {
		t.noteOrClear(target.missing())
		return
	} else {
		target.at = t.from
	}
	t.jump = &transcriptJump{target: target, offset: t.offset, follow: t.follow, press: typedPress{dir, t.typedBy}}
	t.stopFollowing()
}

func (t *transcript) typedOrigin(dir int) (nodeRef, bool) {
	if t.selection.active || t.visual.active() {
		ref := blockOf(t.selection.focus.nodeRef)
		if t.visual.active() {
			ref = blockOf(t.visual.cursor.ref)
		}
		if span, ok := t.nodeSpanOf(ref); ok {
			top, bottom := t.viewportLines()
			if span.last >= top && span.first < bottom {
				return ref, true
			}
		}
	}
	entries := t.index.entries
	if len(entries) == 0 {
		return nodeRef{}, false
	}
	if t.follow && dir < 0 {
		return nodeRef{turn: entries[len(entries)-1].turn + 1, index: inquiryNode}, true
	}
	k := max(t.index.entryAt(t.offset), 0)
	for k < len(entries)-1 && entries[k].isGap() {
		k++
	}
	e := &entries[k]
	if e.isGap() {
		return nodeRef{}, false
	}
	origin := nodeRef{turn: e.turn, index: int(e.key.from()) - 1}
	if t.offset < entryRowsStart(e) {
		if origin.index == inquiryNode && dir > 0 {
			origin.index--
		}
		return origin, true
	}
	first := -1
	for rel := e.sepHeight(); rel < e.height() && e.start+rel <= t.offset; rel++ {
		if ref := blockOf(e.refAt(rel)); ref.valid() && (first < 0 || ref != origin) {
			first, origin = e.start+rel, ref
		}
	}
	if dir < 0 && first >= 0 && t.offset > first {
		origin.index++
	}
	return origin, true
}

func (t *transcript) holeBetween(origin, hit nodeRef, found bool, dir int) *aria.Gap {
	var near *aria.Gap
	for k := range t.index.entries {
		gap := t.index.entries[k].gap
		if gap == nil {
			continue
		}
		at := nodeRef{turn: int(gap.From.Turn), index: int(gap.From.Node)}
		if gap.From.Node == 0 {
			at.index = inquiryNode
		}
		if at.before(origin) != (dir < 0) || found && at.before(hit) == (dir < 0) {
			continue
		}
		if near = gap; dir > 0 {
			return near
		}
	}
	return near
}

func (t *transcript) typedInPage(page aria.Page) bool {
	j := t.jump
	var refs []nodeRef
	for _, p := range page.Parts {
		refs = append(refs, t.typedRefs(int(p.ID), p.From, p.InquirySegments, p.Nodes)...)
	}
	if len(refs) > 0 {
		hit := refs[0]
		if j.target.travel < 0 {
			hit = refs[len(refs)-1]
		}
		j.target = jumpTarget{turn: hit.turn, node: hit.index, hasNode: true}
		j.asked = nil
		return true
	}
	next := page.Next
	if j.target.travel < 0 {
		next = page.Prev
		if from, _ := page.Span(); next == nil && page.More.Before {
			next = &from
		}
	}
	if next == nil || *next == j.target.at {
		t.abandonJump(j.target.missing())
		return false
	}
	j.target.at, j.asked = *next, nil
	return false
}
