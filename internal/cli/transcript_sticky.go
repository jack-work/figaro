package cli

import (
	"strings"

	"github.com/jack-work/figaro/api/glyph"
	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/api/quote"
	ldrender "github.com/jack-work/figaro/internal/livelog/render"
	"github.com/jack-work/figaro/internal/term"
	"github.com/jack-work/figaro/sdk/aria"
)

const stickyText = 2

const stickyEllipsis = " .."

func (t *transcript) sticky() bool {
	view, ok := t.view.(*ariaView)
	return ok && view.settings != nil && view.settings.sticky
}

func (t *transcript) headRows() int { return t.headCovers() }

type stickyQuestion struct {
	gutter   string
	rows     []transcriptRow
	textLo   int
	textHigh int
	ownWords int
}

func (q stickyQuestion) empty() bool { return q.textHigh <= q.textLo }

func (t *transcript) stickyBlockOf(turn int) stickyQuestion {
	key := keyOf(aria.Message{Turn: turn})
	if q, ok := t.stickyCache[key]; ok {
		return q
	}
	var q stickyQuestion
	inq, ok := t.client.InquiryOf(turn)
	if !ok {
		return q
	}
	m := aria.Message{
		Turn: turn, Inquiry: inq.Text, InquirySegments: inq.Segments, FormDeltas: inq.FormDeltas, ForkedFrom: inq.ForkedFrom,
	}
	q.rows = t.renderMsgBase(m).rows
	sec := t.section(m, ldrender.BlockInquiry, livedoc.Node{}, inq.FormDeltas)
	sec.open = false
	q.gutter = buildAdornment(inquiryAdorner{}, sec, t.w).Gutter
	q.textHigh = len(q.rows)
	for i, r := range q.rows {
		if r.spine.Kind != ldrender.SpineNone {
			q.textHigh = i
			break
		}
	}
	for q.textHigh > 0 && !q.rows[q.textHigh-1].ref.valid() {
		q.textHigh--
	}
	for i, r := range q.rows {
		if r.ref.valid() && !r.chrome {
			q.textLo = i
			break
		}
	}
	if q.textHigh > len(q.rows) {
		q.textHigh = len(q.rows)
	}
	q.ownWords = ownWordsRow(q, inq)
	if t.stickyCache == nil {
		t.stickyCache = map[sliceKey]stickyQuestion{}
	}
	t.stickyCache[key] = q
	return q
}

func (t *transcript) stickyTurn() (turn, above int) {
	k := t.index.entryAt(t.offset)
	for k >= 0 && t.index.entries[k].isGap() {
		k--
	}
	if k < 0 {
		return 0, 0
	}
	e := &t.index.entries[k]
	turn = e.turn
	block := len(t.stickyBlockOf(turn).rows)
	if block == 0 {
		return turn, 0
	}
	if e.key.from() != 0 {
		return turn, block
	}
	above = min(max(t.offset-entryRowsStart(e), 0), block)
	return turn, above
}

func (t *transcript) stickyRows() []transcriptRow {
	if !t.sticky() {
		return nil
	}
	turn, above := t.stickyTurn()
	q := t.stickyBlockOf(turn).pinnedFor(above)
	if q.empty() || above <= 0 {
		return nil
	}
	rows := make([]transcriptRow, 0, stickyText)
	for _, r := range q.rows[:min(stickyText, q.textHigh)] {
		if len(rows) > 0 {
			r.mark = ""
		}
		rows = append(rows, r)
	}
	if q.ownWords > 0 && len(rows) == stickyText {
		r := q.rows[q.ownWords]
		r.mark = ""
		rows[stickyText-1] = r
	}
	return rows[:min(len(rows), t.stickyRoom())]
}

func (t *transcript) stickyRoom() int {
	body := t.frameBody
	if body == 0 {
		body, _ = t.layout(len(t.footLines()))
	}
	return max(body/2-1, 0)
}

