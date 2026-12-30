package cli

import (
	"fmt"
	"html"
	"math"
	"strings"

	"github.com/jack-work/figaro/internal/render"

	"github.com/jack-work/figaro/api/glyph"
	"github.com/jack-work/figaro/api/livedoc"
	"github.com/jack-work/figaro/sdk/aria"
)

type transcriptSearch struct {
	query  string
	offset int
	follow bool
}

func (t *transcript) liveSearch() liveSearcher {
	if t.box == boxComposer || !t.pit.open() {
		return nil
	}
	ls, _ := t.pit.live.(liveSearcher)
	return ls
}

func (t *transcript) searchChanged() {
	ls := t.liveSearch()
	if ls == nil {
		return
	}
	ls.SetQuery(t.query)
	t.pit.refreshLive(t.w)
	if id := ls.Current(); id != "" {
		t.pit.focus(id)
	}
}

func inputSearchHitNext(in *interactiveInput, ev keyEvent) keyVerdict { return in.searchHit(1, ev) }
func inputSearchHitPrev(in *interactiveInput, ev keyEvent) keyVerdict { return in.searchHit(-1, ev) }

func (in *interactiveInput) searchHit(dir int, ev keyEvent) keyVerdict {
	in.mu.Lock()
	tr := in.lt.tr
	switch {
	case tr.liveSearch() != nil:
		tr.searchStepHit(dir)
	case tr.box != boxComposer && tr.searchesList():
		tr.searchStepRow(dir)
	default:
		in.mu.Unlock()
		return in.selectNodeKey(dir, ev)
	}
	tr.render()
	in.mu.Unlock()
	return keyHandled
}

func searchToggleFlat(t *transcript) {
	ls := t.liveSearch()
	if ls == nil {
		return
	}
	ls.ToggleFlat()
	t.pit.refreshLive(t.w)
	if row, ok := t.pit.selected(); ok {
		t.pit.focus(row.id)
	}
}

func (t *transcript) searchStepHit(dir int) {
	ls := t.liveSearch()
	if ls == nil {
		return
	}
	if id := ls.StepQuery(dir); id != "" {
		t.pit.refreshLive(t.w)
		t.pit.focus(id)
	}
}

func (t *transcript) searchStepRow(dir int) {
	if t.query == "" {
		return
	}
	if !t.pit.findRow(t.query, dir) {
		t.setCommandNoteAt("no row matching "+t.query, alertError)
	}
}

func searchAccept(t *transcript) {
	if ls := t.liveSearch(); ls != nil {
		t.inSearch, t.matchQuery = false, ""
		keep := ""
		if row, ok := t.pit.selected(); ok {
			keep = valuePath(row.id)
		}
		land := ls.EndQuery(keep)
		t.pit.refreshLive(t.w)
		if land != "" {
			t.pit.focus(land)
		}
		return
	}
	t.inSearch = false
	t.matchQuery = t.query
	switch {
	case t.box == boxComposer:
		t.composerMode = composerNormal
		t.composerFind(t.searchStep())
	case t.searchesList():
		if !t.pit.findRow(t.query, t.searchStep()) {
			t.setCommandNoteAt("no row matching "+t.query, alertError)
		}
	default:
		t.find(t.query)
	}
}

func (t *transcript) noteSearchFrom() {
	t.searchFrom = ""
	if row, ok := t.pit.selected(); ok && t.liveSearch() != nil {
		t.searchFrom = row.id
	}
}

func searchCancel(t *transcript) {
	if ls := t.liveSearch(); ls != nil {
		ls.EndQuery("")
		t.pit.refreshLive(t.w)
		if t.searchFrom != "" {
			t.pit.focus(t.searchFrom)
		}
	}
	t.inSearch, t.query = false, ""
}

func pagerFindRowNext(t *transcript) {
	if !t.searchesList() {
		pagerFindNextVisual(t)
		return
	}
	t.findRow(t.searchStep())
}

func pagerFindRowPrev(t *transcript) {
	if !t.searchesList() {
		pagerFindPrevVisual(t)
		return
	}
	t.findRow(-t.searchStep())
}

func (t *transcript) searchesList() bool {
	if !t.pit.open() || t.pit.list() == nil {
		return false
	}
	return !t.showing(pitQueue) || t.queuedByKey
}

func (t *transcript) findRow(dir int) {
	if t.matchQuery == "" {
		t.setCommandNoteAt("no search yet", alertError)
		return
	}
	if !t.pit.findRow(t.matchQuery, dir) {
		t.setCommandNoteAt("no row matching "+t.matchQuery, alertError)
	}
}

func (t *transcript) searchTarget() string {
	switch {
	case t.box == boxComposer:
		return composerGlyph
	case t.searchesList():
		return t.pit.id.face().glyph
	}
	return ""
}

func searchBackspace(t *transcript) {
	if len(t.query) > 0 {
		t.query = t.query[:len(t.query)-1]
		t.searchChanged()
	}
}

func (t *transcript) searchPasted(text string) {
	for _, r := range pasteIntoLine(text) {
		if r >= 0x20 && r != 0x7f && (r < 0x80 || r > 0x9f) {
			t.query += string(r)
		}
	}
	t.searchChanged()
}