func ownWordsRow(q stickyQuestion, inq aria.Inquiry) int {
	text := inq.Text
	if len(inq.Segments) > 0 {
		text = inq.Segments[0].Text
	}
	if _, rest, ok := quote.Mentioned(text); !ok || strings.TrimSpace(rest) == "" {
		return 0
	}
	for i := q.textLo + 1; i+1 < q.textHigh; i++ {
		if strings.TrimSpace(pitText(q.rows[i].text)) == "" {
			return i + 1
		}
	}
	return 0
}

func (q stickyQuestion) pinnedFor(above int) stickyQuestion {
	if q.ownWords >= above+stickyText {
		q.ownWords = 0
	}
	return q
}

func (q stickyQuestion) shownThrough(rows int) int {
	if q.ownWords > 0 {
		return q.ownWords + rows - 1
	}
	return rows
}

func (t *transcript) stickyLines(hl string, sel selectionSpan) []string {
	rows := t.stickyRows()
	if len(rows) == 0 {
		return nil
	}
	turn, above := t.stickyTurn()
	q := t.stickyBlockOf(turn).pinnedFor(above)
	out := make([]string, 0, len(rows)+1)
	for i, r := range rows {
		line := t.rowLine(r, hl, sel, -1)
		if i == len(rows)-1 && q.shownThrough(len(rows)) < q.textHigh {
			line = stickyClip(line, t.w)
		}
		out = append(out, line)
	}
	if q.ownWords > 0 && len(out) > 1 {
		out[1] = ldrender.OverlayColumn(out[1], 0, quoteMark)
	}
	out[0] = ldrender.OverlayColumn(out[0], 0, glyph.HeadShut)
	out[0] = ldrender.OverlayRight(out[0], term.Dim(coordLabel(turn, inquiryNode, 0, t.coordFormat())+" "), t.w-ldrender.GutterCols)
	out[0] = ldrender.OverlayGutter(out[0], q.gutter, t.w)
	if above >= len(q.rows) {
		seen := len(out)
		out = append(out, joinRule(t.edgeRule(),
			t.stickyCut(q, rows, seen),
			t.lineCut(t.offset+seen+1, t.offset+seen)))
	} else if t.turnRuleAt(t.offset + len(out)) {
		out = append(out, t.edgeRule())
	}
	return out
}

func (t *transcript) stickyCut(q stickyQuestion, rows []transcriptRow, seen int) gutterCut {
	cut := gutterCut{row: t.rowLine(rows[len(rows)-1], "", selectionSpan{}, -1)}
	if next := q.shownThrough(seen); next < len(q.rows) {
		cut.hidden = q.rows[next].text
		cut.sameBlock = q.rows[next].ref == rows[len(rows)-1].ref
	}
	return cut
}

func (t *transcript) lineCut(seen, hidden int) gutterCut {
	ref := t.refAtLine(seen)
	return gutterCut{
		row:       t.lineAt(seen),
		hidden:    t.lineAt(hidden),
		sameBlock: ref.valid() && ref == t.refAtLine(hidden),
	}
}

func (t *transcript) refAtLine(i int) nodeRef {
	k := t.index.entryAt(i)
	if k < 0 {
		return nodeRef{}
	}
	e := &t.index.entries[k]
	return e.refAt(i - e.start)
}

type gutterCut struct {
	row       string
	hidden    string
	sameBlock bool
}

func (c gutterCut) column() (int, bool) {
	col, ok := gutterColumn(c.row)
	if !ok {
		return 0, false
	}
	if c.sameBlock {
		return col, true
	}
	other, ok := gutterColumn(c.hidden)
	return col, ok && other == col
}

func gutterColumn(row string) (int, bool) {
	rest, col := firstVisible(row)
	for _, glyph := range []string{glyph.Gutter, quoteOpen, quoteClose} {
		if strings.HasPrefix(rest, glyph) {
			return col, true
		}
	}
	return 0, false
}

func firstVisible(row string) (string, int) {
	col := 0
	for i := 0; i < len(row); {
		switch row[i] {
		case '\x1b':
			i, _ = escapeEnd(row, i)
		case ' ':
			col++
			i++
		default:
			return row[i:], col
		}
	}
	return "", col
}

func stickyClip(line string, w int) string {
	return clipToWidth(strings.TrimRight(line, " "), w-len(stickyEllipsis)) + term.Dim(stickyEllipsis)
}