func (t *transcript) searchLiteral(b byte) {
	if b >= 0x20 && b < 0x7f {
		t.query += string(b)
		t.searchChanged()
	}
}

func (t *transcript) find(q string) {
	if q == "" {
		return
	}
	t.wantTop = false
	t.matchQuery = q
	t.settle()
	total := t.index.total
	if total == 0 {
		return
	}
	dir := t.searchStep()
	if hit, ok := t.seek(q, dir, t.searchOrigin(q, dir)); ok {
		t.landSearch(hit)
		return
	}
	t.search = &transcriptSearch{query: q, offset: t.offset, follow: t.follow}
	t.stopFollowing()
}

type searchHit struct {
	query string
	line  int
	col   int
}

func (h searchHit) valid() bool { return h.query != "" }

func (t *transcript) searchOrigin(q string, dir int) searchHit {
	if line, ok := t.visualCursorLine(); ok {
		return searchHit{query: q, line: line, col: t.visual.cursor.col}
	}
	body, _ := t.layoutNow()
	if h := t.matchAt; h.query == q && h.line >= t.offset && h.line < t.offset+body {
		return h
	}
	col := -1
	if dir > 0 {
		col = math.MaxInt
	}
	return searchHit{query: q, line: t.offset, col: col}
}

func (t *transcript) seek(q string, dir int, from searchHit) (searchHit, bool) {
	total := t.index.total
	if total == 0 {
		return searchHit{}, false
	}
	p := patternOf(q)
	cols := func(line int) []int {
		row := t.lineAt(line)
		if !p.matchesRow(row) {
			return nil
		}
		visible := visibleOf(row)
		var out []int
		for _, s := range p.spans(visible) {
			out = append(out, cellsOf(visible[:s[0]]))
		}
		return out
	}
	hit := func(line, col int) (searchHit, bool) { return searchHit{query: q, line: line, col: col}, true }
	if from.line >= 0 && from.line < total {
		cs := cols(from.line)
		if dir > 0 {
			for _, c := range cs {
				if c > from.col {
					return hit(from.line, c)
				}
			}
		} else {
			for k := len(cs) - 1; k >= 0; k-- {
				if cs[k] < from.col {
					return hit(from.line, cs[k])
				}
			}
		}
	}
	for i := 1; i <= total; i++ {
		line := ((from.line+dir*i)%total + total) % total
		cs := cols(line)
		if len(cs) == 0 {
			continue
		}
		if dir > 0 {
			return hit(line, cs[0])
		}
		return hit(line, cs[len(cs)-1])
	}
	return searchHit{}, false
}

func cellsOf(s string) int {
	n := 0
	for _, r := range s {
		n += runeCells(r)
	}
	return n
}

func (t *transcript) firstHitOn(line int, q string) searchHit {
	h, ok := t.seek(q, 1, searchHit{query: q, line: line, col: -1})
	if !ok || h.line != line {
		return searchHit{query: q, line: line}
	}
	return h
}

func (t *transcript) landSearch(h searchHit) {
	t.stopFollowing()
	t.matchAt = h
	if t.visual.active() {
		t.visualLandSearch(h)
		t.visualEnsureVisible(h.line)
		return
	}
	t.offset = h.line
	t.clearOfHead(h.line)
}

func (t *transcript) findRepeat(delta int) {
	if t.matchQuery == "" || delta == 0 {
		return
	}
	t.wantTop = false
	q := t.matchQuery
	t.settle()
	total := t.index.total
	if total == 0 {
		return
	}
	dir := 1
	if delta*t.searchStep() < 0 {
		dir = -1
	}
	if hit, ok := t.seek(q, dir, t.searchOrigin(q, dir)); ok {
		t.landSearch(hit)
		return
	}
	t.search = &transcriptSearch{query: q, offset: t.offset, follow: t.follow}
	t.stopFollowing()
}

func (t *transcript) searchStep() int {
	if t.searchDir < 0 {
		return -1
	}
	return 1
}

func (t *transcript) activeHighlight() string {
	if t.box == boxComposer || t.searchesList() {
		return ""
	}
	if t.inSearch && t.query != "" {
		return t.query
	}
	return t.matchQuery
}

const (
	matchOn, matchOff     = "\x1b[7m", "\x1b[27m"
	currentOn, currentOff = "\x1b[7;4m", "\x1b[24;27m"
)

func highlightMatches(row, q string, cur int) string {
	if q == "" || row == "" {
		return row
	}
	p := patternOf(q)
	if !p.matchesRow(row) {
		return row
	}
	visible := visibleOf(row)
	spans := p.spans(visible)
	if len(spans) == 0 {
		return row
	}
	var b strings.Builder
	b.Grow(len(row) + 16*len(spans))
	k, vi, open := 0, 0, ""
	for i := 0; i < len(row); {
		if row[i] == '\x1b' {
			j := render.SkipEscape(row, i)
			b.WriteString(row[i:j])
			i = j
			continue
		}
		if open == "" && k < len(spans) && vi == spans[k][0] {
			on, off := matchOn, matchOff
			if cur >= 0 && cellsOf(visible[:spans[k][0]]) == cur {
				on, off = currentOn, currentOff
			}
			b.WriteString(on)
			open = off
		}
		b.WriteByte(row[i])
		i++
		vi++
		if open != "" && vi == spans[k][1] {
			b.WriteString(open)
			open = ""
			k++
		}
	}
	if open != "" {
		b.WriteString(open)
	}
	return b.String()
}

func skipANSI(row string, i int) int {
	if i >= len(row) || row[i] != '\x1b' {
		return i
	}
	if i+1 >= len(row) {
		return len(row)
	}
	if row[i+1] == '[' {
		j := i + 2
		for j < len(row) {
			final := row[j]
			j++
			if final >= 0x40 && final <= 0x7e {
				break
			}
		}
		return j
	}
	return i + 2
}

func (t *transcript) findPage(q string, messages []aria.Message) bool {
	for _, m := range messages {
		if !t.messageMayRenderQuery(m, q) {
			continue
		}
		rows, ok := t.rowCache[keyOf(m)]
		if !ok {
			rows = t.renderMsgBase(m)
			t.rowCache[keyOf(m)] = rows
		}
		for _, row := range rows.rows {
			if searchContains(row.searchText(), q) {
				t.buildIndex()
				for i := range t.index.total {
					if t.lineKey[i] != keyOf(m) {
						continue
					}
					if searchContains(t.lineAt(i), q) {
						t.offset, t.follow = i, false
						t.matchAt = t.firstHitOn(i, q)
						t.visualLandSearch(t.matchAt)
						return true
					}
				}
				return false
			}
		}
	}
	return false
}

func searchContains(row, q string) bool { return patternOf(q).matchesRow(row) }

func (t *transcript) messageMayRenderQuery(m aria.Message, q string) bool {
	p := patternOf(q)
	if !p.literal() {
		return true
	}
	has := func(s string) bool { return indexFold(s, q, p.fold) >= 0 }
	if has(messageHeader(m.Role)) {
		return true
	}
	if t.sectionOpenIn(m) {
		return true
	}
	more := t.more()
	if more && m.Inquiry != "" &&
		has(coordLabel(m.Turn, inquiryNode, 0, t.coordFormat())) {
		return true
	}
	for i, n := range m.Nodes {
		if markdownMayRenderQuery(foldIf(n.Markdown, p.fold), q) || has(n.Name) ||
			has(n.Summary) || has(n.Output) {
			return true
		}
		if more && has(coordLabel(m.Turn, int(m.From)+i, nodeCoordAt(n), t.coordFormat())) {
			return true
		}
		if n.Type == livedoc.NodeSteering && has(glyph.Steering+" input") {
			return true
		}
		if n.Type != livedoc.NodeTool {
			continue
		}
		if n.Name == "" && has("tool") {
			return true
		}
		marks := glyph.OK + glyph.Fail + glyph.Frames
		if has(marks) {
			return true
		}
		if n.StartedAt != 0 {
			if has(toolElapsed(n)) {
				return true
			}
			if more && (has("started "+formatToolTime(n.StartedAt)) ||
				has("finished "+formatToolTime(n.FinishedAt))) {
				return true
			}
		}
		if !t.expanded[nodeRefAt(m, i)] && n.Output != "" {
			total := 1 + strings.Count(strings.TrimRight(n.Output, "\n"), "\n")
			if total > nodeBashCapDefault &&
				has(fmt.Sprintf("last %d of %d lines", nodeBashCapDefault, total)) {
				return true
			}
		}
	}
	return false
}

func foldIf(s string, fold bool) string {
	if fold {
		return strings.ToLower(s)
	}
	return s
}

func markdownMayRenderQuery(markdown, q string) bool {
	if strings.Contains(markdown, q) || containsIgnoringMarkdown(markdown, q) {
		return true
	}
	at := 0
	ordered := true
	for _, word := range strings.Fields(q) {
		i := strings.Index(markdown[at:], word)
		if i < 0 {
			ordered = false
			break
		}
		at += i + len(word)
	}
	if ordered {
		return true
	}
	return strings.Contains(markdown, "&") && strings.Contains(html.UnescapeString(markdown), q)
}

func containsIgnoringMarkdown(markdown, q string) bool {
	if q == "" {
		return true
	}
	for start := 0; start < len(markdown); start++ {
		qi := 0
		for i := start; i < len(markdown) && qi < len(q); i++ {
			switch markdown[i] {
			case '*', '_', '~', '`', '[', ']', '(', ')':
				continue
			}
			if markdown[i] != q[qi] {
				break
			}
			qi++
		}
		if qi == len(q) {
			return true
		}
	}
	return false
}

func (t *transcript) finishSearch(found bool) {
	if found || t.search == nil {
		return
	}
	origin := t.search
	t.search = nil
	t.dropRepeat()
	t.offset = origin.offset
	t.follow = origin.follow
	t.pruneCaches()
}

func (t *transcript) searchingHistory() bool {
	return t.search != nil
}
